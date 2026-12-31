import { UNAUTHORIZED_EVENT } from "./api";
import { ApiError, UnauthorizedError } from "./errors";
import { clearCSRFToken, clearToken, getToken } from "./session";
import type { AssistantEvent } from "./assistantApi";

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function asError(err: unknown): Error {
  if (err instanceof Error) return err;
  return new Error(typeof err === "string" ? err : "assistant event stream failed");
}

/** parseSseStream 逐块解析 SSE 流：处理 CRLF/LF、多行 data、注释心跳、id/event 与 abort。 */
export async function parseSseStream(
  reader: ReadableStreamDefaultReader<Uint8Array>,
  onEvent: (event: AssistantEvent) => void,
  options?: { signal?: AbortSignal },
): Promise<void> {
  const signal = options?.signal;
  const decoder = new TextDecoder();
  let buffer = "";
  let dataLines: string[] = [];
  let eventName: string | undefined;
  let eventId: string | undefined;
  let hasData = false;

  const reset = () => {
    dataLines = [];
    eventName = undefined;
    eventId = undefined;
    hasData = false;
  };

  const dispatch = () => {
    if (!hasData) {
      reset();
      return;
    }
    const data = dataLines.join("\n");
    const headerType = eventName;
    const headerId = eventId;
    reset();
    if (!data.trim()) return;
    let parsed: unknown;
    try {
      parsed = JSON.parse(data);
    } catch {
      return;
    }
    if (!isRecord(parsed)) return;
    const type = typeof parsed.type === "string" && parsed.type !== "" ? parsed.type : headerType;
    if (!type) return;
    const event: AssistantEvent = {
      type,
      payload: isRecord(parsed.payload) ? parsed.payload : {},
    };
    // 仅正数 seq 视为持久化事件 id；id=0 的广播事件与临时事件统一表示为无 id。
    if (typeof parsed.id === "number" && Number.isFinite(parsed.id) && parsed.id > 0) {
      event.id = parsed.id;
    } else if (typeof parsed.id !== "number" && typeof headerId === "string" && /^\d+$/.test(headerId)) {
      const id = Number(headerId);
      if (Number.isFinite(id) && id > 0) event.id = id;
    }
    if (typeof parsed.run_id === "string") event.run_id = parsed.run_id;
    onEvent(event);
  };

  const processLine = (line: string) => {
    if (line === "") {
      dispatch();
      return;
    }
    if (line.startsWith(":")) return;
    const index = line.indexOf(":");
    const field = index < 0 ? line : line.slice(0, index);
    let value = index < 0 ? "" : line.slice(index + 1);
    if (value.startsWith(" ")) value = value.slice(1);
    if (field === "data") {
      dataLines.push(value);
      hasData = true;
    } else if (field === "event") {
      eventName = value;
    } else if (field === "id") {
      eventId = value;
    }
    // retry 与未知字段按 SSE 规范忽略。
  };

  const drain = (final: boolean) => {
    let start = 0;
    for (let i = 0; i < buffer.length; i++) {
      const ch = buffer[i];
      if (ch === "\n") {
        processLine(buffer.slice(start, i));
        start = i + 1;
      } else if (ch === "\r") {
        if (i === buffer.length - 1 && !final) break;
        const nextIsLf = buffer[i + 1] === "\n";
        processLine(buffer.slice(start, i));
        if (nextIsLf) i++;
        start = i + 1;
      }
    }
    buffer = buffer.slice(start);
    if (final) {
      if (buffer.length > 0) {
        processLine(buffer);
        buffer = "";
      }
      dispatch();
    }
  };

  const onAbort = () => {
    void reader.cancel().catch(() => undefined);
  };
  if (signal) {
    if (signal.aborted) {
      await reader.cancel().catch(() => undefined);
      return;
    }
    signal.addEventListener("abort", onAbort);
  }

  try {
    for (;;) {
      if (signal?.aborted) return;
      let result: ReadableStreamReadResult<Uint8Array>;
      try {
        result = await reader.read();
      } catch (err) {
        if (signal?.aborted || (err instanceof Error && err.name === "AbortError")) return;
        throw err;
      }
      if (result.done) {
        if (!signal?.aborted) {
          buffer += decoder.decode();
          drain(true);
        }
        return;
      }
      if (result.value) buffer += decoder.decode(result.value, { stream: true });
      drain(false);
    }
  } finally {
    if (signal) signal.removeEventListener("abort", onAbort);
  }
}

