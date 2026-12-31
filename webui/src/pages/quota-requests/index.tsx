import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { Button, Table, Textarea, type TableProps } from "tdesign-react";

import type {
  AdminQuotaRequestListResponse,
  QuotaRequest,
  QuotaRequestStatus,
  QuotaUnit,
} from "@/api/types";
import { Drawer } from "@/components/td/Drawer";
import { Field } from "@/components/td/Field";
import { QueryError } from "@/components/ui/QueryError";
import { Badge, EmptyState, PageHeader, Spinner } from "@/components/ui/primitives";
import { useApiMutation } from "@/hooks/useApiMutation";
import { useI18n } from "@/i18n";
import type { MessageKey } from "@/i18n/en";
import { api } from "@/lib/api";
import { formatDateTime } from "@/lib/format";
import { formatQuotaAmount } from "@/lib/quotaRules";

const STATUS_KEYS: Record<QuotaRequestStatus, MessageKey> = {
  pending: "quotaRequest.statusPending",
  approved: "quotaRequest.statusApproved",
  rejected: "quotaRequest.statusRejected",
  withdrawn: "quotaRequest.statusWithdrawn",
  expired: "quotaRequest.statusExpired",
};

const STATUS_TONES: Record<QuotaRequestStatus, "amber" | "green" | "red" | "slate"> = {
  pending: "amber",
  approved: "green",
  rejected: "red",
  withdrawn: "slate",
  expired: "slate",
};

type Tab = "pending" | "processed";
type Decision = "approve" | "reject";

/** formatRequestAmount 把请求单的整数量额按单位格式化为展示文本（cost 先换算成纳元字符串）。 */
function formatRequestAmount(amount: number, unit: QuotaUnit, currency: string): string {
  return formatQuotaAmount(
    unit === "cost" ? (BigInt(amount) * 1_000_000_000n).toString() : String(amount),
    unit,
    currency,
  );
}

