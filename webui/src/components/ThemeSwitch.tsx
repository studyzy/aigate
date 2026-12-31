import { Select } from "tdesign-react";
import { SunnyIcon } from "tdesign-icons-react";

import { useI18n } from "@/i18n";
import { useTheme, type Theme } from "@/theme";

export function ThemeSwitch() {
  const { pref, setTheme } = useTheme();
  const { t } = useI18n();
  const options = [
    { value: "system", label: t("theme.system") },
    { value: "light", label: t("theme.light") },
    { value: "dark", label: t("theme.dark") },
  ];
  return (
    <div data-testid="theme-switch">
      <label className="flex items-center gap-1.5 text-sm text-slate-600 sm:gap-2">
        <span aria-hidden="true" data-switch-icon="theme" className="inline-flex h-4 w-4 shrink-0 items-center justify-center">
          <SunnyIcon size={16} />
        </span>
        <span className="sr-only font-medium sm:not-sr-only">{t("theme.label")}</span>
        <div className="w-[98px] sm:w-[100px]">
          <Select
            value={pref}
            options={options}
            onChange={(value) => setTheme(value as Theme)}
            popupProps={{ destroyOnClose: true }}
            size="medium"
          />
        </div>
      </label>
    </div>
  );
}
