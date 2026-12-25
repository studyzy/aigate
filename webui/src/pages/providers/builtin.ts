import type { ProviderCatalogModel, ProviderCatalogProvider } from "@/api/types";
import { inputToNanos, NANOS_PER_UNIT, nanosToInput } from "@/lib/nanos";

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

const DECIMAL_PRICE_PATTERN = /^\d+(?:\.\d+)?$/;

/** catalogPriceNanos 把目录参考价转成纳元串；空串或非法值按 0，超过 9 位小数按 half-up 舍入到 9 位。 */
function catalogPriceNanos(raw: string): string {
  const text = raw.trim();
  if (!DECIMAL_PRICE_PATTERN.test(text)) return "0";
  const [whole, fraction = ""] = text.split(".");
  if (fraction.length <= 9) return inputToNanos(text) ?? "0";
  let nanos = BigInt(whole) * NANOS_PER_UNIT + BigInt(fraction.slice(0, 9));
  if (fraction.charAt(9) >= "5") nanos += 1n;
  return inputToNanos(nanosToInput(nanos.toString())) ?? "0";
}

/** catalogPriceBase 把目录里每百万美元价目转成纳元基础费率；无价目返回 null，空串或非法值按 0 计。 */
export function catalogPriceBase(model: ProviderCatalogModel): CatalogPriceBase | null {
  const pricing = model.pricing;
  if (!pricing) return null;
  return {
    input_nanos: catalogPriceNanos(pricing.input_per_million),
    output_nanos: catalogPriceNanos(pricing.output_per_million),
    cache_read_nanos: catalogPriceNanos(pricing.cache_read_per_million),
    cache_write_nanos: catalogPriceNanos(pricing.cache_write_per_million),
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
