import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useMemo, useState, type ReactNode } from "react";
import { Link, useParams, useSearchParams } from "react-router-dom";
import { Button, DatePicker, Table, type TableProps } from "tdesign-react";

import type {
  Credential,
  MCPConnectionTest,
  MCPErrorKindStat,
  MCPKeyAuthorization,
  MCPRecentFailure,
  MCPServer,
  MCPServerSummary,
  MCPTool,
  MCPToolCatalog,
  MCPToolCallStat,
} from "@/api/types";
import type { MessageKey } from "@/i18n/en";
import { Field } from "@/components/td/Field";
import { fromPickerValue, toPickerText } from "@/components/td/dateValue";
import { QueryError } from "@/components/ui/QueryError";
import { useToast } from "@/components/ui/Toast";
import { Badge, Card, PageHeader, Spinner } from "@/components/ui/primitives";
import { useApiMutation } from "@/hooks/useApiMutation";
import { useI18n } from "@/i18n";
import { api } from "@/lib/api";
import { ApiError } from "@/lib/errors";
import { formatDateTime, formatLatency, formatNumber, isValidDateLabel, todayISO } from "@/lib/format";

// 与列表页、服务端 catalogTTL 保持一致，避免反复触发上游 tools/list。
const TOOL_CATALOG_STALE_MS = 60_000;

type SummaryTab = "tool" | "error" | "failure";

const SUMMARY_TABS: readonly SummaryTab[] = ["tool", "error", "failure"];
const SUMMARY_TAB_KEYS: Record<SummaryTab, MessageKey> = {
  tool: "mcp.summary.tabTool",
  error: "mcp.summary.tabError",
  failure: "mcp.summary.tabFailure",
};

// 调用失败类型到文案的映射；空串单独表示上游工具返回错误。
const CALL_ERROR_KEYS: Record<string, MessageKey> = {
  upstream_timeout: "mcp.errorKind.upstream_timeout",
  upstream_unreachable: "mcp.errorKind.upstream_unreachable",
  upstream_error: "mcp.errorKind.upstream_error",
  invalid_arguments: "mcp.errorKind.invalid_arguments",
  tool_not_found: "mcp.errorKind.tool_not_found",
  forbidden: "mcp.errorKind.forbidden",
};

// 探测失败类型到文案的映射；与服务端健康缓存的关闭集合一致。
const PROBE_ERROR_KEYS: Record<string, MessageKey> = {
  timeout: "mcp.probeError.timeout",
  unauthorized: "mcp.probeError.unauthorized",
  unreachable: "mcp.probeError.unreachable",
  invalid_config: "mcp.probeError.invalid_config",
};

// 鉴权方式到文案的映射；与服务端允许的 auth_mode 取值一致。
const AUTH_MODE_KEYS: Record<string, MessageKey> = {
  none: "mcp.authNone",
  bearer: "mcp.authBearer",
  credential: "mcp.credential",
};

/** 失败率：没有调用时显示占位；否则保留一位小数并去掉尾随零。 */
function failureRateText(errorCalls: number, totalCalls: number): string {
  if (totalCalls <= 0) return "—";
  const percent = Math.round((errorCalls / totalCalls) * 1000) / 10;
  return (Number.isInteger(percent) ? percent.toFixed(0) : percent.toFixed(1)) + "%";
}

function InfoItem({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div className="min-w-0">
      <dt className="text-xs text-slate-500">{label}</dt>
      <dd className="mt-0.5 break-words text-sm text-slate-800">{children}</dd>
    </div>
  );
}

/** OwnerCell 展示密钥所有者；名称为空时回退 #id，项目账号追加项目标签。 */
function OwnerCell({ name, id, type, projectLabel }: { name: string; id: number; type: string; projectLabel: string }) {
  return (
    <span className="flex flex-wrap items-center gap-1.5">
      <span>{name || "#" + id}</span>
      {type === "project" ? <Badge>{projectLabel}</Badge> : null}
    </span>
  );
}

