import clsx from "clsx";
import { useState } from "react";

import { Button, Input, Tag } from "tdesign-react";

import { ConfirmDialog } from "@/components/td/ConfirmDialog";
import { useI18n } from "@/i18n";
import type { MessageKey } from "@/i18n/en";
import type { AssistantMode, AssistantSession } from "@/lib/assistantApi";

import {
  DeleteIcon as TrashIcon,
  EditIcon as PencilIcon,
  LoadingIcon,
  PlusIcon,
} from "tdesign-icons-react";

const MODE_KEYS = {
  manual: "assistant.mode.manual",
  auto_review: "assistant.mode.auto_review",
  full_auto: "assistant.mode.full_auto",
} as const;

export interface SessionListProps {
  sessions: AssistantSession[];
  selectedId: string | null;
  pendingBySession?: Record<string, number>;
  previewBySession?: Record<string, string>;
  runningIds?: string[];
  creating?: boolean;
  hasMore?: boolean;
  loadingMore?: boolean;
  hideTitle?: boolean;
  onSelect: (id: string) => void;
  onCreate: () => void | Promise<unknown>;
  onLoadMore?: () => void | Promise<unknown>;
  onRename: (id: string, title: string) => void | Promise<void>;
  onDelete: (id: string) => void | Promise<void>;
}

function relativeTime(iso: string, now: number): { key: MessageKey; count?: number } {
  const time = Date.parse(iso);
  if (Number.isNaN(time)) return { key: "assistant.relative.justNow" };
  const seconds = Math.max(0, Math.floor((now - time) / 1000));
  if (seconds < 60) return { key: "assistant.relative.justNow" };
  const minutes = Math.floor(seconds / 60);
  if (minutes < 60) return { key: "assistant.relative.minutesAgo", count: minutes };
  const hours = Math.floor(minutes / 60);
  if (hours < 24) return { key: "assistant.relative.hoursAgo", count: hours };
  return { key: "assistant.relative.daysAgo", count: Math.floor(hours / 24) };
}

