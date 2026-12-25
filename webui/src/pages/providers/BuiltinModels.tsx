import { useState } from "react";

import type { ProviderCatalogModel } from "@/api/types";
import { Input } from "@/components/ui/primitives";
import { useI18n } from "@/i18n";

// BuiltinModels 是新建/编辑供应商抽屉里的内置模型清单：搜索过滤、勾选待创建，并决定是否同时导入参考价。
export function BuiltinModels({
  models,
  selected,
  disabledIDs,
  onToggle,
  importPrices,
  onImportPricesChange,
  priceImportAvailable,
}: {
  models: ProviderCatalogModel[];
  selected: Set<string>;
  disabledIDs: Set<string>;
  onToggle: (id: string) => void;
  importPrices: boolean;
  onImportPricesChange: (on: boolean) => void;
  priceImportAvailable: boolean;
}) {
  const { t } = useI18n();
  const [search, setSearch] = useState("");
  const needle = search.trim().toLowerCase();
  const visible =
    needle === ""
      ? models
      : models.filter((m) => m.id.toLowerCase().includes(needle) || m.name.toLowerCase().includes(needle));
  return (
    <div className="rounded-lg border border-line p-3">
      <div className="mb-2 flex items-center justify-between gap-2">
        <div className="text-sm font-medium text-slate-700">{t("provider.builtinModels")}</div>
        {priceImportAvailable ? (
          <label className="flex items-center gap-2 text-xs">
            <input
              type="checkbox"
              checked={importPrices}
              onChange={(e) => onImportPricesChange(e.target.checked)}
              data-testid="builtin-price-import"
            />
            {t("provider.builtinPrice")}
          </label>
        ) : null}
      </div>
      <Input
        value={search}
        onChange={(e) => setSearch(e.target.value)}
        placeholder={t("provider.builtinSearch")}
        aria-label={t("provider.builtinSearch")}
        data-testid="builtin-search"
      />
      <div className="mt-2 max-h-56 space-y-1 overflow-y-auto">
        {visible.map((model) => {
          const disabled = disabledIDs.has(model.id);
          return (
            <label key={model.id} className="flex items-start gap-2 text-sm">
              <input
                type="checkbox"
                className="mt-0.5"
                checked={disabled || selected.has(model.id)}
                disabled={disabled}
                onChange={() => onToggle(model.id)}
                data-testid={"builtin-model-" + model.id}
              />
              <span className="min-w-0 flex-1">
                <span className="block truncate font-mono text-xs">{model.id}</span>
                <span className="block truncate text-xs text-slate-500">
                  {t("provider.capabilitiesSummary", {
                    context: model.context_window > 0 ? model.context_window : "—",
                    output: model.max_output_tokens > 0 ? model.max_output_tokens : "—",
                    efforts: model.effort_levels.join(",") || "—",
                  })}
                  {model.supports_image ? " · " + t("provider.imageSupported") : ""}
                  {model.pricing
                    ? " · " +
                      t("provider.builtinPriceSummary", {
                        input: model.pricing.input_per_million || "0",
                        output: model.pricing.output_per_million || "0",
                      })
                    : ""}
                </span>
              </span>
            </label>
          );
        })}
        {visible.length === 0 ? <p className="text-xs text-slate-500">{t("provider.builtinEmpty")}</p> : null}
      </div>
    </div>
  );
}
