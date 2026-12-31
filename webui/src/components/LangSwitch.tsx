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
    <div data-testid="lang-switch" className="w-[112px] sm:w-[128px]">
      <label className="flex items-center gap-1.5 text-sm text-slate-600 sm:gap-2">
        <span aria-hidden="true" data-switch-icon="lang" className="inline-flex h-4 w-4 shrink-0 items-center justify-center">
          <InternetIcon size={16} />
        </span>
        <span className="sr-only font-medium sm:not-sr-only">{t("lang.label")}</span>
        <Select
          value={pref}
          options={options}
          onChange={(value) => setLang(value as Lang)}
          popupProps={{ destroyOnClose: true }}
          size="medium"
        />
      </label>
    </div>
  );
}
