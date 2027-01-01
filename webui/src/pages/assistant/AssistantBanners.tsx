import { Button } from "tdesign-react";

import { useI18n } from "@/i18n";
import type { AssistantMode } from "@/lib/assistantApi";

import { AlertIcon, InfoIcon } from "./icons";

export interface AssistantBannersProps {
  compact: boolean;
  currentMode: AssistantMode;
  modeNotice: string;
  helpOpen: boolean;
  sessionsError: boolean;
  onRetrySessions: () => void;
}

/** AssistantBanners 渲染模式告警、运行中切换提示、使用说明与会话列表加载失败提示。 */
export function AssistantBanners({
  compact,
  currentMode,
  modeNotice,
  helpOpen,
  sessionsError,
  onRetrySessions,
}: AssistantBannersProps) {
  const { t } = useI18n();
  if (!(currentMode === "full_auto" || currentMode === "auto_review" || modeNotice || helpOpen || sessionsError)) {
    return null;
  }
  return (
    <div className={compact ? "shrink-0 space-y-2 px-3 pt-2" : "shrink-0 space-y-2"}>
      {currentMode === "full_auto" ? (
        <p
          role="alert"
          className="flex items-start gap-2 rounded-xl border border-red-200 bg-red-50 px-3 py-2 text-xs font-medium text-red-800"
        >
          <AlertIcon className="mt-0.5 h-3.5 w-3.5 shrink-0" />
          <span>{t("assistant.mode.fullAutoBanner")}</span>
        </p>
      ) : null}
      {currentMode === "auto_review" ? (
        <p
          role="status"
          className="flex items-start gap-2 rounded-xl border border-amber-200 bg-amber-50 px-3 py-2 text-xs text-amber-900"
        >
          <AlertIcon className="mt-0.5 h-3.5 w-3.5 shrink-0" />
          <span>{t("assistant.mode.autoReviewBanner")}</span>
        </p>
      ) : null}
      {modeNotice ? (
        <p
          role="status"
          className="flex items-start gap-2 rounded-xl border border-amber-200 bg-amber-50 px-3 py-2 text-xs text-amber-900"
        >
          <InfoIcon className="mt-0.5 h-3.5 w-3.5 shrink-0" />
          <span>{modeNotice}</span>
        </p>
      ) : null}
      {helpOpen ? (
        <div
          id="assistant-help"
          role="region"
          aria-label={t("assistant.top.helpTitle")}
          className="rounded-xl border border-line bg-surface-muted/60 p-3 text-xs leading-relaxed text-slate-600 shadow-sm"
        >
          <h2 className="flex items-center gap-1.5 font-semibold text-slate-800">
            <InfoIcon className="h-3.5 w-3.5 shrink-0 text-blue-600 dark:text-blue-300" />
            {t("assistant.top.helpTitle")}
          </h2>
          <p className="mt-1.5">{t("assistant.top.helpText")}</p>
          <p className="mt-1 text-slate-500">{t("assistant.mode.manualHint")}</p>
        </div>
      ) : null}
      {sessionsError ? (
        <p
          role="alert"
          className="flex items-start gap-2 rounded-xl border border-red-200 bg-red-50 px-3 py-2 text-xs text-red-700"
        >
          <AlertIcon className="mt-0.5 h-3.5 w-3.5 shrink-0" />
          <span>
            {t("assistant.err.network")}{" "}
            <Button
              theme="default"
              variant="text"
              className="inline-flex min-h-9 items-center font-medium underline"
              onClick={onRetrySessions}
            >
              {t("assistant.settings.retry")}
            </Button>
          </span>
        </p>
      ) : null}
    </div>
  );
}
