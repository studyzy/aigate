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