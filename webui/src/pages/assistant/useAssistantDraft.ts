import { useState } from "react";

export interface AssistantDraftState {
  draftBySession: Record<string, string>;
  composerValue: string;
  setDraft: (sessionId: string, value: string) => void;
  clearDraft: (sessionId: string) => void;
  pickSample: (sample: string) => Promise<void>;
}

/** useAssistantDraft 管理按会话保存的草稿、当前输入值与示例填入。 */
export function useAssistantDraft({
  selectedId,
  createSession,
  onFocusComposer,
}: {
  selectedId: string | null;
  createSession: () => Promise<string | null>;
  onFocusComposer: () => void;
}): AssistantDraftState {
  const [draftBySession, setDraftBySession] = useState<Record<string, string>>({});
  const composerValue = selectedId ? draftBySession[selectedId] ?? "" : "";

  function setDraft(sessionId: string, value: string) {
    setDraftBySession((prev) => ({ ...prev, [sessionId]: value }));
  }

  function clearDraft(sessionId: string) {
    setDraftBySession((prev) => ({ ...prev, [sessionId]: "" }));
  }

  async function pickSample(sample: string) {
    let sessionId = selectedId;
    if (!sessionId) sessionId = await createSession();
    if (!sessionId) return;
    setDraft(sessionId, sample);
    onFocusComposer();
  }

  return { draftBySession, composerValue, setDraft, clearDraft, pickSample };
}
