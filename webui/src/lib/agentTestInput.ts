import type { AgentIdentifyRule } from "@/api/types";

/** OPENCLAW_PROMPT_RULE 是 OpenClaw 系统提示词识别预置规则（与后端默认种子逐字一致）。 */
export const OPENCLAW_PROMPT_RULE: AgentIdentifyRule = {
  source: "system_prompt",
  pattern: "^You are a personal assistant running inside OpenClaw",
  name: "openclaw",
};

/** HERMES_PROMPT_RULE 是 Hermes 系统提示词识别预置规则（与后端默认种子逐字一致）。 */
export const HERMES_PROMPT_RULE: AgentIdentifyRule = {
  source: "system_prompt",
  pattern: "^You are Hermes Agent, built by Nous Research",
  name: "hermes",
};

/**
 * parseHeaderLines 按行解析 Key: Value 请求头文本。
 * 按第一个冒号分割，忽略空白行并兼容 CRLF；无冒号或 key 为空返回从 1 开始（含空行计数）的 errorLine。
 */
export function parseHeaderLines(text: string): { headers?: Record<string, string>; errorLine?: number } {
  const headers: Record<string, string> = {};
  const lines = text.split("\n");
  for (let i = 0; i < lines.length; i++) {
    const line = lines[i].replace(/\r$/, "");
    if (line.trim() === "") continue;
    const idx = line.indexOf(":");
    const key = idx > 0 ? line.slice(0, idx).trim() : "";
    if (idx <= 0 || key === "") {
      return { errorLine: i + 1 };
    }
    headers[key] = line.slice(idx + 1).trim();
  }
  return { headers };
}

/** DEFAULT_CATCH_ALL_PATTERN 是后端 DefaultCatchAllPattern：捕获 User-Agent 首个产品 token。 */
export const DEFAULT_CATCH_ALL_PATTERN = "^([^/;(\\s]+)";

/** findPromptInsertIndex 返回默认 UA 兜底规则的下标；不存在兜底规则时返回 rules.length。 */
export function findPromptInsertIndex(rules: AgentIdentifyRule[]): number {
  const idx = rules.findIndex(
    (r) =>
      (r.source === undefined || r.source === "header") &&
      (r.header === undefined || r.header === "" || r.header.toLowerCase() === "user-agent") &&
      !r.name &&
      r.pattern === DEFAULT_CATCH_ALL_PATTERN,
  );
  return idx === -1 ? rules.length : idx;
}
