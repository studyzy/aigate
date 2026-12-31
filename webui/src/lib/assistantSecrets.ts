// 与后端脱敏器保持同一组敏感字段名；纯读取回包里的 [REDACTED] 不应触发「明文已丢失」。
const SECRET_ALWAYS_KEYS = new Set([
  "token",
  "new_token",
  "secret",
  "api_key",
  "api_key_secret",
  "client_secret",
  "access_token",
  "refresh_token",
  "csrf_token",
  "private_key",
]);
const SECRET_MUTATION_KEYS = new Set([
  "password",
  "smtp_password",
  "new_password",
  "current_password",
  "authorization",
  "cookie",
  "set-cookie",
  "headers",
  "custom_headers",
  "custom_http_headers",
  "upstream_headers",
]);
const MUTATION_OPERATION_RE =
  /(?:^|[^a-z])(create|update|delete|put|post|patch|rotate|reset|set|add|remove|grant|revoke|import|enable|disable|modify|edit|save|replace|regenerate|rebuild)(?:$|[^a-z])/i;

/** isMutationOperation 按操作名关键词判断是否为写操作（写操作的 password 类字段脱敏才视为明文已丢失）。 */
export function isMutationOperation(operation: string | undefined): boolean {
  return Boolean(operation && MUTATION_OPERATION_RE.test(operation));
}

/** hasRedactedSecret 递归检查脱敏结果中是否存在代表真实秘密的 [REDACTED]：token 类常量敏感键、
 * 写操作下的 password 类键，或 secrets 对象内的 value。 */
export function hasRedactedSecret(value: unknown, key: string, mutation: boolean, inSecrets: boolean): boolean {
  if (typeof value === "string") {
    if (value.trim() === "[REDACTED]") {
      if (inSecrets && key === "value") return true;
      if (SECRET_ALWAYS_KEYS.has(key)) return true;
      return mutation && SECRET_MUTATION_KEYS.has(key);
    }
    const trimmed = value.trim();
    if (trimmed.startsWith("{") || trimmed.startsWith("[")) {
      try {
        return hasRedactedSecret(JSON.parse(trimmed), key, mutation, inSecrets);
      } catch {
        return false;
      }
    }
    return false;
  }
  if (Array.isArray(value)) {
    return value.some((item) => hasRedactedSecret(item, key, mutation, inSecrets));
  }
  if (value && typeof value === "object") {
    return Object.entries(value as Record<string, unknown>).some(([childKey, childValue]) => {
      const lower = childKey.toLowerCase();
      return hasRedactedSecret(childValue, lower, mutation, inSecrets || lower === "secrets");
    });
  }
  return false;
}

/** toolResultHidesSecret 判断一次工具调用结果是否含被脱敏的秘密，用于在明文卡不可见时提示重新签发。 */
export function toolResultHidesSecret(operation: string | undefined, result: unknown): boolean {
  if (result === undefined || result === null) return false;
  return hasRedactedSecret(result, "", isMutationOperation(operation), false);
}