/** QuotaRequestsPage 是管理员的提额审批页：待审批单可批准/拒绝，已处理单只读展示处理结果。 */
export function QuotaRequestsPage() {
  const { t } = useI18n();
  const [tab, setTab] = useState<Tab>("pending");
  const [deciding, setDeciding] = useState<{ request: QuotaRequest; decision: Decision } | null>(
    null,
  );
  const list = useQuery({
    queryKey: ["quota-requests"],
    queryFn: () => api<AdminQuotaRequestListResponse>("/admin/quota-requests"),
  });
  const requests = list.data?.requests ?? [];
  const currency = list.data?.platform_currency ?? "";
  const pending = requests.filter((r) => r.status === "pending");
  const processed = requests.filter((r) => r.status !== "pending");

  const decide = useApiMutation<QuotaRequest, { request: QuotaRequest; decision: Decision; note: string }>(
    [["quota-requests"]],
    ({ request, decision, note }) =>
      api<QuotaRequest>("/admin/quota-requests/" + request.id + "/" + decision, {
        method: "POST",
        body: JSON.stringify(note === "" ? {} : { note }),
      }),
    { onSuccess: () => setDeciding(null) },
  );

  const baseColumns: TableProps<QuotaRequest>["columns"] = [
    {
      colKey: "month",
      title: t("quotaRequest.month"),
      cell: ({ row }) => <span className="tabular-nums">{row.month}</span>,
    },
    {
      colKey: "target",
      title: t("quotaRequest.target"),
      cell: ({ row }) => row.target_name || "—",
    },
    {
      colKey: "applicant",
      title: t("quotaRequest.applicant"),
      cell: ({ row }) => row.requester_name || "—",
    },
    {
      colKey: "amount",
      title: t("quotaRequest.addAmount"),
      cell: ({ row }) => (
        <span className="tabular-nums">{formatRequestAmount(row.amount, row.unit, currency)}</span>
      ),
    },
    {
      colKey: "reason",
      title: t("quotaRequest.reason"),
      cell: ({ row }) => <span className="text-slate-700">{row.reason}</span>,
    },
  ];

  const columns: TableProps<QuotaRequest>["columns"] =
    tab === "pending"
      ? [
          ...baseColumns,
          {
            colKey: "submittedAt",
            title: t("quotaRequest.submittedAt"),
            cell: ({ row }) => formatDateTime(row.created_at),
          },
          {
            colKey: "actions",
            title: t("common.actions"),
            cell: ({ row }) => (
              <div className="flex gap-1">
                <Button
                  theme="default"
                  variant="text"
                  size="small"
                  onClick={() => setDeciding({ request: row, decision: "approve" })}
                >
                  {t("quotaRequest.approve")}
                </Button>
                <Button
                  theme="danger"
                  variant="text"
                  size="small"
                  onClick={() => setDeciding({ request: row, decision: "reject" })}
                >
                  {t("quotaRequest.reject")}
                </Button>
              </div>
            ),
          },
        ]
      : [
          ...baseColumns,
          {
            colKey: "status",
            title: t("quotaRequest.status"),
            cell: ({ row }) => <Badge tone={STATUS_TONES[row.status]}>{t(STATUS_KEYS[row.status])}</Badge>,
          },
          {
            colKey: "approver",
            title: t("quotaRequest.approver"),
            cell: ({ row }) => row.approver_name || "—",
          },
          {
            colKey: "approverNote",
            title: t("quotaRequest.approverNote"),
            cell: ({ row }) => row.approver_note || "—",
          },
          {
            colKey: "decidedAt",
            title: t("quotaRequest.decidedAt"),
            cell: ({ row }) => formatDateTime(row.decided_at),
          },
        ];

  const empty =
    tab === "pending" ? (
      <EmptyState title={t("quotaRequest.emptyPending")} />
    ) : (
      <EmptyState title={t("quotaRequest.emptyProcessed")} />
    );
  const rows = tab === "pending" ? pending : processed;

  return (
    <section>
      <PageHeader title={t("nav.quotaRequests")} />
      <div
        role="tablist"
        aria-label={t("nav.quotaRequests")}
        className="mb-4 flex w-full gap-1 overflow-x-auto rounded-xl border border-line bg-surface p-1 shadow-sm sm:w-fit"
      >
        {(["pending", "processed"] as const).map((key) => (
          <button
            key={key}
            type="button"
            role="tab"
            id={"quota-requests-tab-" + key}
            aria-selected={tab === key}
            aria-controls={"quota-requests-panel-" + key}
            className={
              "whitespace-nowrap rounded-lg px-3 py-1.5 text-sm font-medium transition-colors " +
              (tab === key
                ? "bg-blue-600 text-[rgb(var(--c-on-accent))] shadow-sm"
                : "text-slate-600 hover:bg-surface-hover hover:text-slate-900")
            }
            onClick={() => setTab(key)}
          >
            {t(key === "pending" ? "quotaRequest.tabPending" : "quotaRequest.tabProcessed")}
          </button>
        ))}
      </div>

      <div
        role="tabpanel"
        id={"quota-requests-panel-" + tab}
        aria-labelledby={"quota-requests-tab-" + tab}
      >
        {list.isError ? (
          <QueryError error={list.error} onRetry={() => void list.refetch()} />
        ) : list.isLoading ? (
          <Spinner label={t("common.loading")} />
        ) : rows.length === 0 ? (
          empty
        ) : (
          <div className="aigate-table overflow-hidden rounded-2xl border border-line bg-surface shadow-card">
            <Table columns={columns} data={rows} rowKey="id" />
          </div>
        )}
      </div>

      {deciding ? (
        <DecisionDrawer
          key={deciding.request.id + ":" + deciding.decision}
          request={deciding.request}
          decision={deciding.decision}
          currency={currency}
          busy={decide.isPending}
          onCancel={() => setDeciding(null)}
          onConfirm={(note) => decide.mutate({ request: deciding.request, decision: deciding.decision, note })}
        />
      ) : null}
    </section>
  );
}

/** DecisionDrawer 收集审批备注并确认批准/拒绝；空备注提交时不带 note。 */
function DecisionDrawer({
  request,
  decision,
  currency,
  busy,
  onCancel,
  onConfirm,
}: {
  request: QuotaRequest;
  decision: Decision;
  currency: string;
  busy: boolean;
  onCancel: () => void;
  onConfirm: (note: string) => void;
}) {
  const { t } = useI18n();
  const [note, setNote] = useState("");
  const labelKey: MessageKey = decision === "approve" ? "quotaRequest.approve" : "quotaRequest.reject";

  return (
    <Drawer
      open
      title={t(labelKey)}
      onClose={onCancel}
      footer={
        <>
          <Button theme="default" variant="outline" onClick={onCancel}>
            {t("common.cancel")}
          </Button>
          <Button
            theme={decision === "reject" ? "danger" : "primary"}
            disabled={busy}
            tag="button"
            onClick={() => onConfirm(note.trim())}
          >
            {t(labelKey)}
          </Button>
        </>
      }
    >
      <div className="space-y-3">
        <p className="text-sm text-slate-600">
          {t("quotaRequest.target")}: {request.target_name || "—"}
          {" · "}
          {t("quotaRequest.applicant")}: {request.requester_name || "—"}
        </p>
        <p className="text-sm text-slate-600">
          {t("quotaRequest.month")}: {request.month}
          {" · "}
          {t("quotaRequest.addAmount")}: {formatRequestAmount(request.amount, request.unit, currency)}
        </p>
        <p className="text-sm text-slate-600">
          {t("quotaRequest.reason")}: {request.reason}
        </p>
        <Field label={t("quotaRequest.decisionNote")}>
          <Textarea value={note} onChange={(value) => setNote(String(value))} />
        </Field>
      </div>
    </Drawer>
  );
}
