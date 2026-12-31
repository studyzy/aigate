import { afterEach, describe, expect, it, vi } from "vitest";

import { ApiError, UnauthorizedError } from "./errors";
import { UNAUTHORIZED_EVENT } from "./api";
import { parseSseStream, subscribeRun } from "./assistantSse";
import type { AssistantEvent } from "./assistantApi";
import { clearCSRFToken, getCSRFToken, getToken, setCSRFToken, setToken } from "./session";

function streamOf(chunks: string[]): ReadableStream<Uint8Array> {
  const encoder = new TextEncoder();
  return new ReadableStream<Uint8Array>({
    start(controller) {
      for (const chunk of chunks) controller.enqueue(encoder.encode(chunk));
      controller.close();
    },
  });
}

function openStream(): { stream: ReadableStream<Uint8Array>; push: (text: string) => void; close: () => void } {
  const encoder = new TextEncoder();
  let controller!: ReadableStreamDefaultController<Uint8Array>;
  const stream = new ReadableStream<Uint8Array>({
    start(c) {
      controller = c;
    },
  });
  return {
    stream,
    push: (text) => controller.enqueue(encoder.encode(text)),
    close: () => controller.close(),
  };
}

function responseWith(stream: ReadableStream<Uint8Array>): Response {
  return { ok: true, status: 200, statusText: "OK", body: stream, json: async () => null } as Response;
}

describe("parseSseStream", () => {
  afterEach(() => {
    clearCSRFToken();
  });

  it("parses chunk splits, CRLF, multi-line data, comments and unknown events", async () => {
    const first = ": keepalive\r\n\r\nid: 1\r\nevent: message_delta\r\ndata: {\"id\":1,\"type\":\"message_delta\",\"payload\":{\"content\":\"a\"}}\r\n\r\n";
    const second =
      "event: future_event\ndata: {\"id\":2,\"type\":\"future_event\",\"payload\":{\"x\":1}}\n\n" +
      "data: {\"id\":3,\n" +
      "data: \"type\":\"done\",\"payload\":{}}\n\n";
    // 在帧中间、CRLF 中间与 data 行中间切块。
    const chunks = [
      first.slice(0, 10),
      first.slice(10, 35),
      first.slice(35, 36),
      first.slice(36),
      second.slice(0, 45),
      second.slice(45, 80),
      second.slice(80),
    ];
    const events: AssistantEvent[] = [];
    await parseSseStream(streamOf(chunks).getReader(), (event) => events.push(event));
    expect(events).toEqual([
      { id: 1, type: "message_delta", payload: { content: "a" } },
      { id: 2, type: "future_event", payload: { x: 1 } },
      { id: 3, type: "done", payload: {} },
    ]);
  });

  it("waits for a CRLF split across chunks and ignores blank-only frames", async () => {
    const events: AssistantEvent[] = [];
    await parseSseStream(
      streamOf(["\r\n\r\n", "id: 9\r", "\nevent: done\r", "\ndata: {\"type\":\"done\",\"payload\":{\"status\":\"completed\"}}\r\n\r\n"]).getReader(),
      (event) => events.push(event),
    );
    expect(events).toEqual([
      { id: 9, type: "done", payload: { status: "completed" } },
    ]);
  });

  it("stops on abort and returns quietly", async () => {
    const source = openStream();
    const controller = new AbortController();
    const events: AssistantEvent[] = [];
    const done = parseSseStream(
      source.stream.getReader(),
      (event) => {
        events.push(event);
        controller.abort();
      },
      { signal: controller.signal },
    );
    source.push("id: 1\nevent: message_delta\ndata: {\"id\":1,\"type\":\"message_delta\",\"payload\":{\"content\":\"x\"}}\n\n");
    await done;
    expect(events).toHaveLength(1);

    const already = new AbortController();
    already.abort();
    const never = openStream();
    const ignored: AssistantEvent[] = [];
    await parseSseStream(never.stream.getReader(), (event) => ignored.push(event), { signal: already.signal });
    expect(ignored).toHaveLength(0);
  });

  it("normalises non-positive ids to no id so broadcast-only events remain applicable", async () => {
    const events: AssistantEvent[] = [];
    await parseSseStream(
      streamOf([
        "event: message_delta\ndata: {\"id\":0,\"run_id\":\"run-1\",\"type\":\"message_delta\",\"payload\":{\"content\":\"x\"}}\n\n",
        "id: 0\nevent: message_delta\ndata: {\"id\":0,\"run_id\":\"run-1\",\"type\":\"message_delta\",\"payload\":{\"content\":\"y\"}}\n\n",
        "id: 3\nevent: message_delta\ndata: {\"id\":0,\"run_id\":\"run-1\",\"type\":\"message_delta\",\"payload\":{\"content\":\"z\"}}\n\n",
        "id: 4\nevent: message_delta\ndata: {\"run_id\":\"run-1\",\"type\":\"message_delta\",\"payload\":{\"content\":\"w\"}}\n\n",
      ]).getReader(),
      (event) => events.push(event),
    );
    expect(events).toEqual([
      { type: "message_delta", payload: { content: "x" }, run_id: "run-1" },
      { type: "message_delta", payload: { content: "y" }, run_id: "run-1" },
      { type: "message_delta", payload: { content: "z" }, run_id: "run-1" },
      { id: 4, type: "message_delta", payload: { content: "w" }, run_id: "run-1" },
    ]);
    expect("id" in events[0]).toBe(false);
    expect("id" in events[1]).toBe(false);
  });
});

