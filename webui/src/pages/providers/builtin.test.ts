import { describe, expect, it } from "vitest";
import type { ProviderCatalogModel, ProviderCatalogProvider } from "@/api/types";
import { catalogModelFields, catalogPriceBase, catalogProviderByKey } from "./builtin";

const model: ProviderCatalogModel = {
  id: "deepseek-chat", name: "deepseek-chat", protocols: ["openai-completions"],
  context_window: 131072, max_output_tokens: 8192, supports_image: false, effort_levels: [],
  pricing: { currency: "USD", input_per_million: "0.28", output_per_million: "1.1", cache_read_per_million: "0.028", cache_write_per_million: "" },
};
const provider: ProviderCatalogProvider = {
  key: "deepseek", name: "DeepSeek", default_url: "https://api.deepseek.com/v1",
  protocols: ["openai-completions"], models: [model],
};

describe("builtin catalog helpers", () => {
  it("finds a provider by exact key", () => {
    expect(catalogProviderByKey([provider], "deepseek")?.name).toBe("DeepSeek");
    expect(catalogProviderByKey([provider], "")).toBeUndefined();
    expect(catalogProviderByKey([provider], "DeepSeek")).toBeUndefined();
  });
  it("converts per-million USD strings to nanos with empty as zero", () => {
    expect(catalogPriceBase(model)).toEqual({
      input_nanos: "280000000", output_nanos: "1100000000", cache_read_nanos: "28000000", cache_write_nanos: "0",
    });
    expect(catalogPriceBase({ ...model, pricing: undefined })).toBeNull();
  });
  it("rounds long-decimal prices half-up to nanos precision instead of zeroing", () => {
    const long = {
      ...model,
      pricing: {
        currency: "USD",
        input_per_million: "0.0833333333333333",
        output_per_million: "1.2345678905",
        cache_read_per_million: "0.9999999999",
        cache_write_per_million: "abc",
      },
    };
    expect(catalogPriceBase(long)).toEqual({
      input_nanos: "83333333", output_nanos: "1234567891", cache_read_nanos: "1000000000", cache_write_nanos: "0",
    });
  });
  it("builds create fields and price body with currency", () => {
    const now = new Date("2026-12-25T00:00:00.000Z");
    const { fields, price } = catalogModelFields("deepseek", "https://api.deepseek.com/v1", model, true, now);
    expect(fields).toMatchObject({
      provider: "deepseek", model_id: "deepseek-chat", model_name: "deepseek-chat",
      url: "https://api.deepseek.com/v1", protocol_types: ["openai-completions"],
      enabled: true, rpm_limit: 0, tpm_limit: 0, context_window: 131072,
      max_output_tokens: 8192, supports_image: false, effort_levels: [], currency: "USD",
    });
    expect(price).toEqual({
      currency: "USD", effective_at: "2026-12-25T00:00:00.000Z", peak_hours: "{}",
      base: { input_nanos: "280000000", output_nanos: "1100000000", cache_read_nanos: "28000000", cache_write_nanos: "0" },
      rates: [],
    });
  });
  it("omits currency and price when import disabled or unpriced", () => {
    const now = new Date("2026-12-25T00:00:00.000Z");
    const off = catalogModelFields("deepseek", "https://api.deepseek.com/v1", model, false, now);
    expect(off.price).toBeNull();
    expect("currency" in off.fields).toBe(false);
    const unpriced = catalogModelFields("deepseek", "https://api.deepseek.com/v1", { ...model, pricing: undefined }, true, now);
    expect(unpriced.price).toBeNull();
    expect("currency" in unpriced.fields).toBe(false);
  });
});
