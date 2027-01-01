import { Alert, Button } from "tdesign-react";

import { useI18n } from "@/i18n";
import type { AssistantMode } from "@/lib/assistantApi";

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
        <div role="alert">
          <Alert
            theme="error"
            message={t("assistant.mode.fullAutoBanner")}
            className="text-xs font-medium"
          />
        </div>
      ) : null}
      {currentMode === "auto_review" ? (
        <div role="status">
          <Alert
            theme="warning"
            message={t("assistant.mode.autoReviewBanner")}
            className="text-xs"
          />
        </div>
      ) : null}
      {modeNotice ? (
        <div role="status">
          <Alert theme="warning" message={modeNotice} className="text-xs" />
        </div>
      ) : null}
      {helpOpen ? (
        <div id="assistant-help" role="region" aria-label={t("assistant.top.helpTitle")}>
          <Alert
            theme="info"
            className="text-xs"
            title={<h2 className="text-sm font-semibold">{t("assistant.top.helpTitle")}</h2>}
            message={
              <>
                <p>{t("assistant.top.helpText")}</p>
                <p className="mt-1 text-slate-500">{t("assistant.mode.manualHint")}</p>
              </>
            }
          />
        </div>
      ) : null}
      {sessionsError ? (
        <div role="alert">
          <Alert
            theme="error"
            className="text-xs"
            message={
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
            }
          />
        </div>
      ) : null}
    </div>
  );
}