describe("subscribeRun", () => {
  afterEach(() => {
    clearCSRFToken();
    vi.restoreAllMocks();
  });

  it("streams with auth header, after query and Last-Event-ID, and stops on done", async () => {
    setToken("tkn");
    setCSRFToken("csrf");
    const fetchMock = vi.fn(async () =>
      responseWith(
        streamOf([
          "id: 6\nevent: message_delta\ndata: {\"id\":6,\"type\":\"message_delta\",\"payload\":{\"content\":\"hi\"}}\n\n",
          "id: 7\nevent: done\ndata: {\"id\":7,\"type\":\"done\",\"payload\":{\"status\":\"completed\"}}\n\n",
        ]),
      ),
    );
    vi.stubGlobal("fetch", fetchMock);
    const events: AssistantEvent[] = [];
    const errors: Error[] = [];
    await subscribeRun("s/1", {
      after: 5,
      onEvent: (event) => events.push(event),
      onError: (err) => errors.push(err),
      reconnectDelayMs: 0,
    });
    expect(events.map((e) => e.type)).toEqual(["message_delta", "done"]);
    expect(errors).toHaveLength(0);
    expect(fetchMock).toHaveBeenCalledTimes(1);
    const [url, init] = fetchMock.mock.calls[0] as unknown as [string, RequestInit];
    expect(url).toBe("/admin/assistant/sessions/s%2F1/stream?after=5");
    expect(init.headers).toMatchObject({
      Accept: "text/event-stream",
      Authorization: "Bearer tkn",
      "Last-Event-ID": "5",
    });
  });

  it("reconnects on a dropped stream with the last event seq and stops after done", async () => {
    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce(
        responseWith(
          streamOf([
            "id: 1\nevent: message_delta\ndata: {\"id\":1,\"type\":\"message_delta\",\"payload\":{\"content\":\"a\"}}\n\n",
          ]),
        ),
      )
      .mockResolvedValueOnce(
        responseWith(
          streamOf([
            "id: 2\nevent: message_delta\ndata: {\"id\":2,\"type\":\"message_delta\",\"payload\":{\"content\":\"b\"}}\n\n",
            "id: 3\nevent: done\ndata: {\"id\":3,\"type\":\"done\",\"payload\":{\"status\":\"completed\"}}\n\n",
          ]),
        ),
      );
    vi.stubGlobal("fetch", fetchMock);
    const events: number[] = [];
    const reconnects: Array<[number, number]> = [];
    const errors: Error[] = [];
    await subscribeRun("s1", {
      after: 0,
      onEvent: (event) => {
        if (event.id !== undefined) events.push(event.id);
      },
      onReconnect: (attempt, lastSeq) => reconnects.push([attempt, lastSeq]),
      onError: (err) => errors.push(err),
      reconnectDelayMs: 0,
    });
    expect(events).toEqual([1, 2, 3]);
    expect(reconnects).toEqual([[1, 1]]);
    expect(errors).toHaveLength(0);
    expect(fetchMock).toHaveBeenCalledTimes(2);
    const second = fetchMock.mock.calls[1] as unknown as [string, RequestInit];
    expect(second[0]).toBe("/admin/assistant/sessions/s1/stream?after=1");
    expect(second[1].headers).toMatchObject({ "Last-Event-ID": "1" });
  });

  it("clears auth state and broadcasts on 401", async () => {
    setToken("tkn");
    setCSRFToken("csrf");
    vi.stubGlobal("fetch", vi.fn(async () => ({ ok: false, status: 401, statusText: "Unauthorized", json: async () => null })));
    const unauthorized = vi.fn();
    window.addEventListener(UNAUTHORIZED_EVENT, unauthorized);
    const errors: Error[] = [];
    await subscribeRun("s1", {
      onEvent: () => undefined,
      onError: (err) => errors.push(err),
      reconnectDelayMs: 0,
    });
    expect(errors).toHaveLength(1);
    expect(errors[0]).toBeInstanceOf(UnauthorizedError);
    expect(getToken()).toBeNull();
    expect(getCSRFToken()).toBeNull();
    expect(unauthorized).toHaveBeenCalledTimes(1);
    window.removeEventListener(UNAUTHORIZED_EVENT, unauthorized);
  });

  it("parses the JSON error body for non-ok responses without reconnecting", async () => {
    const fetchMock = vi.fn(async () => ({
      ok: false,
      status: 409,
      statusText: "Conflict",
      json: async () => ({ error: { message: "assistant session has no active run" } }),
    }));
    vi.stubGlobal("fetch", fetchMock);
    const errors: Error[] = [];
    await subscribeRun("s1", {
      onEvent: () => undefined,
      onError: (err) => errors.push(err),
      reconnectDelayMs: 0,
    });
    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect(errors).toHaveLength(1);
    expect(errors[0]).toBeInstanceOf(ApiError);
    expect(errors[0].message).toBe("assistant session has no active run");
    expect((errors[0] as ApiError).status).toBe(409);
  });

  it("stops quietly when aborted before the request resolves", async () => {
    const fetchMock = vi.fn(
      (_url: string, init: RequestInit) =>
        new Promise<Response>((_resolve, reject) => {
          init.signal?.addEventListener("abort", () => reject(new DOMException("aborted", "AbortError")));
        }),
    );
    vi.stubGlobal("fetch", fetchMock);
    const controller = new AbortController();
    const errors: Error[] = [];
    const pending = subscribeRun("s1", {
      onEvent: () => undefined,
      onError: (err) => errors.push(err),
      signal: controller.signal,
      reconnectDelayMs: 0,
    });
    controller.abort();
    await pending;
    expect(errors).toHaveLength(0);
  });
});
