import { useEffect, useMemo, useRef, useState } from "react";

import { Badge, Button } from "@/components/ui/primitives";
import { useModalA11y } from "@/components/ui/useModalA11y";
import { useI18n } from "@/i18n";
import type { MessageKey } from "@/i18n/en";
import {
  classifyAssistantError,
  type ApprovalCardData,
  type ApprovalDecisionInput,
  type ApprovalResolvedEvent,
  type ApprovalView,
} from "@/lib/assistantApi";
import { AlertIcon, BanIcon, CheckIcon, ClockIcon, XIcon } from "./icons";

const STATUS_KEYS: Record<string, MessageKey> = {
  pending: "assistant.approval.statusPending",
  approved: "assistant.approval.statusApproved",
  denied: "assistant.approval.statusDenied",
  expired: "assistant.approval.statusExpired",
  cancelled: "assistant.approval.statusCancelled",
  executed: "assistant.approval.statusExecuted",
  failed: "assistant.approval.statusFailed",
  aborted: "assistant.approval.statusAborted",
};

function StatusIcon({ status }: { status: string }) {
  if (status === "executed" || status === "approved") return <CheckIcon className="h-3.5 w-3.5 shrink-0" />;
  if (status === "failed") return <AlertIcon className="h-3.5 w-3.5 shrink-0" />;
  if (status === "denied") return <XIcon className="h-3.5 w-3.5 shrink-0" />;
  if (status === "pending" || status === "expired") return <ClockIcon className="h-3.5 w-3.5 shrink-0" />;
  if (status === "cancelled" || status === "aborted") return <BanIcon className="h-3.5 w-3.5 shrink-0" />;
  return <CheckIcon className="h-3.5 w-3.5 shrink-0" />;
}

function statusTone(status: string): "slate" | "green" | "red" | "amber" {
  if (status === "executed" || status === "approved") return "green";
  if (status === "denied" || status === "failed" || status === "aborted") return "red";
  if (status === "pending" || status === "expired") return "amber";
  return "slate";
}

const RISK_LEVEL_KEYS: Record<string, MessageKey> = {
  low: "assistant.approval.riskLow",
  medium: "assistant.approval.riskMedium",
  high: "assistant.approval.riskHigh",
};

function formatValue(value: unknown): string {
  if (value === undefined || value === null || value === "") return "—";
  if (typeof value === "string") return value;
  try {
    return JSON.stringify(value, null, 2);
  } catch {
    return String(value);
  }
}

/** targetHref 把服务端生成的资源 ID 深链到已有页面；没有匹配页面时返回 null。 */
function targetHref(card: ApprovalCardData, value: string): string | null {
  const path = card.operation.path;
  const match = /^\/admin\/(users|projects|agents)\/(?:\{[^}]+\}|[^/]+)/.exec(path);
  if (match && card.target.resource_ids && Object.values(card.target.resource_ids).includes(value)) {
    return `/ui/${match[1]}/${encodeURIComponent(value)}`;
  }
  if (/^\/admin\/user-groups\/\{[^}]+\}/.test(path)) return `/ui/groups/${encodeURIComponent(value)}`;
  if (/^\/admin\/mcp\/servers\/\{[^}]+\}/.test(path)) return `/ui/mcp/${encodeURIComponent(value)}`;
  if (/^\/admin\/keys\/\{[^}]+\}/.test(path)) return "/ui/keys";
  return null;
}

export interface ApprovalCardProps {
  card: ApprovalCardData;
  approval?: ApprovalView;
  resolved?: ApprovalResolvedEvent;
  now?: () => number;
  onDecision: (id: string, input: ApprovalDecisionInput) => Promise<void>;
  onExpired?: (id: string) => void;
}

/**
 * ApprovalCard 展示服务端生成的审批结构：接口/对象/改动/影响/风险/助手说明/原始参数/
 * 秘密字段/倒计时与执行结果。所有正文均按纯文本或 JSON 展示，不走 Markdown。
 */