function sleep(ms: number, signal?: AbortSignal): Promise<void> {
  return new Promise((resolve) => {
    if (signal?.aborted) {
      resolve();
      return;
    }
    let timer: ReturnType<typeof setTimeout> | undefined;
    const onAbort = () => {
      if (timer !== undefined) clearTimeout(timer);
      resolve();
    };
    timer = setTimeout(() => {
      signal?.removeEventListener("abort", onAbort);
      resolve();
    }, ms);
    signal?.addEventListener("abort", onAbort, { once: true });
  });
}

export interface SubscribeRunOptions {
  after?: number;
  onEvent: (event: AssistantEvent) => void;
  onError: (err: Error) => void;
  signal?: AbortSignal;
  reconnectDelayMs?: number;
  maxReconnects?: number;
  onReconnect?: (attempt: number, lastSeq: number) => void;
}

async function errorFromResponse(res: Response): Promise<ApiError> {
  let message = res.statusText || "request failed";
  try {
    const body = (await res.json()) as { error?: { message?: string } } | null;
    if (body?.error?.message) message = body.error.message;
  } catch {
    // 非 JSON 错误体保持状态文本。
  }
  return new ApiError(message, res.status);
}

/**
 * subscribeRun 以 fetch 流订阅运行事件：复用 Bearer/401 行为，记录最后事件序号，
 * 网络中断时用 after/Last-Event-ID 自动重连并拉回放；收到 done 后正常结束。
 */
export async function subscribeRun(sessionId: string, options: SubscribeRunOptions): Promise<void> {
  const signal = options.signal;
  const reconnectDelayMs = options.reconnectDelayMs ?? 1000;
  const maxReconnects = options.maxReconnects ?? 6;
  let lastSeq = options.after ?? 0;
  let attempt = 0;
  let sawEvent = false;
  let sawDone = false;
  let failure: Error | undefined;

  for (;;) {
    if (signal?.aborted) return;
    let res: Response;
    const url = `/admin/assistant/sessions/${encodeURIComponent(sessionId)}/stream?after=${lastSeq}`;
    const token = getToken();
    const headers: Record<string, string> = { Accept: "text/event-stream" };
    if (token) headers.Authorization = "Bearer " + token;
    if (lastSeq > 0) headers["Last-Event-ID"] = String(lastSeq);
    try {
      res = await fetch(url, { headers, signal });
    } catch (err) {
      if (signal?.aborted) return;
      failure = asError(err);
      attempt += 1;
      if (attempt > maxReconnects) {
        options.onError(failure);
        return;
      }
      options.onReconnect?.(attempt, lastSeq);
      await sleep(reconnectDelayMs, signal);
      continue;
    }
    if (res.status === 401) {
      clearToken();
      clearCSRFToken();
      if (typeof window !== "undefined") window.dispatchEvent(new Event(UNAUTHORIZED_EVENT));
      options.onError(new UnauthorizedError());
      return;
    }
    if (!res.ok) {
      options.onError(await errorFromResponse(res));
      return;
    }
    if (!res.body) {
      options.onError(new ApiError("assistant event stream has no body", res.status));
      return;
    }
    sawEvent = false;
    sawDone = false;
    failure = undefined;
    const reader = res.body.getReader();
    try {
      await parseSseStream(
        reader,
        (event) => {
          sawEvent = true;
          attempt = 0;
          if (typeof event.id === "number" && event.id > lastSeq) lastSeq = event.id;
          if (event.type === "done") sawDone = true;
          options.onEvent(event);
        },
        { signal },
      );
    } catch (err) {
      if (signal?.aborted) return;
      failure = asError(err);
    }
    if (sawDone || signal?.aborted) return;
    attempt = sawEvent ? 1 : attempt + 1;
    if (attempt > maxReconnects) {
      options.onError(failure ?? new ApiError("assistant event stream interrupted", 0));
      return;
    }
    options.onReconnect?.(attempt, lastSeq);
    await sleep(reconnectDelayMs, signal);
  }
}
