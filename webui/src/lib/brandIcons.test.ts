import { describe, expect, it } from "vitest";

import {
  listBuiltinIcons,
  resolveAgentIcon,
  resolveConfiguredIcon,
  resolveModelIcon,
  resolveProviderIcon,
} from "./brandIcons";

describe("resolveAgentIcon", () => {
  it("maps CodeBuddy agent variants to the CodeBuddy icon", () => {
    expect(resolveAgentIcon("codebuddy-code").key).toBe("codebuddy");
    expect(resolveAgentIcon("codebuddy-ide").key).toBe("codebuddy");
    expect(resolveAgentIcon("WorkBuddy").key).toBe("workbuddy");
  });

  it("maps known agents to their product icons", () => {
    expect(resolveAgentIcon("aigate-assistant").key).toBe("aigate");
    expect(resolveAgentIcon("aigate-assistant-reviewer").key).toBe("aigate");
    expect(resolveAgentIcon("dsh").key).toBe("deepseek-harness");
    expect(resolveAgentIcon("codex").key).toBe("codex");
    expect(resolveAgentIcon("claude-cli").key).toBe("claude-code");
    expect(resolveAgentIcon("claude-cli/2.1.311").key).toBe("claude-code");
    expect(resolveAgentIcon("claude-code").key).toBe("claude-code");
    expect(resolveAgentIcon("cursor").key).toBe("cursor");
    expect(resolveAgentIcon("gemini-cli").key).toBe("gemini-cli");
    expect(resolveAgentIcon("kimi-code").key).toBe("kimi-code");
    expect(resolveAgentIcon("kilo-code").key).toBe("kilo-code");
    expect(resolveAgentIcon("kilo-code/7.11.3").key).toBe("kilo-code");
    expect(resolveAgentIcon("opencode").key).toBe("opencode");
    expect(resolveAgentIcon("github-copilot").key).toBe("github-copilot");
    expect(resolveAgentIcon("openclaw").key).toBe("openclaw");
    expect(resolveAgentIcon("Hermes").key).toBe("hermes");
    expect(resolveAgentIcon("antigravity").key).toBe("antigravity");
    expect(resolveAgentIcon("qwencode").key).toBe("qwen");
    expect(resolveAgentIcon("qwen-code").key).toBe("qwen");
    expect(resolveAgentIcon("charm-crush").key).toBe("charm-crush");
    expect(resolveAgentIcon("crush").key).toBe("charm-crush");
  });

  it("maps Pi agent variants to the Pi icon", () => {
    expect(resolveAgentIcon("pi").key).toBe("pi");
    expect(resolveAgentIcon("PI").key).toBe("pi");
    expect(resolveAgentIcon("pi-ai").key).toBe("pi");
  });

  it("maps omp agents to the Oh My Pi icon", () => {
    expect(resolveAgentIcon("omp").key).toBe("omp");
    expect(resolveAgentIcon("omp-18.1.6").key).toBe("omp");
  });

  it("falls back to the generic agent icon", () => {
    expect(resolveAgentIcon("").key).toBe("generic-agent");
    expect(resolveAgentIcon(undefined).key).toBe("generic-agent");
    expect(resolveAgentIcon("unknown-agent").key).toBe("generic-agent");
  });

  it("does not resolve Object.prototype keys as brand icons", () => {
    for (const name of ["constructor", "toString", "__proto__", "valueOf"]) {
      const icon = resolveAgentIcon(name);
      expect(icon.key).toBe("generic-agent");
      expect(icon.src).toBeTruthy();
    }
  });
});

describe("resolveModelIcon", () => {
  it("maps model families to their product icons", () => {
    expect(resolveModelIcon({ modelId: "claude-sonnet-4" }).key).toBe("claude");
    expect(resolveModelIcon({ modelId: "gpt-4o", provider: "openai" }).key).toBe("openai");
    expect(resolveModelIcon({ modelId: "deepseek-chat" }).key).toBe("deepseek");
    expect(resolveModelIcon({ modelId: "qwen-max" }).key).toBe("qwen");
    expect(resolveModelIcon({ modelId: "doubao-1.5-pro" }).key).toBe("doubao");
    expect(resolveModelIcon({ modelId: "yi-large" }).key).toBe("yi");
  });

  it("maps Tencent Hy series models to the Hunyuan icon", () => {
    expect(resolveModelIcon({ modelId: "hy4", provider: "tokenhub" }).key).toBe("hunyuan");
    expect(resolveModelIcon({ modelId: "tokenlink/hy4" }).key).toBe("hunyuan");
    expect(resolveModelIcon({ modelId: "hy4-preview" }).key).toBe("hunyuan");
    expect(resolveModelIcon({ modelId: "hy4flash" }).key).toBe("hunyuan");
    expect(resolveModelIcon({ modelId: "hy4.5" }).key).toBe("hunyuan");
    expect(resolveModelIcon({ modelId: "hy5" }).key).toBe("hunyuan");
    expect(resolveModelIcon({ modelId: "shy5" }).key).toBe("generic-model");
  });

  it("falls back to the provider icon when the model family is unknown", () => {
    expect(resolveModelIcon({ modelId: "custom-model", provider: "moonshot" }).key).toBe("moonshot");
    expect(resolveModelIcon({ modelId: "custom-model", provider: "anthropic" }).key).toBe("anthropic");
  });

  it("falls back to the generic model icon", () => {
    expect(resolveModelIcon({}).key).toBe("generic-model");
    expect(resolveModelIcon(undefined).key).toBe("generic-model");
    expect(resolveModelIcon({ modelId: "unknown-model", provider: "unknown-vendor" }).key).toBe("generic-model");
  });
});

