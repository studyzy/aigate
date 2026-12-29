import { describe, expect, it } from "vitest";

import { parseHeaderLines } from "./agentTestInput";

describe("parseHeaderLines", () => {
  it("parses key-value lines, keeps colons in values and trims whitespace", () => {
    const res = parseHeaderLines("  User-Agent : OpenClaw/1.0  \nX-Url: http://example.com:8080/a:b\nEmpty-Value:   ");
    expect(res.errorLine).toBeUndefined();
    expect(res.headers).toEqual({
      "User-Agent": "OpenClaw/1.0",
      "X-Url": "http://example.com:8080/a:b",
      "Empty-Value": "",
    });
  });

  it("skips blank lines and handles CRLF line endings", () => {
    const res = parseHeaderLines("User-Agent: a\r\n\r\n   \nX-Agent: b\n");
    expect(res.errorLine).toBeUndefined();
    expect(res.headers).toEqual({ "User-Agent": "a", "X-Agent": "b" });
  });

  it("returns 1-based line number including blank lines for invalid lines", () => {
    expect(parseHeaderLines("User-Agent: ok\n\nbroken-line")).toEqual({ errorLine: 3 });
    expect(parseHeaderLines("no colon")).toEqual({ errorLine: 1 });
    expect(parseHeaderLines("   : value")).toEqual({ errorLine: 1 });
    expect(parseHeaderLines(":value")).toEqual({ errorLine: 1 });
  });

  it("returns empty headers object for empty or whitespace-only input", () => {
    expect(parseHeaderLines("")).toEqual({ headers: {} });
    expect(parseHeaderLines("\n  \n")).toEqual({ headers: {} });
  });
});