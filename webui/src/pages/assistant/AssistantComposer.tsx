import clsx from "clsx";
import { useEffect, useRef, type ComponentRef, RefObject } from "react";
import { Button, Select } from "tdesign-react";
import { ChatSender } from "@tdesign-react/chat";
import { SendIcon, StopCircleIcon } from "tdesign-icons-react";

import { useI18n } from "@/i18n";
import type { MessageKey } from "@/i18n/en";
import { ASSISTANT_MODES, type AssistantMode } from "@/lib/assistantApi";

const MODE_KEYS: Record<AssistantMode, MessageKey> = {
  manual: "assistant.mode.manual",
  auto_review: "assistant.mode.auto_review",
  full_auto: "assistant.mode.full_auto",
};

export interface AssistantComposerProps {
  compact: boolean;
  selectedId: string | null;
  enabled: boolean | undefined;
  ready: boolean | undefined;
  composerValue: string;
  onChange: (value: string) => void;
  onSend: (contentOverride?: string) => void;
  onStop: () => void;
  isActiveRun: boolean;
  sending: boolean;
  stopping: boolean;
  currentMode: AssistantMode;
  updatingMode: boolean;
  onModeChange: (mode: AssistantMode) => void;
  composerRef: RefObject<ComponentRef<typeof ChatSender>>;
}

/** AssistantComposer 渲染底部输入区、模式选择与发送/停止按钮。 */
export function AssistantComposer({
  compact,
  selectedId,
  enabled,
  ready,
  composerValue,
  onChange,
  onSend,
  onStop,
  isActiveRun,
  sending,
  stopping,
  currentMode,
  updatingMode,
  onModeChange,
  composerRef,
}: AssistantComposerProps) {
  const { t } = useI18n();
  const isSendBlocked = (value: string) =>
    !selectedId || isActiveRun || sending || !ready || value.trim() === "";
  const sendDisabled = isSendBlocked(composerValue);
  const sendRef = useRef<HTMLElement>(null);
  const stopRef = useRef<HTMLElement>(null);
  // 实测当前 ChatSender 实例的 actions 按钮 click 事件 composedPath 止于其 shadow root，未到达
  // document / React 根容器（根因未明，疑似组件与框架交互）；直接在按钮元素上绑定原生 click 监听，
  // 并由 e2e 覆盖真实点击 Send/Stop。
  const handlersRef = useRef({ onSend, onStop });
  handlersRef.current = { onSend, onStop };
  useEffect(() => {
    const sendEl = sendRef.current;
    const stopEl = stopRef.current;
    const handleSend = () => void handlersRef.current.onSend();
    const handleStop = () => void handlersRef.current.onStop();
    sendEl?.addEventListener("click", handleSend);
    stopEl?.addEventListener("click", handleStop);
    return () => {
      sendEl?.removeEventListener("click", handleSend);
      stopEl?.removeEventListener("click", handleStop);
    };
  }, [isActiveRun]);
  return (
    <div className={clsx("shrink-0 border-t border-line bg-surface", compact ? "px-3 py-2.5" : "px-4 py-3")}>
      <div className={compact ? undefined : "mx-auto w-full max-w-3xl"}>
        {!selectedId ? (
          <p className="mb-2 text-xs text-slate-500">{t("assistant.composer.newSessionHint")}</p>
        ) : !enabled ? (
          <p className="mb-2 text-xs text-amber-700">{t("assistant.composer.disabled")}</p>
        ) : !ready ? (
          <p className="mb-2 text-xs text-amber-700">{t("assistant.composer.notReady")}</p>
        ) : null}
        <div
          className="rounded-xl border border-line bg-surface shadow-sm transition-colors focus-within:border-blue-500 focus-within:ring-2 focus-within:ring-blue-500/20"
          onKeyDownCapture={(event) => {
            if (event.key !== "Enter") return;
            // 只拦截来自 ChatSender 输入框的 Enter：真实 shadow DOM 中事件目标被重定向为 T-CHAT-SENDER 宿主，
            // 测试替身中为 TEXTAREA；模式 Select 与 Stop 按钮的键盘操作不能被误拦截。
            const target = event.target as HTMLElement | null;
            if (target?.tagName !== "T-CHAT-SENDER" && target?.tagName !== "TEXTAREA") return;
            if (event.nativeEvent.isComposing || event.keyCode === 229 || event.shiftKey) {
              event.stopPropagation();
              return;
            }
            if (isActiveRun || sending || !ready || !selectedId || !composerValue.trim()) {
              event.preventDefault();
              event.stopPropagation();
            }
          }}
        >
          <ChatSender
            ref={composerRef}
            value={composerValue}
            placeholder={t("assistant.composer.placeholder")}
            disabled={!selectedId}
            loading={isActiveRun}
            sendBtnDisabled={isSendBlocked}
            onChange={(e) => onChange(e.detail)}
            onSend={(e) => onSend(e.detail.value)}
            onStop={() => onStop()}
          >
            <div slot="footer-prefix" className="flex min-w-0 flex-1 items-center gap-2">
              <label className="flex shrink-0 items-center gap-1.5 text-xs text-slate-500">
                <span className="sr-only shrink-0 min-[420px]:not-sr-only min-[420px]:inline">{t("assistant.mode.label")}</span>
                <div
                  className="h-9 w-auto max-w-[8.5rem] rounded-lg border-line bg-surface-muted/40 px-2 py-0 text-xs [&_input]:text-xs"
                  data-testid="assistant-mode-select"
                  title={currentMode === "manual" ? t("assistant.mode.manualHint") : t(MODE_KEYS[currentMode])}
                >
                  <Select
                    popupProps={{ destroyOnClose: true }}
                    value={currentMode}
                    disabled={!selectedId || updatingMode}
                    onChange={(value) => onModeChange(value as AssistantMode)}
                    options={ASSISTANT_MODES.map((model) => ({ value: model, label: t(MODE_KEYS[model]) }))}
                  />
                </div>
              </label>
              <span className="min-w-0 flex-1 truncate text-[11px] text-slate-500" title={t("assistant.composer.hint")}>
                {t("assistant.composer.hint")}
              </span>
            </div>
            <div slot="actions" className="flex shrink-0 items-center gap-1.5">
              {isActiveRun ? (
                <Button
                  ref={stopRef}
                  theme="default"
                  variant="outline"
                  size="small"
                  className="inline-flex min-h-9 items-center gap-1.5 rounded-lg font-medium"
                  aria-label={t("assistant.composer.stop")}
                  title={t("assistant.composer.stop")}
                  disabled={stopping}
                  tag="button"
                >
                  <StopCircleIcon className="h-4 w-4 shrink-0" />
                </Button>
              ) : null}
              <Button
                ref={sendRef}
                theme="primary"
                size="small"
                className="inline-flex min-h-9 items-center gap-1.5 rounded-lg font-medium"
                aria-label={t("assistant.composer.send")}
                title={t("assistant.composer.send")}
                disabled={sendDisabled}
                tag="button"
              >
                <SendIcon className="h-4 w-4 shrink-0" />
              </Button>
            </div>
          </ChatSender>
        </div>
      </div>
    </div>
  );
}
