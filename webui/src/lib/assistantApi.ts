import type { ApiKey } from "@/api/types";
import type { MessageKey } from "@/i18n/en";
import { ApiError, UnauthorizedError } from "./errors";
import { api } from "./api";

/** AssistantMode 是会话级审批模式（服务端快照到每次运行）。 */
export type AssistantMode = "manual" | "auto_review" | "full_auto";
export const ASSISTANT_MODES: AssistantMode[] = ["manual", "auto_review", "full_auto"];

/** AssistantInternalKey 是配置接口返回的专用密钥脱敏摘要（不含明文/哈希）。 */
export interface AssistantInternalKey {
  id: number;
  name: string;
  prefix: string;
  owner_id: number;
  owner_username?: string;
  owner_enabled: boolean;
  enabled: boolean;
  expires_at?: string;
  status: string;
  ready: boolean;
  ready_reason?: string;
}

/** AssistantConfig 对齐 GET/PUT /admin/assistant/config 的 DTO。 */
export interface AssistantConfig {
  enabled: boolean;
  ready: boolean;
  ready_reason?: string;
  service_model_id: number;
  service_model_name?: string;
  service_model_valid: boolean;
  service_model_problem?: string;
  reviewer_service_model_id: number;
  reviewer_service_model_name?: string;
  reviewer_service_model_valid: boolean;
  reviewer_service_model_problem?: string;
  risk_threshold: number;
  approval_timeout_seconds: number;
  internal_key: AssistantInternalKey;
  updated_by: number;
  updated_by_username?: string;
  updated_at: string;
  version: number;
}

/** AssistantConfigInput 对齐 PUT /admin/assistant/config 请求体。 */
export interface AssistantConfigInput {
  enabled: boolean;
  service_model_id: number;
  reviewer_service_model_id: number;
  risk_threshold: number;
  approval_timeout_seconds: number;
  rebuild_internal_key: boolean;
}

/** AssistantSession 对齐会话 DTO；active_run_id 仅在存在活跃运行时出现。 */
export interface AssistantSession {
  id: string;
  title: string;
  mode: AssistantMode;
  active_run_id?: string;
  last_message_preview?: string;
  pending_approval_count?: number;
  created_at: string;
  updated_at: string;
}

/** AssistantSessionList 对齐分页会话列表响应。 */
export interface AssistantSessionList {
  sessions: AssistantSession[];
  total: number;
  page: number;
  page_size: number;
}

/** AssistantRun 是会话详情内嵌的活跃运行视图；last_event_seq 为活动 run 已持久化事件的最大序号。 */
export interface AssistantRun {
  id: string;
  session_id: string;
  mode_snapshot: AssistantMode;
  status: string;
  cancel_requested: boolean;
  error_code?: string;
  error_message?: string;
  started_at: string;
  ended_at?: string;
  last_event_seq?: number;
}

/** HistoryToolCall 是历史投影中的一次工具调用。 */
export interface HistoryToolCall {
  tool_call_id: string;
  tool_name?: string;
  operation?: string;
  arguments?: unknown;
  result?: unknown;
  status: string;
}

/** HistoryMessage 是会话历史投影的一条消息。 */
export interface HistoryMessage {
  role: string;
  content?: string;
  tool_calls?: HistoryToolCall[];
}

/** ApprovalView 是审批列表项（已脱敏，不含参数密文）。 */
export interface ApprovalView {
  id: string;
  session_id: string;
  run_id: string;
  tool_call_id: string;
  tool_name: string;
  operation: string;
  status: string;
  mode_snapshot: AssistantMode;
  risk_score: number;
  risk_level: string;
  reason: string;
  decided_by: string;
  http_status: number;
  created_at: string;
  decided_at?: string;
  executed_at?: string;
  expires_at: string;
}

/** ApprovalCardOperation 是审批卡接口信息（服务端生成）。 */
export interface ApprovalCardOperation {
  id: string;
  method: string;
  path: string;
  label: string;
}

/** ApprovalCardTarget 是路径资源 ID 与白名单 query 目标 ID。 */
export interface ApprovalCardTarget {
  resource_ids?: Record<string, string>;
  query_target_ids?: Record<string, string>;
}

/** ApprovalChange 是一项改动；敏感字段只显示掩码标记。 */
export interface ApprovalChange {
  field: string;
  from?: string;
  to?: string;
  sensitive?: boolean;
}

