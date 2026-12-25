import type { ProviderCatalogModel, ProviderCatalogProvider } from "@/api/types";
import { inputToNanos } from "@/lib/nanos";

/** CatalogPriceBase 是价目快照的基础费率（纳元/百万 token 的十进制字符串）。 */
export interface CatalogPriceBase {
  input_nanos: string;
  output_nanos: string;
  cache_read_nanos: string;
  cache_write_nanos: string;
}

/** catalogProviderByKey 按 key 精确匹配内置供应商目录条目；空 key 恒不匹配。 */
export function catalogProviderByKey(providers: ProviderCatalogProvider[], key: string): ProviderCatalogProvider | undefined {
  if (key === "") return undefined;
  return providers.find((p) => p.key === key);
}

/** catalogPriceBase 把目录里每百万美元价目转成纳元基础费率；无价目返回 null，空串或非法值按 0 计。 */
export function catalogPriceBase(model: ProviderCatalogModel): CatalogPriceBase | null {
  const pricing = model.pricing;
  if (!pricing) return null;
  return {
    input_nanos: inputToNanos(pricing.input_per_million) ?? "0",
    output_nanos: inputToNanos(pricing.output_per_million) ?? "0",
    cache_read_nanos: inputToNanos(pricing.cache_read_per_million) ?? "0",
    cache_write_nanos: inputToNanos(pricing.cache_write_per_million) ?? "0",
  };
}

/** catalogModelFields 组装新建上游模型的字段与可选价目写入体；未导入价目或无价目时 price 为 null。 */
export function catalogModelFields(
  provider: string,
  url: string,
  model: ProviderCatalogModel,
  importPrices: boolean,
  now: Date,
): {
  fields: Record<string, unknown>;
  price: { currency: string; effective_at: string; peak_hours: string; base: CatalogPriceBase; rates: never[] } | null;
} {
  const fields: Record<string, unknown> = {
    provider,
    model_id: model.id,
    model_name: model.name || model.id,
    url,
    protocol_types: model.protocols,
    enabled: true,
    rpm_limit: 0,
    tpm_limit: 0,
    context_window: model.context_window,
    max_output_tokens: model.max_output_tokens,
    supports_image: model.supports_image,
    effort_levels: model.effort_levels,
  };
  const base = importPrices ? catalogPriceBase(model) : null;
  if (base === null) return { fields, price: null };
  fields.currency = "USD";
  return {
    fields,
    price: { currency: "USD", effective_at: now.toISOString(), peak_hours: "{}", base, rates: [] },
  };
}