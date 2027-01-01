import { useInfiniteQuery, useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useMemo, useRef, useState } from "react";

import { useI18n } from "@/i18n";
import {
  classifyAssistantError,
  createAssistantSession,
  deleteAssistantSession,
  getAssistantConfig,
  getAssistantSession,
  listAssistantSessions,
  updateAssistantSession,
  type AssistantConfig,
  type AssistantSession,
  type AssistantSessionDetail,
} from "@/lib/assistantApi";

export interface AssistantSessionsState {
  config: AssistantConfig | undefined;
  configQuery: { isError: boolean; refetch: () => Promise<unknown> };
  ready: boolean;
  sessions: AssistantSession[];
  sessionsQuery: {
    hasNextPage: boolean;
    isFetchingNextPage: boolean;
    isError: boolean;
    fetchNextPage: () => Promise<unknown>;
    refetch: () => Promise<unknown>;
  };
  selectedId: string | null;
  setSelectedId: (id: string | null) => void;
  detail: AssistantSessionDetail | undefined;
  detailQuery: { isLoading: boolean; isError: boolean; refetch: () => Promise<unknown> };
  creating: boolean;
  previewBySession: Record<string, string>;
  createSession: () => Promise<string | null>;
  renameSession: (id: string, title: string) => Promise<void>;
  removeSession: (id: string) => Promise<void>;
}

function previewFor(detail: AssistantSessionDetail | undefined): string | undefined {
  if (!detail) return undefined;
  for (let i = detail.messages.length - 1; i >= 0; i--) {
    const content = detail.messages[i].content;
    if (content && content.trim()) return content.trim().slice(0, 80);
  }
  return undefined;
}

/** useAssistantSessions 管理助手的 config/sessions/detail 查询、会话选择与增删改。 */
export function useAssistantSessions({
  onError,
}: {
  onError: (message: string) => void;
}): AssistantSessionsState {
  const { t } = useI18n();
  const queryClient = useQueryClient();
  const autoSelectedRef = useRef(false);
  const [creating, setCreating] = useState(false);
  const [selectedId, setSelectedId] = useState<string | null>(null);

  const configQuery = useQuery({
    queryKey: ["assistant-config"],
    queryFn: getAssistantConfig,
  });
  const sessionsQuery = useInfiniteQuery({
    queryKey: ["assistant-sessions"],
    queryFn: ({ pageParam }) => listAssistantSessions(pageParam, 50),
    initialPageParam: 1,
    getNextPageParam: (lastPage) =>
      lastPage.page * lastPage.page_size < lastPage.total ? lastPage.page + 1 : undefined,
  });
  const detailQuery = useQuery({
    queryKey: ["assistant-session", selectedId],
    queryFn: () => getAssistantSession(selectedId as string),
    enabled: Boolean(selectedId),
  });

  const config = configQuery.data;
  const sessions = useMemo(() => {
    const seen = new Set<string>();
    const rows: AssistantSession[] = [];
    for (const page of sessionsQuery.data?.pages ?? []) {
      for (const session of page.sessions) {
        if (seen.has(session.id)) continue;
        seen.add(session.id);
        rows.push(session);
      }
    }
    return rows;
  }, [sessionsQuery.data]);
  const detail = detailQuery.data;
  const ready = Boolean(config?.enabled && config?.ready);
  const previewBySession = useMemo(() => {
    if (!selectedId) return {};
    const preview = previewFor(detail);
    return preview ? { [selectedId]: preview } : {};
  }, [selectedId, detail]);

  function errorTextFor(err: unknown): string {
    const info = classifyAssistantError(err);
    return t(info.key, info.detail ? { detail: info.detail } : undefined);
  }

  useEffect(() => {
    if (autoSelectedRef.current || selectedId) return;
    if (sessions.length > 0) {
      autoSelectedRef.current = true;
      setSelectedId(sessions[0].id);
    }
  }, [sessions, selectedId]);

  async function createSession(): Promise<string | null> {
    setCreating(true);
    onError("");
    try {
      const created = await createAssistantSession({ mode: "manual" });
      queryClient.setQueryData<AssistantSessionDetail>(["assistant-session", created.id], {
        session: created,
        messages: [],
        approvals: [],
        cards: [],
        timeline: [],
      });
      setSelectedId(created.id);
      void queryClient.invalidateQueries({ queryKey: ["assistant-sessions"] });
      return created.id;
    } catch (err) {
      onError(errorTextFor(err));
      return null;
    } finally {
      setCreating(false);
    }
  }

  async function renameSession(id: string, title: string) {
    onError("");
    try {
      const updated = await updateAssistantSession(id, { title });
      queryClient.setQueryData<AssistantSessionDetail>(["assistant-session", id], (old) =>
        old ? { ...old, session: { ...old.session, title: updated.title, updated_at: updated.updated_at } } : old,
      );
      void queryClient.invalidateQueries({ queryKey: ["assistant-sessions"] });
    } catch (err) {
      onError(errorTextFor(err));
    }
  }

  async function removeSession(id: string) {
    onError("");
    try {
      await deleteAssistantSession(id);
      if (selectedId === id) {
        const next = sessions.find((session) => session.id !== id)?.id ?? null;
        setSelectedId(next);
      }
      void queryClient.invalidateQueries({ queryKey: ["assistant-sessions"] });
    } catch (err) {
      onError(errorTextFor(err));
      throw err;
    }
  }

  return {
    config,
    configQuery: { isError: configQuery.isError, refetch: configQuery.refetch },
    ready,
    sessions,
    sessionsQuery: {
      hasNextPage: Boolean(sessionsQuery.hasNextPage),
      isFetchingNextPage: sessionsQuery.isFetchingNextPage,
      isError: sessionsQuery.isError,
      fetchNextPage: () => sessionsQuery.fetchNextPage(),
      refetch: () => sessionsQuery.refetch(),
    },
    selectedId,
    setSelectedId,
    detail,
    detailQuery: {
      isLoading: detailQuery.isLoading,
      isError: detailQuery.isError,
      refetch: () => detailQuery.refetch(),
    },
    creating,
    previewBySession,
    createSession,
    renameSession,
    removeSession,
  };
}