/** ApprovalCardData 对齐 approval_required 载荷与详情 cards 项。 */
export interface ApprovalCardData {
  approval_id: string;
  session_id?: string;
  run_id?: string;
  tool_call_id?: string;
  tool_name?: string;
  mode: AssistantMode;
  source?: string;
  operation: ApprovalCardOperation;
  target: ApprovalCardTarget;
  changes: ApprovalChange[];
  impact_label?: string;
  destructive: boolean;
  reason?: string;
  raw_arguments?: unknown;
  masked_field_count?: number;
  secret_fields?: string[];
  required_secret_fields?: string[];
  status?: string;
  decided_by?: string;
  risk_score: number;
  risk_level?: string;
  risk_threshold?: number;
  decided_at?: string;
  executed_at?: string;
  executed?: boolean;
  http_status?: number;
  expires_at: string;
  timeout_seconds: number;
}

/** ApprovalResolvedEvent 对齐 approval_resolved 载荷。 */
export interface ApprovalResolvedEvent {
  approval_id: string;
  status: string;
  outcome?: string;
  decided_by?: string;
  risk_score: number;
  risk_level?: string;
  risk_threshold?: number;
  reason?: string;
  expires_at: string;
  decided_at?: string;
  executed_at?: string;
  executed?: boolean;
  http_status?: number;
  card?: ApprovalCardData;
}

/** TimelineItemKind 是时间线条目种类（与后端 TimelineItem.Kind 对齐）。 */
export type TimelineItemKind =
  | "user_message"
  | "assistant_text"
  | "tool_call"
  | "tool_result"
  | "approval"
  | "file"
  | "error"
  | "stopped";

/** TimelineApproval 是工具调用内嵌的审批卡与审批视图。 */
export interface TimelineApproval {
  card: ApprovalCardData;
  approval?: ApprovalView;
}

/** TimelineItem 对齐会话详情 timeline 条目与前端增量 reducer 的稳定 ID 条目。 */
export interface TimelineItem {
  id: string;
  kind: TimelineItemKind;
  run_id?: string;
  content?: string;
  tool_call_id?: string;
  tool_name?: string;
  operation?: string;
  arguments?: unknown;
  status?: string;
  result?: unknown;
  error?: string;
  approval?: TimelineApproval;
  files?: FileReadyPayload[];
  approval_id?: string;
  file?: FileReadyPayload;
  code?: string;
  message?: string;
}

/** AssistantSessionDetail 对齐会话详情响应。 */
export interface AssistantSessionDetail {
  session: AssistantSession;
  messages: HistoryMessage[];
  approvals: ApprovalView[];
  cards: ApprovalCardData[];
  timeline: TimelineItem[];
  active_run?: AssistantRun;
}

/** StartRun 对齐 POST messages 的 202 响应。 */
export interface StartRun {
  run_id: string;
  mode: AssistantMode;
}

/** ApprovalDecisionInput 对齐审批决策请求体。 */
export interface ApprovalDecisionInput {
  approve: boolean;
  reason?: string;
  secrets?: Record<string, string>;
}

/** ApprovalDTO 对齐审批决策响应（不回显 secrets）。 */
export interface ApprovalDTO {
  id: string;
  session_id: string;
  run_id: string;
  tool_call_id: string;
  tool_name: string;
  operation: string;
  mode_snapshot: AssistantMode;
  status: string;
  risk_score: number;
  risk_level: string;
  reason: string;
  decided_by: string;
  http_status: number;
  created_at: string;
  decided_at?: string;
  executed_at?: string;
  expires_at: string;
}

/** FileReadyPayload 对齐 file_ready 事件载荷。 */
export interface FileReadyPayload {
  operation: string;
  method: string;
  path: string;
  query?: string;
  tool_call_id?: string;
  filename_hint?: string;
}

/** SecretOncePayload 对齐 secret_once 事件载荷。 */
export interface SecretOncePayload {
  values: Record<string, string>;
  tool_call_id?: string;
}

/** ToolCallPayload 对齐 tool_call 事件载荷。 */
export interface ToolCallPayload {
  tool_call_id: string;
  tool_name?: string;
  operation?: string;
  arguments?: unknown;
}

/** ToolResultPayload 对齐 tool_result 事件载荷。 */
export interface ToolResultPayload {
  tool_call_id: string;
  tool_name?: string;
  result?: unknown;
  status: string;
  error?: string;
}