describe("resolveConfiguredIcon", () => {
  it("returns null for empty or unrecognized icon strings", () => {
    expect(resolveConfiguredIcon("")).toBeNull();
    expect(resolveConfiguredIcon(null)).toBeNull();
    expect(resolveConfiguredIcon(undefined)).toBeNull();
    expect(resolveConfiguredIcon("https://example.com/icon.png")).toBeNull();
    expect(resolveConfiguredIcon("pi")).toBeNull();
  });

  it("resolves existing builtin keys and rejects unknown or prototype keys", () => {
    expect(resolveConfiguredIcon("builtin:codex")).toEqual(resolveAgentIcon("codex"));
    expect(resolveConfiguredIcon("builtin:nonexistent-key")).toBeNull();
    expect(resolveConfiguredIcon("builtin:constructor")).toBeNull();
    expect(resolveConfiguredIcon("builtin:__proto__")).toBeNull();
  });

  it("resolves PNG data URIs to the custom icon", () => {
    const uri = "data:image/png;base64,iVBORw0KGgo=";
    expect(resolveConfiguredIcon(uri)).toEqual({ key: "custom", src: uri });
  });
});

describe("listBuiltinIcons", () => {
  it("lists built-in icons sorted by key as fresh arrays", () => {
    const list = listBuiltinIcons();
    const keys = list.map((item) => item.key);
    expect(keys).toContain("codex");
    expect(keys).toContain("pi");
    expect(keys).toContain("openclaw");
    expect(keys).toContain("hermes");
    expect(keys).toContain("antigravity");
    expect(keys).toContain("aigate");
    expect(keys).toContain("charm-crush");
    expect(keys).toEqual([...keys].sort());
    expect(list.find((item) => item.key === "codex")?.src).toBe(resolveAgentIcon("codex").src);
    expect(listBuiltinIcons()).not.toBe(list);
  });
});

describe("resolveAgentIcon with customIcons", () => {
  it("overrides a known agent with a configured builtin icon", () => {
    expect(resolveAgentIcon("codex", { codex: "builtin:pi" }).key).toBe("pi");
  });

  it("falls back to the static mapping when the configured builtin key does not exist", () => {
    expect(resolveAgentIcon("codex", { codex: "builtin:nonexistent-key" }).key).toBe("codex");
    expect(resolveAgentIcon("codex", { codex: "builtin:constructor" }).key).toBe("codex");
  });

  it("returns the custom icon for a PNG data URI override", () => {
    const uri = "data:image/png;base64,iVBORw0KGgo=";
    expect(resolveAgentIcon("codex", { codex: uri })).toEqual({ key: "custom", src: uri });
  });

  it("matches custom icon keys case-insensitively", () => {
    expect(resolveAgentIcon("Hermes", { hermes: "builtin:pi" }).key).toBe("pi");
  });

  it("keeps original static behavior without customIcons or on empty override", () => {
    expect(resolveAgentIcon("codex").key).toBe("codex");
    expect(resolveAgentIcon("codex", {}).key).toBe("codex");
    expect(resolveAgentIcon("codex", { codex: "" }).key).toBe("codex");
    expect(resolveAgentIcon("unknown-agent", { other: "builtin:pi" }).key).toBe("generic-agent");
  });
});

describe("resolveProviderIcon", () => {
  it("maps every built-in catalog provider to a brand icon", () => {
    const expected: Record<string, string> = {
      openai: "openai",
      anthropic: "anthropic",
      gemini: "google",
      deepseek: "deepseek",
      moonshot: "moonshot",
      dashscope: "alibaba",
      zai: "zai",
      volcengine: "bytedance",
      tencent: "tencent",
      minimax: "minimax",
      xai: "xai",
      mistral: "mistral",
      cohere: "cohere",
      groq: "groq",
      together_ai: "togetherai",
      fireworks_ai: "fireworks",
      openrouter: "openrouter",
    };
    for (const [provider, key] of Object.entries(expected)) {
      expect(resolveProviderIcon(provider)?.key).toBe(key);
    }
  });

  it("returns null for unknown providers", () => {
    expect(resolveProviderIcon("")).toBeNull();
    expect(resolveProviderIcon(undefined)).toBeNull();
    expect(resolveProviderIcon("my-upstream")).toBeNull();
  });
});
