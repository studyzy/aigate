import { useQueryClient } from "@tanstack/react-query";
import { useEffect, useState } from "react";

import { useI18n } from "@/i18n";
import type { MessageKey } from "@/i18n/en";
import {
  classifyAssistantError,
  updateAssistantSession,
  type AssistantMode,
  type AssistantSessionDetail,
} from "@/lib/assistantApi";

const MODE_KEYS: Record<AssistantMode, MessageKey> = {
  manual: "assistant.mode.manual",
  auto_review: "assistant.mode.auto_review",
  full_auto: "assistant.mode.full_auto",
};

export interface AssistantModeState {
  currentMode: AssistantMode;
  pendingMode: AssistantMode | null;
  setPendingMode: (mode: AssistantMode | null) => void;
  updatingMode: boolean;
  modeNotice: string;
  setModeNotice: (notice: string) => void;
  applyMode: (mode: AssistantMode) => Promise<void>;
  handleModeChange: (mode: AssistantMode) => void;
}

/** useAssistantMode 管理审批模式切换、完全放行确认态与运行中切换提示。 */
export function useAssistantMode({
  selectedId,
  detail,
  isActiveRun,
  onError,
}: {
  selectedId: string | null;
  detail: AssistantSessionDetail | undefined;
  isActiveRun: boolean;
  onError: (message: string) => void;
}): AssistantModeState {
  const { t } = useI18n();
  const queryClient = useQueryClient();
  const [pendingMode, setPendingMode] = useState<AssistantMode | null>(null);
  const [updatingMode, setUpdatingMode] = useState(false);
  const [modeNotice, setModeNotice] = useState("");
  const currentMode: AssistantMode = detail?.session.mode ?? "manual";

  useEffect(() => {
    setModeNotice("");
  }, [selectedId]);

  function errorTextFor(err: unknown): string {
    const info = classifyAssistantError(err);
    return t(info.key, info.detail ? { detail: info.detail } : undefined);
  }

  async function applyMode(next: AssistantMode) {
    if (!selectedId) return;
    const previousMode = detail?.session.mode ?? "manual";
    const wasRunning = isActiveRun;
    setUpdatingMode(true);
    onError("");
    try {
      const updated = await updateAssistantSession(selectedId, { mode: next });
      queryClient.setQueryData<AssistantSessionDetail>(["assistant-session", selectedId], (old) =>
        old ? { ...old, session: { ...old.session, ...updated } } : old,
      );
      void queryClient.invalidateQueries({ queryKey: ["assistant-sessions"] });
      void queryClient.invalidateQueries({ queryKey: ["assistant-session", selectedId] });
      setModeNotice(
        wasRunning && previousMode !== next
          ? t("assistant.mode.changeDuringRun", { mode: t(MODE_KEYS[previousMode]) })
          : "",
      );
    } catch (err) {
      onError(errorTextFor(err));
    } finally {
      setUpdatingMode(false);
    }
  }

  function handleModeChange(next: AssistantMode) {
    if (!selectedId || next === currentMode) return;
    if (next === "full_auto") {
      setPendingMode(next);
      return;
    }
    void applyMode(next);
  }

  return {
    currentMode,
    pendingMode,
    setPendingMode,
    updatingMode,
    modeNotice,
    setModeNotice,
    applyMode,
    handleModeChange,
  };
}