/** RunErrorPayload 对齐 error 事件载荷。 */
export interface RunErrorPayload {
  code: string;
  message: string;
}

/** DonePayload 对齐 done 事件载荷。 */
export interface DonePayload {
  status: string;
}

/** AssistantEvent 是 SSE data 段解析出的事件包装。 */
export interface AssistantEvent {
  id?: number;
  run_id?: string;
  type: string;
  payload: Record<string, unknown>;
}

/** AssistantKeyUpdateInput 是助手页编辑专用密钥时提交的字段子集。 */
export interface AssistantKeyUpdateInput {
  name: string;
  enabled: boolean;
  expires_at: string | null;
  rpm_limit: number;
  tpm_limit: number;
  max_parallel_requests: number;
  max_tokens: number;
  token_quota_rules: string;
  bindings: { service_model_id: number }[];
  model_rpm_limit: Record<string, number>;
  model_tpm_limit: Record<string, number>;
}

/** AssistantKeyUpdatePayload 是给 PUT /admin/keys/{id} 的序列化形态。 */
function keyUpdateBody(input: AssistantKeyUpdateInput) {
  return {
    name: input.name,
    enabled: input.enabled,
    expires_at: input.expires_at,
    rpm_limit: input.rpm_limit,
    tpm_limit: input.tpm_limit,
    max_parallel_requests: input.max_parallel_requests,
    max_tokens: input.max_tokens,
    token_quota_rules: input.token_quota_rules,
    bindings: input.bindings,
    model_rpm_limit: input.model_rpm_limit,
    model_tpm_limit: input.model_tpm_limit,
  };
}

export function getAssistantConfig(): Promise<AssistantConfig> {
  return api<AssistantConfig>("/admin/assistant/config");
}

export function saveAssistantConfig(input: AssistantConfigInput): Promise<AssistantConfig> {
  return api<AssistantConfig>("/admin/assistant/config", {
    method: "PUT",
    body: JSON.stringify(input),
  });
}

export function listAssistantSessions(page = 1, pageSize = 50): Promise<AssistantSessionList> {
  return api<AssistantSessionList>(`/admin/assistant/sessions?page=${page}&page_size=${pageSize}`);
}

export function createAssistantSession(input: { title?: string; mode?: AssistantMode }): Promise<AssistantSession> {
  return api<AssistantSession>("/admin/assistant/sessions", {
    method: "POST",
    body: JSON.stringify(input),
  });
}

export function getAssistantSession(id: string): Promise<AssistantSessionDetail> {
  return api<AssistantSessionDetail>("/admin/assistant/sessions/" + encodeURIComponent(id));
}

export function updateAssistantSession(
  id: string,
  input: { title?: string; mode?: AssistantMode },
): Promise<AssistantSession> {
  return api<AssistantSession>("/admin/assistant/sessions/" + encodeURIComponent(id), {
    method: "PUT",
    body: JSON.stringify(input),
  });
}

export function deleteAssistantSession(id: string): Promise<{ ok: boolean }> {
  return api<{ ok: boolean }>("/admin/assistant/sessions/" + encodeURIComponent(id), {
    method: "DELETE",
  });
}

export function startAssistantMessage(id: string, content: string): Promise<StartRun> {
  return api<StartRun>("/admin/assistant/sessions/" + encodeURIComponent(id) + "/messages", {
    method: "POST",
    body: JSON.stringify({ content }),
  });
}

export function cancelAssistantRun(id: string): Promise<{ ok: boolean }> {
  return api<{ ok: boolean }>("/admin/assistant/sessions/" + encodeURIComponent(id) + "/cancel", {
    method: "POST",
  });
}

export function decideAssistantApproval(id: string, input: ApprovalDecisionInput): Promise<ApprovalDTO> {
  return api<ApprovalDTO>("/admin/assistant/approvals/" + encodeURIComponent(id) + "/decision", {
    method: "POST",
    body: JSON.stringify(input),
  });
}

export function getAssistantKey(id: number): Promise<ApiKey> {
  return api<ApiKey>("/admin/keys/" + id);
}

export function updateAssistantKey(id: number, input: AssistantKeyUpdateInput): Promise<ApiKey> {
  return api<ApiKey>("/admin/keys/" + id, {
    method: "PUT",
    body: JSON.stringify(keyUpdateBody(input)),
  });
}

