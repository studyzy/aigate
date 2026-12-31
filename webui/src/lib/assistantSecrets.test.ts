import { describe, expect, it } from "vitest";

import { hasRedactedSecret, isMutationOperation, toolResultHidesSecret } from "./assistantSecrets";

describe("assistantSecrets", () => {
  it("classifies mutation operations by operation keywords", () => {
    const cases: Array<[string | undefined, boolean]> = [
      ["POST /admin/keys", true],
      ["PUT /admin/settings", true],
      ["PATCH /admin/users/{id}", true],
      ["DELETE /admin/projects/{id}", true],
      ["rotate_key", true],
      ["GET /admin/users/1", false],
      ["GET /admin/keys", false],
      ["export_usage", false],
      ["list_model_services", false],
      [undefined, false],
      ["", false],
    ];
    for (const [operation, want] of cases) {
      expect(isMutationOperation(operation), String(operation)).toBe(want);
    }
  });

  it("does not treat prompt_tokens like a secret key", () => {
    expect(hasRedactedSecret({ prompt_tokens: "[REDACTED]" }, "", false, false)).toBe(false);
    expect(hasRedactedSecret({ prompt_tokens: "[REDACTED]" }, "", true, false)).toBe(false);
    expect(toolResultHidesSecret("PUT /admin/settings", { prompt_tokens: "[REDACTED]" })).toBe(false);
  });

  it("treats token-like constant keys as secrets regardless of operation", () => {
    const cases: Array<[unknown, boolean]> = [
      [{ token: "[REDACTED]" }, true],
      [{ new_token: "[REDACTED]" }, true],
      [{ api_key_secret: "[REDACTED]" }, true],
      [{ data: { token: "[REDACTED]" } }, true],
      [{ items: [{ token: "[REDACTED]" }] }, true],
      [{ token: "sk-ag-visible" }, false],
      [{ prefix: "sk-ag-" }, false],
      [{ secrets: { value: "[REDACTED]" } }, true],
    ];
    for (const [value, want] of cases) {
      expect(hasRedactedSecret(value, "", false, false), JSON.stringify(value)).toBe(want);
    }
  });

  it("only treats password-like keys as secrets for mutation operations", () => {
    expect(hasRedactedSecret({ password: "[REDACTED]" }, "", true, false)).toBe(true);
    expect(hasRedactedSecret({ smtp_password: "[REDACTED]" }, "", true, false)).toBe(true);
    expect(hasRedactedSecret({ password: "[REDACTED]" }, "", false, false)).toBe(false);
    expect(hasRedactedSecret({ credentials: { password: "[REDACTED]" } }, "", false, false)).toBe(false);
  });

  it("detects [REDACTED] inside nested JSON strings and ignores plain strings or malformed JSON", () => {
    expect(hasRedactedSecret('{"token":"[REDACTED]"}', "", false, false)).toBe(true);
    expect(hasRedactedSecret('{"data":{"secrets":{"value":"[REDACTED]"}}}', "", false, false)).toBe(true);
    expect(hasRedactedSecret("[{\"token\":\"[REDACTED]\"}]", "", false, false)).toBe(true);
    expect(hasRedactedSecret('{"token":"[REDACTED]"', "", false, false)).toBe(false);
    expect(hasRedactedSecret("[REDACTED]", "", false, false)).toBe(false);
    expect(hasRedactedSecret("ok", "", true, false)).toBe(false);
    expect(hasRedactedSecret(null, "", true, false)).toBe(false);
  });

  it("triggers lost-secret hints for mutation and token results but not for ordinary text", () => {
    expect(toolResultHidesSecret("PUT /admin/settings", { smtp_password: "[REDACTED]" })).toBe(true);
    expect(toolResultHidesSecret("POST /admin/keys", { password: "[REDACTED]" })).toBe(true);
    expect(toolResultHidesSecret("GET /admin/keys", { token: "[REDACTED]" })).toBe(true);
    expect(toolResultHidesSecret("GET /admin/users/1", { password: "[REDACTED]" })).toBe(false);
    expect(toolResultHidesSecret("GET /admin/users", "plain text")).toBe(false);
    expect(toolResultHidesSecret("GET /admin/users", { status: "ok", prompt_tokens: 12 })).toBe(false);
    expect(toolResultHidesSecret("GET /admin/users", null)).toBe(false);
    expect(toolResultHidesSecret("GET /admin/users", undefined)).toBe(false);
  });
});