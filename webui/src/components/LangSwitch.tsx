import { useI18n, type Lang } from "@/i18n";

function GlobeIcon() {
  return (
    <svg
      viewBox="0 0 20 20"
      aria-hidden="true"
      className="h-3.5 w-3.5 shrink-0 sm:h-4 sm:w-4"
      fill="none"
      stroke="currentColor"
      strokeWidth="1.6"
      strokeLinecap="round"
      strokeLinejoin="round"
    >
      <circle cx="10" cy="10" r="7" />
      <path d="M3 10h14M10 3a11.5 11.5 0 010 14M10 3a11.5 11.5 0 000 14" />
    </svg>
  );
}

export function LangSwitch() {
  const { pref, setLang, t } = useI18n();
  return (
    <label className="flex items-center gap-1.5 text-sm text-slate-600 sm:gap-2">
      <GlobeIcon />
      <span className="hidden font-medium sm:inline">{t("lang.label")}</span>
      <select
        aria-label={t("lang.label")}
        className="rounded-md border border-line-strong bg-surface px-2 py-1 text-sm"
        value={pref}
        onChange={(e) => setLang(e.target.value as Lang)}
      >
        <option value="system">{t("lang.system")}</option>
        <option value="en">{t("lang.en")}</option>
        <option value="zh-CN">{t("lang.zh-CN")}</option>
      </select>
    </label>
  );
}