/** AssistantErrorInfo 是前端对后端稳定错误的统一映射结果。 */
export interface AssistantErrorInfo {
  key: MessageKey;
  detail?: string;
  retryable: boolean;
  status: number;
}

function apiStatus(err: unknown): number {
  if (err instanceof UnauthorizedError) return 401;
  if (err instanceof ApiError) return err.status;
  if (typeof err === "object" && err !== null && typeof (err as { status?: unknown }).status === "number") {
    return (err as { status: number }).status;
  }
  return 0;
}

function rawMessage(err: unknown): string {
  if (err instanceof Error) return err.message;
  if (typeof err === "string") return err;
  return "";
}

/** classifyAssistantError 把 api()/助手接口错误映射为稳定文案键（不复用英文原文当界面文案）。 */
export function classifyAssistantError(err: unknown, options?: { approval?: boolean }): AssistantErrorInfo {
  const status = apiStatus(err);
  const raw = rawMessage(err);
  const lower = raw.toLowerCase();
  if (status === 401) return { key: "assistant.err.unauthorized", retryable: false, status };
  if (status === 404) return { key: "assistant.err.notFound", retryable: false, status };
  if (status === 0) return { key: "assistant.err.network", retryable: true, status };
  if (status === 400) {
    if (lower.includes("secret")) return { key: "assistant.err.secrets", retryable: false, status };
    if (lower.includes("reviewer") || lower.includes("protocol") || lower.includes("chat completions")) {
      return { key: "assistant.err.reviewerProtocol", retryable: false, status };
    }
    if (lower.includes("assistant is disabled")) return { key: "assistant.err.disabled", retryable: false, status };
    if (lower.includes("assistant is not ready")) return { key: "assistant.err.notReady", retryable: false, status };
    return { key: "assistant.err.validation", detail: raw || status.toString(), retryable: false, status };
  }
  if (status === 409) {
    if (options?.approval) return { key: "assistant.err.approvalConflict", retryable: false, status };
    if (lower.includes("already active")) return { key: "assistant.err.runActive", retryable: false, status };
    if (lower.includes("assistant is disabled")) return { key: "assistant.err.disabled", retryable: false, status };
    if (lower.includes("assistant is not ready")) return { key: "assistant.err.notReady", retryable: false, status };
    if (lower.includes("has no active run")) return { key: "assistant.err.noActiveRun", retryable: false, status };
    if (lower.includes("configuration was modified") || lower.includes("version conflict")) {
      return { key: "assistant.err.configConflict", retryable: false, status };
    }
    return { key: "assistant.err.stateConflict", retryable: false, status };
  }
  if (status === 429) {
    if (lower.includes("stream")) return { key: "assistant.err.tooManyStreams", retryable: false, status };
    if (lower.includes("session limit")) return { key: "assistant.err.sessionLimit", retryable: false, status };
    return { key: "assistant.err.runLimit", retryable: false, status };
  }
  if (status === 503) return { key: "assistant.err.shuttingDown", retryable: false, status };
  if (status === 500) {
    if (lower.includes("authentication") || lower.includes("auth")) {
      return { key: "assistant.err.modelAuth", retryable: false, status };
    }
    return { key: "assistant.err.internal", retryable: false, status };
  }
  return { key: "assistant.err.generic", detail: raw || ("HTTP " + status), retryable: false, status };
}

/** classifyRunError 把运行期 error 事件的稳定 code 映射为文案与是否可重试。 */
export function classifyRunError(code: string): { key: MessageKey; retryable: boolean } {
  switch (code) {
    case "quota_exceeded":
      return { key: "assistant.error.code.quota", retryable: false };
    case "rate_limited":
      return { key: "assistant.error.code.rateLimited", retryable: true };
    case "model_auth_error":
      return { key: "assistant.error.code.modelAuth", retryable: false };
    case "model_error":
      return { key: "assistant.error.code.modelError", retryable: true };
    case "runner_error":
      return { key: "assistant.error.code.runner", retryable: false };
    case "start_failed":
      return { key: "assistant.error.code.startFailed", retryable: false };
    case "not_ready":
      return { key: "assistant.error.code.notReady", retryable: false };
    default:
      return { key: "assistant.error.code.generic", retryable: false };
  }
}
