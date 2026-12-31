import { Select } from "tdesign-react";
import { InternetIcon } from "tdesign-icons-react";

import { useI18n, type Lang } from "@/i18n";

export function LangSwitch() {
  const { pref, setLang, t } = useI18n();
  const options = [
    { value: "system", label: t("lang.system") },
    { value: "en", label: t("lang.en") },
    { value: "zh-CN", label: t("lang.zh-CN") },
  ];
  return (
    <div data-testid="lang-switch">
      <label className="flex items-center gap-1.5 text-sm text-slate-600 sm:gap-2">
        <span aria-hidden="true" data-switch-icon="lang" className="inline-flex h-4 w-4 shrink-0 items-center justify-center">
          <InternetIcon size={16} />
        </span>
        <span className="sr-only font-medium sm:not-sr-only">{t("lang.label")}</span>
        {/* TDesign .t-select__wrap/.t-select-input 都是 width:100%，必须由外层定宽容器约束；不要用 Tailwind 类覆盖 .t-select__wrap 宽度（依赖 CSS 加载顺序） */}
        <div className="w-[98px] sm:w-[100px]">
          <Select
            value={pref}
            options={options}
            onChange={(value) => setLang(value as Lang)}
            popupProps={{ destroyOnClose: true }}
            size="medium"
          />
        </div>
      </label>
    </div>
  );
}