function SummaryNotFound({ title, hint, backLabel }: { title: string; hint: string; backLabel: string }) {
  return (
    <section className="space-y-4">
      <PageHeader title={title} />
      <p className="text-sm text-slate-600">{hint}</p>
      <Link className="text-sm font-medium text-blue-600 hover:underline dark:text-blue-300" to="/mcp">
        <span aria-hidden="true">← </span>
        {backLabel}
      </Link>
    </section>
  );
}

export function MCPSummaryPage(): JSX.Element {
  const { t } = useI18n();
  const toast = useToast();
  const queryClient = useQueryClient();
  const { serverId } = useParams<{ serverId: string }>();
  const [searchParams, setSearchParams] = useSearchParams();

  const parsedId = serverId && /^\d+$/.test(serverId) ? Number(serverId) : NaN;
  const id = Number.isSafeInteger(parsedId) && parsedId > 0 ? parsedId : null;

  const rawStart = searchParams.get("start") ?? "";
  const rawEnd = searchParams.get("end") ?? "";
  const hasRangeParams = rawStart !== "" || rawEnd !== "";
  const rangesValid = isValidDateLabel(rawStart) && isValidDateLabel(rawEnd) && rawStart <= rawEnd;
  const appliedStart = rangesValid ? rawStart : todayISO(-6);
  const appliedEnd = rangesValid ? rawEnd : todayISO();
  const [draftStart, setDraftStart] = useState(appliedStart);
  const [draftEnd, setDraftEnd] = useState(appliedEnd);
  const rawTab = searchParams.get("tab");
  const tab: SummaryTab = rawTab === "error" || rawTab === "failure" ? rawTab : "tool";

  useEffect(() => {
    setDraftStart(appliedStart);
    setDraftEnd(appliedEnd);
  }, [appliedStart, appliedEnd]);

  // 非法或倒置的 URL 区间回退默认区间，并从 URL 清理，避免刷新后再次触发。
  useEffect(() => {
    if (!hasRangeParams || rangesValid) return;
    setSearchParams(
      (previous) => {
        const next = new URLSearchParams(previous);
        next.delete("start");
        next.delete("end");
        return next;
      },
      { replace: true },
    );
  }, [hasRangeParams, rangesValid, setSearchParams]);

  const basePath = id === null ? "" : "/admin/mcp/servers/" + id;
  const detailQuery = useQuery({
    queryKey: ["mcp-server", id],
    queryFn: () => api<MCPServer>(basePath),
    enabled: id !== null,
  });
  // 凭据名独立查询；失败或找不到时由 fallback 显示 #credential_id，不阻断页面。
  const credentialsQuery = useQuery({
    queryKey: ["credentials"],
    queryFn: () => api<{ credentials: Credential[] }>("/admin/credentials"),
    enabled: id !== null,
  });

  const summaryParams = new URLSearchParams();
  summaryParams.set("start", appliedStart);
  summaryParams.set("end", appliedEnd);
  const summaryQuery = useQuery({
    queryKey: ["mcp-summary", id, appliedStart, appliedEnd],
    queryFn: () => api<MCPServerSummary>(basePath + "/summary?" + summaryParams.toString()),
    enabled: Boolean(detailQuery.data),
  });
  // 工具目录独立加载/报错/重试，与摘要和详情并行。
  const toolsQuery = useQuery({
    queryKey: ["mcp-tools", id],
    queryFn: () => api<MCPToolCatalog>(basePath + "/tools"),
    staleTime: TOOL_CATALOG_STALE_MS,
    retry: false,
    enabled: id !== null,
  });

  const probe = useApiMutation<MCPConnectionTest, number>(
    [],
    (serverID) => api<MCPConnectionTest>("/admin/mcp/servers/" + serverID + "/test", { method: "POST" }),
    {
      onSuccess: (res) => {
        toast(
          res.ok
            ? t("mcp.testOk", { ms: res.latency_ms, count: res.tool_count })
            : [t("mcp.testFailed"), res.message || res.error_kind].filter(Boolean).join(": "),
          res.ok ? "success" : "error",
        );
        // 成功与 200 ok=false 都要刷新摘要，让健康卡片反映最新缓存。
        void queryClient.invalidateQueries({ queryKey: ["mcp-summary", id] });
      },
      onError: () => {
        // 探测请求报错时同样刷新，服务端可能已写入失败探测结果。
        void queryClient.invalidateQueries({ queryKey: ["mcp-summary", id] });
      },
    },
  );

  const notFound = {
    title: t("mcp.summary.notFound"),
    hint: t("mcp.summary.notFoundHint"),
    backLabel: t("mcp.summary.back"),
  };

  const summary = summaryQuery.data;
  const byToolRows = useMemo(
    () => (summary?.calls.by_tool ?? []).map((row) => ({ ...row, __rowKey: row.tool_name || "(unknown)" })),
    [summary],
  );
  const byErrorKindRows = useMemo(
    () =>
      (summary?.calls.by_error_kind ?? []).map((row) => ({
        ...row,
        __rowKey: row.error_kind || "(empty)",
      })),
    [summary],
  );
  const failureRows = useMemo(
    () =>
      (summary?.calls.recent_failures ?? []).map((row) => ({
        ...row,
        __rowKey: `${row.created_at}-${row.request_id}-${row.tool_name}-${row.api_key_id}`,
      })),
    [summary],
  );

  if (id === null) {
    return <SummaryNotFound {...notFound} />;
  }
  if (detailQuery.isLoading) {
    return <Spinner label={t("common.loading")} />;
  }
  if (detailQuery.isError) {
    if (detailQuery.error instanceof ApiError && detailQuery.error.status === 404) {
      return <SummaryNotFound {...notFound} />;
    }
    return <QueryError error={detailQuery.error} onRetry={() => void detailQuery.refetch()} />;
  }
  const server = detailQuery.data;
  if (!server) {
    return <SummaryNotFound {...notFound} />;
  }

  function changeDate(nextStart: string, nextEnd: string) {
    setDraftStart(nextStart);
    setDraftEnd(nextEnd);
    if (isValidDateLabel(nextStart) && isValidDateLabel(nextEnd) && nextStart <= nextEnd) {
      setSearchParams(
        (previous) => {
          const next = new URLSearchParams(previous);
          next.set("start", nextStart);
          next.set("end", nextEnd);
          return next;
        },
        { replace: true },
      );
    }
  }

  function selectTab(nextTab: SummaryTab) {
    setSearchParams(
      (previous) => {
        const params = new URLSearchParams(previous);
        params.set("tab", nextTab);
        return params;
      },
      { replace: true },
    );
  }

  function callErrorLabel(kind: string): string {
    if (kind === "") return t("mcp.errorKind.toolReturnedError");
    const key = CALL_ERROR_KEYS[kind];
    return key ? t(key) : kind;
  }

  function probeErrorLabel(kind: string): string {
    if (kind === "") return "—";
    const key = PROBE_ERROR_KEYS[kind];
    return key ? t(key) : kind;
  }

  const credentialName = new Map<number, string>();
  (credentialsQuery.data?.credentials ?? []).forEach((credential) => credentialName.set(credential.id, credential.name));
  const credentialLabel =
    server.credential_id === 0 ? "—" : credentialName.get(server.credential_id) ?? "#" + server.credential_id;
  const authModeKey = AUTH_MODE_KEYS[server.auth_mode];
  const authModeLabel = authModeKey ? t(authModeKey) : server.auth_mode || "—";
  const rangeInvalid = !isValidDateLabel(draftStart) || !isValidDateLabel(draftEnd) || draftStart > draftEnd;

  const toolCallColumns: TableProps<MCPToolCallStat>["columns"] = [
    { colKey: "tool", title: t("mcp.summary.col.tool"), cell: ({ row }) => row.tool_name || "—" },
    { colKey: "calls", title: t("mcp.summary.col.calls"), cell: ({ row }) => formatNumber(row.calls) },
    { colKey: "errors", title: t("mcp.summary.col.errors"), cell: ({ row }) => formatNumber(row.errors) },
    {
      colKey: "avgLatency",
      title: t("mcp.summary.col.avgLatency"),
      cell: ({ row }) => formatLatency(row.avg_latency_ms),
    },
  ];
  const errorKindColumns: TableProps<MCPErrorKindStat>["columns"] = [
    {
      colKey: "errorType",
      title: t("mcp.summary.col.errorType"),
      cell: ({ row }) => callErrorLabel(row.error_kind),
    },
    { colKey: "calls", title: t("mcp.summary.col.count"), cell: ({ row }) => formatNumber(row.calls) },
  ];
  const failureColumns: TableProps<MCPRecentFailure>["columns"] = [
    { colKey: "time", title: t("mcp.summary.col.time"), cell: ({ row }) => formatDateTime(row.created_at) },
    {
      colKey: "tool",
      title: t("mcp.summary.col.tool"),
      cell: ({ row }) => row.namespaced_tool_name || row.tool_name || "—",
    },
    {
      colKey: "key",
      title: t("mcp.summary.col.key"),
      cell: ({ row }) => row.api_key_name || "#" + row.api_key_id,
    },
    {
      colKey: "owner",
      title: t("mcp.summary.col.owner"),
      cell: ({ row }) => (
        <OwnerCell name={row.user_name} id={row.user_id} type={row.user_type} projectLabel={t("project.tag")} />
      ),
    },
    {
      colKey: "errorType",
      title: t("mcp.summary.col.errorType"),
      cell: ({ row }) => callErrorLabel(row.error_kind),
    },
    {
      colKey: "latency",
      title: t("mcp.summary.col.latency"),
      cell: ({ row }) => formatLatency(row.latency_ms),
    },
  ];
  const authColumns: TableProps<MCPKeyAuthorization>["columns"] = [
    {
      colKey: "key",
      title: t("mcp.summary.col.key"),
      cell: ({ row }) => (
        <span className="flex flex-wrap items-center gap-1.5">
          <span className="font-medium">{row.api_key_name || "#" + row.api_key_id}</span>
          {row.api_key_prefix ? (
            <code className="rounded bg-surface-muted px-1 py-0.5 font-mono text-xs">{row.api_key_prefix}</code>
          ) : null}
        </span>
      ),
    },
    {
      colKey: "owner",
      title: t("mcp.summary.col.owner"),
      cell: ({ row }) => (
        <OwnerCell name={row.user_name} id={row.user_id} type={row.user_type} projectLabel={t("project.tag")} />
      ),
    },
    {
      colKey: "status",
      title: t("mcp.summary.col.keyStatus"),
      cell: ({ row }) =>
        row.api_key_enabled ? (
          <Badge tone="green">{t("common.enabled")}</Badge>
        ) : (
          <Badge>{t("common.disabled")}</Badge>
        ),
    },
    {
      colKey: "scope",
      title: t("mcp.summary.col.scope"),
      cell: ({ row }) => (row.allowed_tools.length === 0 ? t("mcp.summary.allTools") : row.allowed_tools.join(", ")),
    },
  ];

  const tools = toolsQuery.data?.tools ?? [];
  const skippedOperations = toolsQuery.data?.skipped_operations ?? 0;
  const isOpenAPI = server.transport === "openapi";
  const allowedToolCount = tools.filter((tool) => tool.allowed).length;
  const operationsColumn: NonNullable<TableProps<MCPTool>["columns"]>[number] = {
    colKey: "operations",
    title: t("mcp.groupOperations"),
    cell: ({ row }) => (
      <span className="flex flex-wrap gap-1">
        {(row.operations ?? []).map((op) => (
          <Badge key={op.name} tone={op.allowed ? "green" : undefined}>
            {op.name}
          </Badge>
        ))}
      </span>
    ),
  };
  const toolCatalogColumns: TableProps<MCPTool>["columns"] = [
    {
      colKey: "tool",
      title: t("mcp.summary.col.tool"),
      cell: ({ row }) => <span className="font-medium">{row.name}</span>,
    },
    {
      colKey: "description",
      title: t("mcp.summary.toolDescription"),
      cell: ({ row }) => row.description || "—",
    },
    {
      colKey: "status",
      title: t("mcp.summary.col.status"),
      cell: ({ row }) =>
        row.allowed ? (
          <Badge tone="green">{t("mcp.summary.toolAllowed")}</Badge>
        ) : (
          <Badge>{t("mcp.summary.toolBlocked")}</Badge>
        ),
    },
    // 只有 openapi 型有按组 operation 清单；普通 MCP 工具目录不显示这一列。
    ...(isOpenAPI ? [operationsColumn] : []),
  ];

  return (
    <section className="space-y-4">
      <PageHeader
        title={server.name}
        actions={
          <Link className="text-sm font-medium text-blue-600 hover:underline dark:text-blue-300" to="/mcp">
            <span aria-hidden="true">← </span>
            {t("mcp.summary.back")}
          </Link>
        }
      />

      <div data-testid="mcp-summary-basic" className="rounded-2xl border border-line bg-surface p-5 shadow-card">
        <Badge tone={server.enabled ? "green" : undefined}>
          {server.enabled ? t("common.enabled") : t("common.disabled")}
        </Badge>
        <dl className="mt-3 grid grid-cols-1 gap-x-6 gap-y-3 sm:grid-cols-2 lg:grid-cols-3">
          <InfoItem label={t("mcp.alias")}>{server.alias || "—"}</InfoItem>
          <InfoItem label={t("mcp.prefix")}>{server.prefix || "—"}</InfoItem>
          <InfoItem label={t("mcp.transport")}>
            <Badge>{server.transport || "—"}</Badge>
          </InfoItem>
          <InfoItem label={t("mcp.url")}>
            <span className="break-all font-mono text-xs">{server.url || "—"}</span>
          </InfoItem>
          <InfoItem label={t("mcp.specPath")}>
            <span className="break-all font-mono text-xs">{server.spec_path || "—"}</span>
          </InfoItem>
          <InfoItem label={t("mcp.baseUrl")}>
            <span className="break-all font-mono text-xs">{server.base_url || "—"}</span>
          </InfoItem>
          <InfoItem label={t("mcp.source")}>{server.source || "—"}</InfoItem>
          <InfoItem label={t("mcp.description")}>{server.description || "—"}</InfoItem>
          <InfoItem label={t("mcp.authMode")}>{authModeLabel}</InfoItem>
          <InfoItem label={t("mcp.credential")}>{credentialLabel}</InfoItem>
          <InfoItem label={t("mcp.summary.created")}>{formatDateTime(server.created_at)}</InfoItem>
          <InfoItem label={t("mcp.summary.updated")}>{formatDateTime(server.updated_at)}</InfoItem>
        </dl>
      </div>

      {summaryQuery.isLoading ? (
        <Spinner label={t("common.loading")} />
      ) : summaryQuery.isError ? (
        <QueryError error={summaryQuery.error} onRetry={() => void summaryQuery.refetch()} />
      ) : summary ? (
        <>
          <div data-testid="mcp-health-section" className="rounded-2xl border border-line bg-surface p-5 shadow-card">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <h2 className="text-sm font-medium text-slate-700">{t("mcp.summary.healthTitle")}</h2>
              <Button
                theme="default"
                variant="outline"
                onClick={() => probe.mutate(server.id)}
                disabled={probe.isPending}
                tag="button"
              >
                {t("mcp.summary.probeAgain")}
              </Button>
            </div>
            <div className="mt-3">
              {summary.health === null ? (
                <Badge>{t("mcp.summary.healthNever")}</Badge>
              ) : (
                <>
                  <Badge tone={summary.health.ok ? "green" : "red"}>
                    {t(summary.health.ok ? "mcp.summary.healthOk" : "mcp.summary.healthFail")}
                  </Badge>
                  <dl className="mt-3 grid grid-cols-1 gap-x-6 gap-y-3 sm:grid-cols-2 lg:grid-cols-3">
                    <InfoItem label={t("mcp.summary.probedAt")}>
                      {formatDateTime(summary.health.probed_at)}
                    </InfoItem>
                    {summary.health.ok ? (
                      <InfoItem label={t("mcp.summary.tools")}>
                        {formatNumber(summary.health.tool_count)}
                      </InfoItem>
                    ) : null}
                    {summary.health.latency_ms > 0 ? (
                      <InfoItem label={t("mcp.summary.latency")}>
                        {formatLatency(summary.health.latency_ms)}
                      </InfoItem>
                    ) : null}
                    {summary.health.ok ? null : (
                      <InfoItem label={t("mcp.summary.col.errorType")}>
                        {probeErrorLabel(summary.health.error_kind)}
                      </InfoItem>
                    )}
                  </dl>
                </>
              )}
            </div>
          </div>

          <div data-testid="mcp-calls-section" className="rounded-2xl border border-line bg-surface p-5 shadow-card">
            <div className="flex flex-wrap items-end justify-between gap-3">
              <h2 className="text-sm font-medium text-slate-700">{t("mcp.summary.callsTitle")}</h2>
              <div className="flex flex-wrap items-end gap-2">
                <Field label={t("usage.start")}>
                  <DatePicker
                    mode="date"
                    allowInput
                    needConfirm={false}
                    clearable
                    format="YYYY-MM-DD"
                    value={toPickerText("date", draftStart)}
                    onChange={(value) => changeDate(fromPickerValue("date", value), draftEnd)}
                  />
                </Field>
                <Field label={t("usage.end")}>
                  <DatePicker
                    mode="date"
                    allowInput
                    needConfirm={false}
                    clearable
                    format="YYYY-MM-DD"
                    value={toPickerText("date", draftEnd)}
                    onChange={(value) => changeDate(draftStart, fromPickerValue("date", value))}
                  />
                </Field>
              </div>
            </div>
            {rangeInvalid ? (
              <p role="alert" className="mt-2 text-sm text-red-600 dark:text-red-400">
                {t("user.summary.rangeInvalid")}
              </p>
            ) : null}
            <div className="mt-3 grid grid-cols-2 gap-3 md:grid-cols-4">
              <Card
                title={t("mcp.summary.totalCalls")}
                value={formatNumber(summary.calls.total_calls)}
                valueTestId="mcp-summary-total-calls"
              />
              <Card
                title={t("mcp.summary.errorCalls")}
                value={formatNumber(summary.calls.error_calls)}
                valueTestId="mcp-summary-error-calls"
              />
              <Card
                title={t("mcp.summary.failureRate")}
                value={failureRateText(summary.calls.error_calls, summary.calls.total_calls)}
                valueTestId="mcp-summary-failure-rate"
              />
              <Card
                title={t("mcp.summary.avgLatency")}
                value={formatLatency(summary.calls.avg_latency_ms)}
                valueTestId="mcp-summary-avg-latency"
              />
            </div>
            <div
              className="mb-3 mt-4 flex w-fit gap-1 rounded-xl border border-line bg-surface-muted/60 p-1"
              role="tablist"
            >
              {SUMMARY_TABS.map((key) => (
                <button
                  key={key}
                  type="button"
                  role="tab"
                  id={`mcp-summary-tab-${key}`}
                  aria-controls="mcp-summary-tabpanel"
                  aria-selected={tab === key}
                  className={
                    "whitespace-nowrap rounded-lg px-3 py-1.5 text-sm font-medium transition-colors " +
                    (tab === key
                      ? "bg-surface text-blue-700 shadow-sm dark:text-blue-300"
                      : "text-slate-500 hover:text-slate-900")
                  }
                  onClick={() => selectTab(key)}
                >
                  {t(SUMMARY_TAB_KEYS[key])}
                </button>
              ))}
            </div>
            <div role="tabpanel" id="mcp-summary-tabpanel" aria-labelledby={`mcp-summary-tab-${tab}`}>
              {tab === "tool" ? (
                byToolRows.length === 0 ? (
                  <p className="text-sm text-slate-500">{t("mcp.summary.emptyByTool")}</p>
                ) : (
                  <div className="aigate-table overflow-hidden rounded-2xl border border-line bg-surface shadow-card">
                    <Table columns={toolCallColumns} data={byToolRows} rowKey="__rowKey" />
                  </div>
                )
              ) : tab === "error" ? (
                byErrorKindRows.length === 0 ? (
                  <p className="text-sm text-slate-500">{t("mcp.summary.emptyByError")}</p>
                ) : (
                  <div className="aigate-table overflow-hidden rounded-2xl border border-line bg-surface shadow-card">
                    <Table columns={errorKindColumns} data={byErrorKindRows} rowKey="__rowKey" />
                  </div>
                )
              ) : failureRows.length === 0 ? (
                <p className="text-sm text-slate-500">{t("mcp.summary.emptyFailures")}</p>
              ) : (
                <div className="aigate-table overflow-hidden rounded-2xl border border-line bg-surface shadow-card">
                  <Table columns={failureColumns} data={failureRows} rowKey="__rowKey" />
                </div>
              )}
            </div>
          </div>

          <div data-testid="mcp-auth-section" className="rounded-2xl border border-line bg-surface p-5 shadow-card">
            <h2 className="text-sm font-medium text-slate-700">{t("mcp.summary.authTitle")}</h2>
            <p className="mt-1 text-xs text-slate-500">{t("mcp.summary.authHint")}</p>
            {summary.authorizations.length === 0 ? (
              <p className="mt-3 text-sm text-slate-500">{t("mcp.summary.authEmpty")}</p>
            ) : (
              <div className="mt-3">
                <div className="aigate-table rounded-2xl border border-line bg-surface shadow-card overflow-hidden">
                  <Table columns={authColumns} data={summary.authorizations} rowKey="api_key_id" />
                </div>
              </div>
            )}
          </div>
        </>
      ) : (
        <Spinner label={t("common.loading")} />
      )}

      <div data-testid="mcp-tools-section" className="rounded-2xl border border-line bg-surface p-5 shadow-card">
        <h2 className="text-sm font-medium text-slate-700">{t(isOpenAPI ? "mcp.groupToolsTitle" : "mcp.summary.toolsTitle")}</h2>
        {toolsQuery.isLoading ? (
          <Spinner label={t("common.loading")} />
        ) : toolsQuery.isError ? (
          <QueryError error={toolsQuery.error} onRetry={() => void toolsQuery.refetch()} />
        ) : (
          <>
            <p className="mt-1 text-sm text-slate-600">
              {t("mcp.summary.toolsCount", {
                total: formatNumber(tools.length),
                allowed: formatNumber(allowedToolCount),
              })}
            </p>
            {isOpenAPI && skippedOperations > 0 ? (
              <p className="mt-1 text-xs text-slate-600">{t("mcp.skippedOperations", { count: skippedOperations })}</p>
            ) : null}
            <div className="mt-3">
              {tools.length === 0 ? (
                <p className="text-sm text-slate-500">{t("mcp.noTools")}</p>
              ) : (
                <div className="aigate-table overflow-hidden rounded-2xl border border-line bg-surface shadow-card">
                  <Table columns={toolCatalogColumns} data={tools} rowKey="name" />
                </div>
              )}
            </div>
          </>
        )}
      </div>
    </section>
  );
}
