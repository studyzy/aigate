import { describe, expect, it } from "vitest";

import type { AgentIdentifyRule } from "@/api/types";

import {
  findPromptInsertIndex,
  HERMES_PROMPT_RULE,
  OPENCLAW_PROMPT_RULE,
  parseHeaderLines,
} from "./agentTestInput";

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

describe("findPromptInsertIndex", () => {
  it("returns the index of the default User-Agent catch-all rule", () => {
    const rules: AgentIdentifyRule[] = [
      { source: "header", header: "User-Agent", pattern: "(?i)^(codex)" },
      { source: "system_prompt", pattern: "^You are", name: "openclaw" },
      { source: "header", header: "User-Agent", pattern: "^([^/;(\\s]+)" },
    ];
    expect(findPromptInsertIndex(rules)).toBe(2);
  });

  it("matches header case-insensitively, tolerating missing source/header and empty name", () => {
    const rules = [
      { source: "header", header: "user-agent", pattern: "^([^/;]" },
      { source: "header", header: "User-Agent", pattern: "^([^/;)]", name: "fixed" },
    ] as AgentIdentifyRule[];
    expect(findPromptInsertIndex(rules)).toBe(0);
    expect(findPromptInsertIndex([rules[1]])).toBe(1);

    const withoutSource = [{ pattern: "^([^/;(\\s]+)" } as unknown as AgentIdentifyRule];
    expect(findPromptInsertIndex(withoutSource)).toBe(0);
  });

  it("ignores non-header, non-User-Agent, named or non-catch-all rules", () => {
    const rules: AgentIdentifyRule[] = [
      { source: "system_prompt", pattern: "^([^/;]" },
      { source: "header", header: "X-Agent", pattern: "^([^/;]" },
      { source: "header", header: "User-Agent", pattern: "^([^/;]", name: "named" },
      { source: "header", header: "User-Agent", pattern: "^codex" },
    ];
    expect(findPromptInsertIndex(rules)).toBe(rules.length);
    expect(findPromptInsertIndex([])).toBe(0);
  });
});

describe("prompt rule presets", () => {
  it("matches backend default prompt patterns byte-for-byte without backslashes", () => {
    expect(OPENCLAW_PROMPT_RULE).toEqual({
      source: "system_prompt",
      pattern: "^You are a personal assistant running inside OpenClaw",
      name: "openclaw",
    });
    expect(HERMES_PROMPT_RULE).toEqual({
      source: "system_prompt",
      pattern: "^You are Hermes Agent, built by Nous Research",
      name: "hermes",
    });
    expect(OPENCLAW_PROMPT_RULE.pattern).not.toContain("\\");
    expect(HERMES_PROMPT_RULE.pattern).not.toContain("\\");
  });
});