export function ApprovalCard({ card, approval, resolved, now, onDecision, onExpired }: ApprovalCardProps) {
  const { t } = useI18n();
  const clock = now ?? Date.now;
  const [nowMs, setNowMs] = useState(() => clock());

  const resolvedStatus = resolved?.status;
  const approvalStatus = approval?.status;
  const baseStatus =
    resolvedStatus ||
    (approvalStatus && approvalStatus !== "pending" ? approvalStatus : undefined) ||
    card.status ||
    approvalStatus ||
    "pending";
  const expiresMs = Date.parse(card.expires_at);
  const timeoutSeconds = card.timeout_seconds || 600;
  const locallyExpired = baseStatus === "pending" && Number.isFinite(expiresMs) && expiresMs <= nowMs;
  const status = locallyExpired ? "expired" : baseStatus;
  const remaining = Number.isFinite(expiresMs) ? Math.max(0, Math.ceil((expiresMs - nowMs) / 1000)) : 0;
  const expired = status === "expired";

  const mode = card.mode || approval?.mode_snapshot || "manual";
  const source = card.source || resolved?.decided_by || card.decided_by || "";
  const decidedBy = resolved?.decided_by || card.decided_by || approval?.decided_by || "";
  const isAutoReview = mode === "auto_review" || source === "auto_review" || decidedBy === "auto_review";
  const isFullAuto = mode === "full_auto" || source === "full_auto" || decidedBy === "full_auto";

  const allSecretFields = useMemo(
    () => Array.from(new Set([...(card.secret_fields ?? []), ...(card.required_secret_fields ?? [])])),
    [card.secret_fields, card.required_secret_fields],
  );
  // 只有 required_secret_fields 里的字段才强制填写；其余 secret_fields 是可选的
  // （例如更新用户时的 password、更新设置时的 smtp_password），留空即保持原值。
  const requiredSet = useMemo(
    () => new Set(card.required_secret_fields ?? []),
    [card.required_secret_fields],
  );

  const [secrets, setSecrets] = useState<Record<string, string>>({});
  const [busy, setBusy] = useState(false);
  const [errorText, setErrorText] = useState("");
  const [denyOpen, setDenyOpen] = useState(false);
  const [denyReason, setDenyReason] = useState("");
  const notifyExpired = useRef(false);
  const denyRef = useModalA11y<HTMLDivElement>(denyOpen, () => setDenyOpen(false));

  useEffect(() => {
    if (baseStatus !== "pending") return;
    const timer = window.setInterval(() => setNowMs(clock()), 1000);
    return () => window.clearInterval(timer);
  }, [baseStatus, clock]);

  useEffect(() => {
    if (baseStatus === "pending" && locallyExpired && !notifyExpired.current) {
      notifyExpired.current = true;
      onExpired?.(card.approval_id);
    }
  }, [baseStatus, locallyExpired, onExpired, card.approval_id]);

  const requiredFilled = Array.from(requiredSet).every((field) => (secrets[field] ?? "").trim() !== "");
  const canAct = status === "pending" && !expired && !busy;
  const canApprove = canAct && requiredFilled;

  async function submitDecision(approve: boolean, reason?: string) {
    setBusy(true);
    setErrorText("");
    try {
      const input: ApprovalDecisionInput = { approve };
      if (reason && reason.trim()) input.reason = reason.trim();
      if (approve) {
        const payload: Record<string, string> = {};
        for (const field of allSecretFields) {
          const value = secrets[field] ?? "";
          if (value !== "") payload[field] = value;
        }
        if (Object.keys(payload).length > 0) input.secrets = payload;
      }
      await onDecision(card.approval_id, input);
      setSecrets({});
      setDenyOpen(false);
      setDenyReason("");
    } catch (err) {
      const info = classifyAssistantError(err, { approval: true });
      setErrorText(t(info.key, info.detail ? { detail: info.detail } : undefined));
    } finally {
      setBusy(false);
    }
  }

  const reason = resolved?.reason ?? approval?.reason ?? "";
  const httpStatus = resolved?.http_status ?? card.http_status ?? approval?.http_status ?? 0;
  const executedFlag = resolved?.executed ?? card.executed;
  const isExecuted = status === "executed" || (executedFlag === true && status === "approved");
  const isFailed = status === "failed";

  const quickReasons = [
    t("assistant.approval.denyQuick1"),
    t("assistant.approval.denyQuick2"),
    t("assistant.approval.denyQuick3"),
  ];

  const targetEntries = Object.entries(card.target.resource_ids ?? {});
  const queryEntries = Object.entries(card.target.query_target_ids ?? {});
  const riskLevelLabel = (level: string | undefined): string => {
    if (!level) return "";
    return RISK_LEVEL_KEYS[level.toLowerCase()] ? t(RISK_LEVEL_KEYS[level.toLowerCase()]) : level;
  };

  return (
    <section
      data-testid={"approval-card-" + card.approval_id}
      aria-label={t("assistant.approval.statusLabel")}
      className="rounded-2xl border border-line bg-surface p-4 shadow-sm"
    >
      <header className="flex flex-wrap items-start justify-between gap-2">
        <div className="min-w-0">
          <div className="flex flex-wrap items-center gap-1.5">
            <Badge tone={statusTone(status)}>
              <StatusIcon status={status} />
              {t(STATUS_KEYS[status] ?? "assistant.approval.statusPending")}
            </Badge>
            {card.destructive ? (
              <Badge tone="red">
                <AlertIcon className="h-3 w-3 shrink-0" />
                {t("assistant.approval.destructive")}
              </Badge>
            ) : null}
            {card.risk_level || card.risk_score > 0 ? (
              <Badge tone={card.risk_level === "high" ? "red" : card.risk_level === "medium" ? "amber" : "slate"}>
                {card.risk_level ? `${riskLevelLabel(card.risk_level)} · ` : ""}
                {t("assistant.approval.riskScore")} {card.risk_score}
              </Badge>
            ) : null}
          </div>
          <div className="mt-2 break-words text-sm font-semibold text-slate-900">
            {card.operation.label || `${card.operation.method} ${card.operation.path}`}
          </div>
        </div>
      </header>

      {isFullAuto ? (
        <p className="mt-3 flex items-start gap-2 rounded-lg border border-red-200 bg-red-50 px-3 py-2 text-xs font-medium text-red-700">
          <AlertIcon className="mt-0.5 h-3.5 w-3.5 shrink-0" />
          <span>
          {t("assistant.approval.fullAutoWarning")}
          {source === "full_auto" || card.decided_by === "full_auto" || decidedBy === "full_auto" ? (
            <span className="mt-1 block">{t("assistant.approval.fullAutoAutoApproved")}</span>
          ) : null}
          </span>
        </p>
      ) : null}

      <div className="mt-3 space-y-3 text-sm">
        <div className="rounded-xl border border-line bg-surface-muted/40 px-3 py-2.5">
          <div className="text-[11px] font-semibold uppercase tracking-wide text-slate-500">{t("assistant.approval.operation")}</div>
          <div className="mt-1 break-all font-mono text-xs text-slate-800">
            {card.operation.method} {card.operation.path}
          </div>
        </div>

        {targetEntries.length > 0 || queryEntries.length > 0 ? (
          <div>
            <div className="text-[11px] font-semibold uppercase tracking-wide text-slate-500">{t("assistant.approval.target")}</div>
            {targetEntries.length > 0 ? (
              <div className="mt-1 flex flex-wrap gap-x-3 gap-y-1 text-xs text-slate-700">
                <span className="text-slate-500">{t("assistant.approval.resourceIds")}:</span>
                {targetEntries.map(([key, value]) => {
                  const href = targetHref(card, value);
                  return (
                    <span key={key}>
                      {key}:
                      {href ? (
                        <a
                          href={href}
                          className="ml-1 inline-flex min-h-11 items-center text-indigo-600 underline hover:text-indigo-700"
                        >
                          {value}
                        </a>
                      ) : (
                        <span className="ml-1 font-mono">{value}</span>
                      )}
                    </span>
                  );
                })}
              </div>
            ) : null}
            {queryEntries.length > 0 ? (
              <div className="mt-1 flex flex-wrap gap-x-3 gap-y-1 text-xs text-slate-700">
                <span className="text-slate-500">{t("assistant.approval.queryTargetIds")}:</span>
                {queryEntries.map(([key, value]) => (
                  <span key={key}>
                    {key}:<span className="ml-1 font-mono">{value}</span>
                  </span>
                ))}
              </div>
            ) : null}
          </div>
        ) : null}

        {card.changes.length > 0 ? (
          <div>
            <div className="text-[11px] font-semibold uppercase tracking-wide text-slate-500">{t("assistant.approval.changes")}</div>
            <ul className="mt-1 space-y-1.5">
              {card.changes.map((change, index) => (
                <li key={index} className="rounded-xl border border-line bg-surface-muted/40 px-3 py-2 text-xs">
                  <div className="font-medium text-slate-800">
                    {change.field}
                    {change.sensitive ? (
                      <span className="ml-2 text-slate-500">{t("assistant.approval.masked")}</span>
                    ) : null}
                  </div>
                  <div className="mt-1 grid gap-1 break-all font-mono text-[11px] text-slate-700">
                    <div>
                      <span className="mr-1 font-sans text-slate-500">{t("assistant.approval.from")}:</span>
                      <span className="whitespace-pre-wrap">{formatValue(change.from)}</span>
                    </div>
                    <div>
                      <span className="mr-1 font-sans text-slate-500">{t("assistant.approval.to")}:</span>
                      <span className="whitespace-pre-wrap">{formatValue(change.to)}</span>
                    </div>
                  </div>
                </li>
              ))}
            </ul>
          </div>
        ) : null}

        {card.impact_label ? (
          <div>
            <div className="text-[11px] font-semibold uppercase tracking-wide text-slate-500">{t("assistant.approval.impact")}</div>
            <p className="mt-1 whitespace-pre-wrap rounded-xl border border-line bg-surface-muted/40 px-3 py-2 text-xs text-slate-700">{card.impact_label}</p>
          </div>
        ) : null}

        {card.reason ? (
          <div>
            <div className="text-[11px] font-semibold uppercase tracking-wide text-slate-500">{t("assistant.approval.reasonLabel")}</div>
            <p className="mt-1 whitespace-pre-wrap rounded-xl border border-line bg-surface-muted/40 px-3 py-2 text-xs text-slate-700">
              {card.reason}
            </p>
          </div>
        ) : null}

        {isAutoReview ? (
          <div className="rounded-xl border border-amber-200 bg-amber-50/60 px-3 py-2.5 text-xs text-amber-900">
            <div className="font-semibold">{t("assistant.approval.autoConclusion")}</div>
            <div className="mt-1 flex flex-wrap gap-x-4 gap-y-1">
              <span>
                {t("assistant.approval.riskScore")}: {resolved?.risk_score ?? card.risk_score}
              </span>
              <span>
                {t("assistant.approval.riskThreshold")}:{" "}
                {resolved?.risk_threshold ?? card.risk_threshold ?? "—"}
              </span>
              <span>
                {t("assistant.approval.riskLevel")}: {riskLevelLabel(resolved?.risk_level || card.risk_level) || "—"}
              </span>
            </div>
            {reason ? <p className="mt-1 whitespace-pre-wrap break-all">{reason}</p> : null}
          </div>
        ) : null}

        {card.raw_arguments !== undefined ? (
          <details className="group rounded-xl border border-line bg-surface-muted/30 px-3 py-2 text-xs [&::-webkit-details-marker]:hidden">
            <summary className="flex min-h-11 cursor-pointer list-none items-center font-medium text-slate-700">
              {t("assistant.approval.maskedFields", { count: card.masked_field_count ?? 0 })}
            </summary>
            <pre className="mt-2 max-h-64 overflow-auto whitespace-pre-wrap break-all font-mono text-[11px] text-slate-700">
              {formatValue(card.raw_arguments)}
            </pre>
          </details>
        ) : null}

        {allSecretFields.length > 0 && status === "pending" && !expired ? (
          <div>
            <div className="text-[11px] font-semibold uppercase tracking-wide text-slate-500">{t("assistant.approval.secretFields")}</div>
            <div className="mt-1 space-y-2">
              {allSecretFields.map((field) => {
                const required = requiredSet.has(field);
                return (
                  <label key={field} className="block text-xs">
                    <span className="mb-1 block font-medium text-slate-700">
                      {field}
                      {required ? <span className="ml-1 text-red-600">{t("assistant.approval.required")}</span> : null}
                    </span>
                    <input
                      type="password"
                      autoComplete="off"
                      value={secrets[field] ?? ""}
                      onChange={(event) => setSecrets((current) => ({ ...current, [field]: event.target.value }))}
                      placeholder={t("assistant.approval.secretPlaceholder")}
                      className="min-h-11 w-full rounded-lg border border-line bg-surface px-3 text-sm text-slate-900 shadow-sm outline-none focus-visible:border-blue-500 focus-visible:ring-2 focus-visible:ring-blue-500/20"
                    />
                  </label>
                );
              })}
            </div>
          </div>
        ) : null}

        {status === "pending" && !expired ? (
          <div className="flex items-center gap-1.5 text-xs text-slate-500">
            <ClockIcon className="h-3.5 w-3.5 shrink-0" />
            <span aria-live="off">{t("assistant.approval.expiresIn", { seconds: remaining })}</span>
          </div>
        ) : null}
        {expired ? (
          <p className="flex items-start gap-2 rounded-xl border border-amber-200 bg-amber-50 px-3 py-2 text-xs font-medium text-amber-800">
            <ClockIcon className="mt-0.5 h-3.5 w-3.5 shrink-0" />
            <span>{t("assistant.approval.expiredText", { seconds: timeoutSeconds })}</span>
          </p>
        ) : null}
        {status === "approved" && !isExecuted ? (
          <p className="flex items-center gap-1.5 text-xs font-medium text-emerald-700">
            <CheckIcon className="h-3.5 w-3.5 shrink-0" />
            <span>{t("assistant.approval.approvedWaiting")}</span>
          </p>
        ) : null}
        {status === "denied" ? (
          <div className="flex items-start gap-2 rounded-xl border border-red-200 bg-red-50 px-3 py-2 text-xs text-red-800">
            <XIcon className="mt-0.5 h-3.5 w-3.5 shrink-0" />
            <div className="min-w-0 font-medium">
              <p>{t("assistant.approval.deniedText")}</p>
              {isAutoReview ? (
                <p className="mt-1 font-normal text-amber-800">{t("assistant.approval.autoReviewRetryHint")}</p>
              ) : null}
              {reason ? (
                <p className="mt-1 break-all font-normal text-slate-600">
                  {t("assistant.approval.reasonLabel")}: {reason}
                </p>
              ) : null}
            </div>
          </div>
        ) : null}
        {isExecuted ? (
          <p className="flex items-start gap-2 rounded-xl border border-emerald-200 bg-emerald-50 px-3 py-2 text-xs font-medium text-emerald-800">
            <CheckIcon className="mt-0.5 h-3.5 w-3.5 shrink-0" />
            <span>
              {t("assistant.approval.executed")}
              {httpStatus ? ` (${t("assistant.approval.httpStatus")} ${httpStatus})` : ""}
            </span>
          </p>
        ) : null}
        {isFailed ? (
          <div className="flex items-start gap-2 rounded-xl border border-red-200 bg-red-50 px-3 py-2 text-xs font-medium text-red-800">
            <AlertIcon className="mt-0.5 h-3.5 w-3.5 shrink-0" />
            <div className="min-w-0">
              <p>
                {t("assistant.approval.executedFailed")}
                {httpStatus ? ` (${t("assistant.approval.httpStatus")} ${httpStatus})` : ""}
              </p>
              {reason ? <p className="mt-1 whitespace-pre-wrap break-all font-normal text-slate-600">{reason}</p> : null}
            </div>
          </div>
        ) : null}
        {["cancelled", "aborted"].includes(status) && reason ? (
          <p className="whitespace-pre-wrap break-all text-xs text-slate-600">{reason}</p>
        ) : null}

        {errorText ? (
          <p role="alert" className="text-xs font-medium text-red-600">
            {errorText}
          </p>
        ) : null}
      </div>

      {status === "pending" && !expired ? (
        <div className="mt-4 flex flex-wrap gap-2">
          <Button className="min-h-11 px-4" onClick={() => void submitDecision(true)} disabled={!canApprove}>
            {t("assistant.approval.approve")}
          </Button>
          <Button
            variant="secondary"
            className="min-h-11 px-4"
            onClick={() => setDenyOpen(true)}
            disabled={!canAct}
          >
            {t("assistant.approval.deny")}
          </Button>
        </div>
      ) : null}

      {denyOpen ? (
        <div className="fixed inset-0 z-50 flex items-center justify-center bg-scrim/35 p-4 backdrop-blur-[2px]">
          <div
            ref={denyRef}
            role="alertdialog"
            aria-modal="true"
            aria-label={t("assistant.approval.denyTitle")}
            tabIndex={-1}
            className="w-full max-w-sm rounded-2xl border border-line bg-surface p-6 shadow-pop outline-none"
          >
            <h2 className="text-base font-semibold text-slate-900">{t("assistant.approval.denyTitle")}</h2>
            <div className="mt-3 flex flex-wrap gap-2">
              {quickReasons.map((option) => (
                <button
                  key={option}
                  type="button"
                  aria-pressed={denyReason === option}
                  className={
                    "min-h-11 rounded-lg border px-3 text-xs font-medium transition-colors " +
                    (denyReason === option
                      ? "border-blue-500 bg-blue-50 text-blue-700"
                      : "border-line bg-surface text-slate-700 hover:bg-surface-hover")
                  }
                  onClick={() => setDenyReason(option)}
                >
                  {option}
                </button>
              ))}
            </div>
            <label className="mt-3 block text-xs">
              <span className="mb-1 block font-medium text-slate-700">
                {t("assistant.approval.denyReasonLabel")}
              </span>
              <textarea
                value={denyReason}
                onChange={(event) => setDenyReason(event.target.value)}
                rows={2}
                placeholder={t("assistant.approval.denyReasonPlaceholder")}
                className="min-h-11 w-full rounded-lg border border-line bg-surface px-3 py-2 text-sm text-slate-900 shadow-sm outline-none focus:border-blue-500 focus:ring-2 focus:ring-blue-500/20"
              />
            </label>
            <div className="mt-5 flex justify-end gap-2">
              <Button variant="secondary" className="min-h-11" onClick={() => setDenyOpen(false)} disabled={busy}>
                {t("assistant.approval.cancel")}
              </Button>
              <Button
                variant="danger"
                className="min-h-11"
                onClick={() => void submitDecision(false, denyReason)}
                disabled={busy}
              >
                {t("assistant.approval.denyConfirm")}
              </Button>
            </div>
          </div>
        </div>
      ) : null}
    </section>
  );
}