/** SessionList 展示会话列表：排序、模式徽标、相对时间、待确认/运行状态与行内重命名。 */
export function SessionList({
  sessions,
  selectedId,
  pendingBySession = {},
  previewBySession = {},
  runningIds = [],
  creating = false,
  hasMore = false,
  loadingMore = false,
  hideTitle = false,
  onSelect,
  onCreate,
  onLoadMore,
  onRename,
  onDelete,
}: SessionListProps) {
  const { t } = useI18n();
  const [editingId, setEditingId] = useState<string | null>(null);
  const [editingTitle, setEditingTitle] = useState("");
  const [deleting, setDeleting] = useState<AssistantSession | null>(null);
  const [busyDelete, setBusyDelete] = useState(false);
  const sorted = [...sessions].sort((a, b) => Date.parse(b.updated_at) - Date.parse(a.updated_at));
  const now = Date.now();

  function startRename(session: AssistantSession) {
    setEditingId(session.id);
    setEditingTitle(session.title);
  }

  async function saveRename(session: AssistantSession) {
    const title = editingTitle.trim();
    setEditingId(null);
    await onRename(session.id, title);
  }

  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <div className="flex shrink-0 items-center justify-between gap-2 border-b border-line px-3 py-2">
        {hideTitle ? null : (
          <h2 className="text-sm font-semibold text-slate-900">{t("assistant.sessions")}</h2>
        )}
        <Button size="small" theme="primary" className="ml-auto min-h-10" onClick={() => void onCreate()} disabled={creating} tag="button">
          <PlusIcon className="h-4 w-4 shrink-0" />
          {t("assistant.newSession")}
        </Button>
      </div>
      <ul className="min-h-0 flex-1 space-y-1 overflow-y-auto p-2">
        {sorted.map((session) => {
          const title = session.title || t("assistant.untitled");
          const pending = pendingBySession[session.id] ?? session.pending_approval_count ?? 0;
          const running = Boolean(session.active_run_id) || runningIds.includes(session.id);
          const preview = previewBySession[session.id] ?? session.last_message_preview;
          const rel = relativeTime(session.updated_at, now);
          const selected = session.id === selectedId;
          const editing = editingId === session.id;
          const modeKey = MODE_KEYS[session.mode as AssistantMode] ?? "assistant.mode.manual";
          return (
            <li key={session.id}>
              <div
                className={clsx(
                  "rounded-xl border transition-colors",
                  selected
                    ? "border-blue-300 bg-blue-50/70 dark:border-blue-500/40 dark:bg-blue-500/10"
                    : "border-transparent hover:border-line hover:bg-surface-hover/70",
                )}
              >
                {editing ? (
                  <div className="space-y-2 p-2.5">
                    <label className="block">
                      <span className="sr-only">{t("assistant.rename")}</span>
                      <Input
                        value={editingTitle}
                        autofocus
                        onChange={(value) => setEditingTitle(value)}
                        onKeydown={(_value, context) => {
                          const event = context.e;
                          if (event.key === "Enter") {
                            event.preventDefault();
                            void saveRename(session);
                          } else if (event.key === "Escape") {
                            setEditingId(null);
                          }
                        }}
                      />
                    </label>
                    <div className="flex gap-2">
                      <Button size="small" theme="primary" className="min-h-11 flex-1" onClick={() => void saveRename(session)} tag="button">
                        {t("assistant.save")}
                      </Button>
                      <Button
                        size="small"
                        theme="default"
                        variant="outline"
                        className="min-h-11 flex-1"
                        onClick={() => setEditingId(null)}
                        tag="button"
                      >
                        {t("assistant.cancel")}
                      </Button>
                    </div>
                  </div>
                ) : (
                  <div className="flex items-start gap-1 p-2">
                    <Button
                      type="button"
                      theme="default"
                      variant="text"
                      tag="button"
                      onClick={() => onSelect(session.id)}
                      aria-current={selected ? "true" : undefined}
                      className="min-w-0 flex-1 !h-auto flex-col items-stretch justify-start gap-0 rounded-lg px-1 py-0.5 text-left [&_.t-button__text]:flex [&_.t-button__text]:w-full [&_.t-button__text]:flex-col [&_.t-button__text]:items-stretch [&_.t-button__text]:text-left"
                    >
                      <span className="flex items-center gap-1.5">
                        <span
                          className="min-w-0 flex-1 truncate text-sm font-medium text-slate-800"
                          title={title}
                        >
                          {title}
                        </span>
                        {running ? (
                          <Tag
                            theme="primary"
                            variant="light"
                            size="small"
                            className="shrink-0"
                            icon={<LoadingIcon className="h-3 w-3 shrink-0 motion-safe:animate-spin" />}
                          >
                            {t("assistant.sessions.running")}
                          </Tag>
                        ) : null}
                      </span>
                      <span className="mt-1 flex flex-wrap items-center gap-1.5">
                        <Tag
                          theme={
                            session.mode === "full_auto"
                              ? "danger"
                              : session.mode === "auto_review"
                                ? "warning"
                                : "default"
                          }
                          variant="light"
                          size="small"
                        >
                          {t(modeKey)}
                        </Tag>
                        {pending > 0 ? (
                          <Tag
                            theme="warning"
                            variant="light"
                            size="small"
                            icon={<span aria-hidden="true">!</span>}
                          >
                            {t("assistant.sessions.pending", { count: pending })}
                          </Tag>
                        ) : null}
                        <span className="text-[11px] text-slate-500">
                          {t(rel.key, rel.count !== undefined ? { count: rel.count } : undefined)}
                        </span>
                      </span>
                      {preview ? (
                        <span className="mt-1 block truncate text-xs text-slate-500">{preview}</span>
                      ) : null}
                    </Button>
                    <div className="flex shrink-0 items-center gap-0.5">
                      <Button
                        type="button"
                        theme="default"
                        variant="text"
                        shape="square"
                        size="small"
                        tag="button"
                        title={t("assistant.rename")}
                        onClick={() => startRename(session)}
                        className="inline-flex h-8 w-8 items-center justify-center rounded-lg text-slate-400 hover:bg-surface-hover hover:text-slate-700"
                      >
                        <PencilIcon className="h-4 w-4 shrink-0" />
                      </Button>
                      <Button
                        type="button"
                        theme="default"
                        variant="text"
                        shape="square"
                        size="small"
                        tag="button"
                        title={t("assistant.delete")}
                        onClick={() => setDeleting(session)}
                        className="inline-flex h-8 w-8 items-center justify-center rounded-lg text-slate-400 hover:bg-red-50 hover:text-red-600"
                      >
                        <TrashIcon className="h-4 w-4 shrink-0" />
                      </Button>
                    </div>
                  </div>
                )}
              </div>
            </li>
          );
        })}
      </ul>
      {hasMore && onLoadMore ? (
        <div className="shrink-0 border-t border-line p-2">
          <Button
            theme="default"
            variant="outline"
            className="min-h-11 w-full"
            onClick={() => void onLoadMore()}
            disabled={loadingMore}
            tag="button"
          >
            {t("assistant.sessions.loadMore")}
          </Button>
        </div>
      ) : null}
      <ConfirmDialog
        open={deleting !== null}
        title={t("assistant.deleteTitle")}
        description={t("assistant.deleteText")}
        confirmLabel={t("assistant.delete")}
        danger
        busy={busyDelete}
        onCancel={() => setDeleting(null)}
        onConfirm={() => {
          if (!deleting) return;
          setBusyDelete(true);
          void Promise.resolve(onDelete(deleting.id)).finally(() => {
            setBusyDelete(false);
            setDeleting(null);
          });
        }}
      />
    </div>
  );
}
