import clsx from "clsx";

import { useI18n } from "@/i18n";

export interface AssistantEmptyStateProps {
  compact: boolean;
  sessionsCount: number;
  samples: string[];
  onPickSample: (sample: string) => void;
}

/** AssistantEmptyState 渲染未选中会话时的空态、示例问题与能力说明。 */
export function AssistantEmptyState({
  compact,
  sessionsCount,
  samples,
  onPickSample,
}: AssistantEmptyStateProps) {
  const { t } = useI18n();
  return (
    <div className="min-h-0 flex-1 overflow-y-auto p-4">
      <div className="mx-auto max-w-2xl space-y-4">
        <div className="rounded-2xl border border-line bg-surface-muted/40 p-4">
          <h2 className="text-base font-semibold text-slate-900">
            {sessionsCount === 0
              ? t("assistant.empty.noSessionsTitle")
              : t("assistant.composer.newSessionHint")}
          </h2>
          {sessionsCount === 0 ? (
            <p className="mt-1 text-sm text-slate-500">{t("assistant.empty.noSessionsHint")}</p>
          ) : null}
        </div>
        <div>
          <h3 className="text-sm font-semibold text-slate-800">{t("assistant.empty.samplesTitle")}</h3>
          <div className={clsx("mt-2 grid gap-2", !compact && "sm:grid-cols-2")}>
            {samples.map((sample) => (
              <button
                key={sample}
                type="button"
                onClick={() => onPickSample(sample)}
                className="min-h-11 rounded-xl border border-line bg-surface px-3 py-2 text-left text-sm text-slate-700 shadow-sm transition-colors hover:border-line-strong hover:bg-surface-hover"
              >
                {sample}
              </button>
            ))}
          </div>
        </div>
        <details open={!compact} className="group rounded-2xl border border-line bg-surface-muted/30">
          <summary className="flex min-h-11 cursor-pointer list-none items-center justify-between gap-2 px-4 py-2 text-sm font-semibold text-slate-800 [&::-webkit-details-marker]:hidden">
            {t("assistant.empty.aboutTitle")}
            <svg
              viewBox="0 0 20 20"
              aria-hidden="true"
              className="h-4 w-4 shrink-0 text-slate-500 motion-safe:transition-transform group-open:rotate-180"
              fill="none"
              stroke="currentColor"
              strokeWidth="1.6"
              strokeLinecap="round"
              strokeLinejoin="round"
            >
              <path d="M5.5 8l4.5 4.5L14.5 8" />
            </svg>
          </summary>
          <div className={clsx("grid gap-3 px-4 pb-4 text-xs text-slate-600", !compact && "sm:grid-cols-3")}>
            <div>
              <h3 className="font-semibold text-emerald-700">{t("assistant.empty.canTitle")}</h3>
              <ul className="mt-1 list-disc space-y-1 pl-4">
                <li>{t("assistant.empty.can1")}</li>
                <li>{t("assistant.empty.can2")}</li>
                <li>{t("assistant.empty.can3")}</li>
                <li>{t("assistant.empty.can4")}</li>
              </ul>
            </div>
            <div>
              <h3 className="font-semibold text-red-700">{t("assistant.empty.limitsTitle")}</h3>
              <ul className="mt-1 list-disc space-y-1 pl-4">
                <li>{t("assistant.empty.limit1")}</li>
                <li>{t("assistant.empty.limit2")}</li>
                <li>{t("assistant.empty.limit3")}</li>
                <li>{t("assistant.empty.limit4")}</li>
              </ul>
            </div>
            <div>
              <h3 className="font-semibold text-slate-700">{t("assistant.empty.dataTitle")}</h3>
              <ul className="mt-1 list-disc space-y-1 pl-4">
                <li>{t("assistant.empty.data1")}</li>
                <li>{t("assistant.empty.data2")}</li>
                <li>{t("assistant.empty.data3")}</li>
              </ul>
            </div>
          </div>
        </details>
      </div>
    </div>
  );
}
