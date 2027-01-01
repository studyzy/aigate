import { useQuery } from "@tanstack/react-query";
import { useEffect, useRef, useState } from "react";
import { Button, Checkbox, Input, Select } from "tdesign-react";

import type { Credential, MCPConnectionTest, MCPServer, MCPServerInput, MCPTool } from "@/api/types";
import { Drawer } from "@/components/td/Drawer";
import { Field } from "@/components/td/Field";
import { Badge, ErrorText } from "@/components/ui/primitives";
import { useApiMutation } from "@/hooks/useApiMutation";
import { useI18n } from "@/i18n";
import { api } from "@/lib/api";

interface HeaderRow {
  key: string;
  value: string;
}

interface Form {
  name: string;
  alias: string;
  description: string;
  transport: string;
  url: string;
  auth_mode: string;
  credential_id: number;
  headers: HeaderRow[];
  timeout_seconds: number;
}

/** 两个工具名单的原始文本草稿；逐字键入时不做归一化，避免吃掉逗号与尾随空格。 */
interface ToolDrafts {
  tool_allowlist: string;
  tool_denylist: string;
}

function initialForm(server: MCPServer | null): Form {
  return {
    name: server?.name ?? "",
    alias: server?.alias ?? "",
    description: server?.description ?? "",
    transport: server?.transport ?? "http",
    url: server?.url ?? "",
    auth_mode: server?.auth_mode ?? "none",
    credential_id: server?.credential_id ?? 0,
    headers: Object.entries(server?.custom_headers ?? {}).map(([key, value]) => ({ key, value })),
    timeout_seconds: server?.timeout_seconds ?? 60,
  };
}

function initialDrafts(server: MCPServer | null): ToolDrafts {
  return {
    tool_allowlist: (server?.tool_allowlist ?? []).join(", "),
    tool_denylist: (server?.tool_denylist ?? []).join(", "),
  };
}

/** 逗号分隔的工具名文本转数组；空串 = 不启用该名单。 */
function parseToolList(raw: string): string[] {
  return raw.split(/[,\n]/).map((v) => v.trim()).filter(Boolean);
}

/** 内置服务器全不启用时的白名单哨兵。 */
export const BUILTIN_DISABLED_ENTRY = ":disabled";

interface BuiltinOperation {
  key: string;
  allowed: boolean;
}

/** 内置（openapi 型）服务器的操作清单：按组展开成 `${tool.name}:${op.name}`。 */
function flattenBuiltinOperations(catalog: MCPTool[]): BuiltinOperation[] {
  return catalog.flatMap((tool) =>
    (tool.operations ?? []).map((op) => ({ key: tool.name + ":" + op.name, allowed: op.allowed })),
  );
}

/** 内置服务器只提交方法白名单：全开为空名单、全关或空目录为 `:disabled` 哨兵、部分为选中项升序。 */
function builtinInput(operations: BuiltinOperation[], enabled: Set<string>): MCPServerInput {
  const selected = operations.filter((op) => enabled.has(op.key)).map((op) => op.key);
  // 空目录时 0 既等于全选也等于全不选：按 fail-closed 处理，避免把限制名单悄悄放大成全开。
  if (selected.length === 0) return { tool_allowlist: [BUILTIN_DISABLED_ENTRY], tool_denylist: [] };
  if (selected.length === operations.length) return { tool_allowlist: [], tool_denylist: [] };
  return { tool_allowlist: selected.sort(), tool_denylist: [] };
}

/** 表单转管理面入参：凭据只在需要鉴权的模式下提交，避免服务端拒绝残留的 credential_id。 */
function toInput(form: Form, drafts: ToolDrafts): MCPServerInput {
  const custom_headers: Record<string, string> = {};
  form.headers.forEach((row) => {
    const key = row.key.trim();
    if (key) custom_headers[key] = row.value;
  });
  return {
    name: form.name.trim(),
    alias: form.alias.trim(),
    description: form.description,
    transport: form.transport,
    url: form.url.trim(),
    auth_mode: form.auth_mode,
    credential_id: form.auth_mode === "none" ? 0 : form.credential_id,
    custom_headers,
    tool_allowlist: parseToolList(drafts.tool_allowlist),
    tool_denylist: parseToolList(drafts.tool_denylist),
    timeout_seconds: form.timeout_seconds,
  };
}

export function MCPServerDrawer({ server, onClose }: { server: MCPServer | null; onClose: () => void }) {
  const { t } = useI18n();
  const [form, setForm] = useState<Form>(() => initialForm(server));
  const [drafts, setDrafts] = useState<ToolDrafts>(() => initialDrafts(server));
  const [error, setError] = useState("");
  const [catalog, setCatalog] = useState<MCPTool[] | null>(null);
  // 内置服务器的方法启用集合；初始值来自 catalog 的 operations[].allowed。
  const [builtinEnabled, setBuiltinEnabled] = useState<Set<string>>(() => new Set());
  const [loadingCatalog, setLoadingCatalog] = useState(false);
  const [testResult, setTestResult] = useState<MCPConnectionTest | null>(null);
  const [testing, setTesting] = useState(false);
  // 每次复用抽屉（server 变化）递增代号：在途目录/测试响应属于旧表单，不得写回新表单。
  const generation = useRef(0);
  const builtin = server?.source === "builtin";
  const builtinOps = builtin ? flattenBuiltinOperations(catalog ?? []) : [];

  // 抽屉被复用于另一台服务器（或编辑 → 新建）时重置表单与草稿，避免把旧值提交到新服务器。
  useEffect(() => {
    generation.current += 1;
    setForm(initialForm(server));
    setDrafts(initialDrafts(server));
    setError("");
    setCatalog(null);
    setBuiltinEnabled(new Set());
    setTestResult(null);
    setLoadingCatalog(false);
    setTesting(false);
  }, [server]);

  // 内置服务器的配置只读，唯一可交互的是方法白名单：打开抽屉即自动拉取方法清单。
  useEffect(() => {
    if (server?.source !== "builtin") return;
    void loadCatalog();
  }, [server]);

  // 复用现有凭据下拉；响应里只有凭据名与 id，没有明文 token。
  const credentials = useQuery({
    queryKey: ["credentials"],
    queryFn: () => api<{ credentials: Credential[] }>("/admin/credentials"),
  });

  const save = useApiMutation([["mcp-servers"], ["mcp-tools"]], () =>
    api<MCPServer>(server ? "/admin/mcp/servers/" + server.id : "/admin/mcp/servers", {
      method: server ? "PUT" : "POST",
      body: JSON.stringify(builtin ? builtinInput(builtinOps, builtinEnabled) : toInput(form, drafts)),
    }), { onSuccess: onClose });

  const set = <K extends keyof Form>(key: K, value: Form[K]) => setForm((f) => ({ ...f, [key]: value }));
  const setDraft = (key: keyof ToolDrafts, value: string) => setDrafts((d) => ({ ...d, [key]: value }));
  // 只在离开输入框时把草稿归一化成规范文本；提交点 toInput 会再解析一次。
  const commitDraft = (key: keyof ToolDrafts) =>
    setDrafts((d) => ({ ...d, [key]: parseToolList(d[key]).join(", ") }));
  // 目录勾选同步草稿：以解析后的名单为基准增删，再写回可编辑文本。
  const toggleTool = (list: keyof ToolDrafts, name: string) =>
    setDrafts((d) => {
      const current = parseToolList(d[list]);
      const next = current.includes(name) ? current.filter((v) => v !== name) : [...current, name];
      return { ...d, [list]: next.join(", ") };
    });
  const toggleBuiltinOperation = (key: string) =>
    setBuiltinEnabled((current) => {
      const next = new Set(current);
      if (next.has(key)) next.delete(key);
      else next.add(key);
      return next;
    });
  // 快捷按钮把已拉取目录中的全部工具写入一侧名单，并清空另一侧以保证结果明确。
  const setAllTools = (list: keyof ToolDrafts) =>
    setDrafts(() => {
      const names = (catalog ?? []).map((tool) => tool.name).join(", ");
      return list === "tool_allowlist"
        ? { tool_allowlist: names, tool_denylist: "" }
        : { tool_allowlist: "", tool_denylist: names };
    });

  // 只有已保存的服务器能拉目录；未保存表单的目录要靠「测试连接」的预览。
  async function loadCatalog() {
    if (!server) return;
    const requestedGeneration = generation.current;
    setLoadingCatalog(true);
    setError("");
    try {
      const res = await api<{ tools: MCPTool[] }>("/admin/mcp/servers/" + server.id + "/tools");
      if (requestedGeneration !== generation.current) return;
      setCatalog(res.tools);
      if (server.source === "builtin") {
        const ops = flattenBuiltinOperations(res.tools);
        setBuiltinEnabled(new Set(ops.filter((op) => op.allowed).map((op) => op.key)));
      }
    } catch (err) {
      if (requestedGeneration !== generation.current) return;
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      if (requestedGeneration === generation.current) setLoadingCatalog(false);
    }
  }

  // 新建走未保存表单探测，编辑走已保存配置的探测端点。
  async function runTest() {
    const requestedGeneration = generation.current;
    setTesting(true);
    setError("");
    setTestResult(null);
    try {
      const path = server ? "/admin/mcp/servers/" + server.id + "/test" : "/admin/mcp/servers/test";
      const init: RequestInit = server
        ? { method: "POST" }
        : { method: "POST", body: JSON.stringify(toInput(form, drafts)) };
      const res = await api<MCPConnectionTest>(path, init);
      if (requestedGeneration !== generation.current) return;
      setTestResult(res);
    } catch (err) {
      if (requestedGeneration !== generation.current) return;
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      if (requestedGeneration === generation.current) setTesting(false);
    }
  }

  const builtinGroups = builtin
    ? (catalog ?? [])
        .map((tool) => ({ name: tool.name, operations: tool.operations ?? [] }))
        .filter((group) => group.operations.length > 0)
    : [];
  const builtinEnabledCount = builtinOps.filter((op) => builtinEnabled.has(op.key)).length;

  return (
    <Drawer
      open
      title={server ? t("mcp.edit") : t("mcp.new")}
      onClose={onClose}
      footer={
        <>
          <Button theme="default" variant="outline" onClick={onClose}>
            {t("common.cancel")}
          </Button>
          <Button
            theme="primary"
            disabled={save.isPending || (builtin && (loadingCatalog || catalog === null || builtinOps.length === 0))}
            tag="button"
            onClick={() => {
              if (builtin) {
                // 方法清单未就绪或为空目录时不提交，避免把服务器误置为全禁用或全启用。
                if (loadingCatalog || catalog === null || builtinOps.length === 0) return;
                save.mutate();
                return;
              }
              if (form.name.trim() === "") {
                setError(t("mcp.nameRequired"));
                return;
              }
              save.mutate();
            }}
          >
            {t("common.save")}
          </Button>
        </>
      }
    >
      <div className="space-y-3">
        {builtin && server ? (
          <>
            <div className="space-y-3">
              <div className="text-sm font-medium text-slate-700">{t("mcp.builtinConfigReadonly")}</div>
              <Field label={t("mcp.name")}>
                <Input value={server.name} disabled readonly />
              </Field>
              <Field label={t("mcp.alias")} hint={t("mcp.prefix") + ": " + server.prefix}>
                <Input value={server.alias} disabled readonly />
              </Field>
              <Field label={t("mcp.description")}>
                <Input value={server.description} disabled readonly />
              </Field>
              <Field label={t("mcp.transport")}>
                <Input value={server.transport} disabled readonly />
              </Field>
              <Field label={t("mcp.url")}>
                <Input value={server.url} disabled readonly />
              </Field>
              <Field label={t("mcp.authMode")}>
                <Input value={server.auth_mode} disabled readonly />
              </Field>
              <Field label={t("mcp.timeout")}>
                <Input type="number" value={String(server.timeout_seconds)} disabled readonly />
              </Field>
            </div>
            <div className="space-y-2">
              <div className="text-sm font-medium text-slate-700">{t("mcp.builtinWhitelistTitle")}</div>
              <p className="text-xs text-slate-500">{t("mcp.builtinWhitelistHint")}</p>
              {loadingCatalog ? <p className="text-xs text-slate-500">{t("mcp.builtinLoadingMethods")}</p> : null}
              {!loadingCatalog && catalog === null && error ? (
                <Button theme="default" variant="outline" onClick={() => void loadCatalog()}>
                  {t("common.retry")}
                </Button>
              ) : null}
              {catalog && builtinGroups.length > 0 ? (
                <div className="rounded-md border border-line p-2">
                  <div className="mb-1 text-xs text-slate-500">
                    {t("mcp.builtinEnabledCount", { enabled: builtinEnabledCount, total: builtinOps.length })}
                  </div>
                  {builtinGroups.map((group) => (
                    <div key={group.name} className="py-1">
                      <div className="text-xs font-medium text-slate-700">{group.name}</div>
                      {group.operations.map((op) => {
                        const key = group.name + ":" + op.name;
                        return (
                          <div key={key} className="flex items-center gap-2 py-0.5 text-sm">
                            <Checkbox
                              checked={builtinEnabled.has(key)}
                              onChange={() => toggleBuiltinOperation(key)}
                              label={<span className="sr-only">{key}</span>}
                            />
                            <span onClick={() => toggleBuiltinOperation(key)}>{op.name}</span>
                          </div>
                        );
                      })}
                    </div>
                  ))}
                </div>
              ) : null}
              {catalog && builtinOps.length === 0 ? <p className="text-xs text-slate-500">{t("mcp.noTools")}</p> : null}
            </div>
          </>
        ) : (
          <>
        <Field label={t("mcp.name")}>
          <Input value={form.name} onChange={(value) => set("name", value)} />
        </Field>
        <Field label={t("mcp.alias")} hint={server ? t("mcp.prefix") + ": " + server.prefix : undefined}>
          <Input value={form.alias} onChange={(value) => set("alias", value)} />
        </Field>
        <Field label={t("mcp.description")}>
          <Input value={form.description} onChange={(value) => set("description", value)} />
        </Field>
        <Field label={t("mcp.transport")}>
          <Select
            value={form.transport}
            popupProps={{ destroyOnClose: true }}
            options={[
              { value: "http", label: "Streamable HTTP" },
              { value: "sse", label: "SSE" },
            ]}
            onChange={(value) => set("transport", String(value ?? ""))}
          />
        </Field>
        <Field label={t("mcp.url")}>
          <Input value={form.url} onChange={(value) => set("url", value)} />
        </Field>
        <Field label={t("mcp.authMode")}>
          <Select
            value={form.auth_mode}
            popupProps={{ destroyOnClose: true }}
            options={[
              { value: "none", label: t("mcp.authNone") },
              { value: "bearer", label: t("mcp.authBearer") },
              { value: "credential", label: t("mcp.credential") },
            ]}
            onChange={(value) => set("auth_mode", String(value ?? ""))}
          />
        </Field>
        {form.auth_mode !== "none" ? (
          <Field label={t("mcp.credential")}>
            <Select
              value={form.credential_id}
              popupProps={{ destroyOnClose: true }}
              options={[
                { value: 0, label: t("mcp.selectCredential") },
                ...(credentials.data?.credentials ?? []).map((c) => ({ value: c.id, label: c.name })),
              ]}
              onChange={(value) => set("credential_id", Number(value))}
            />
          </Field>
        ) : null}
        <div className="space-y-2">
          <div className="text-sm font-medium text-slate-700">{t("mcp.customHeaders")}</div>
          {form.headers.map((row, index) => (
            <div key={index} className="grid grid-cols-[1fr_1fr_auto] gap-2">
              <label>
                <span className="sr-only">{t("mcp.headerKey")}</span>
                <Input
                  value={row.key}
                  onChange={(value) =>
                    setForm((f) => ({ ...f, headers: f.headers.map((h, i) => (i === index ? { ...h, key: value } : h)) }))
                  }
                />
              </label>
              <label>
                <span className="sr-only">{t("mcp.headerValue")}</span>
                <Input
                  value={row.value}
                  onChange={(value) =>
                    setForm((f) => ({ ...f, headers: f.headers.map((h, i) => (i === index ? { ...h, value } : h)) }))
                  }
                />
              </label>
              <Button
                theme="danger"
                variant="text"
                onClick={() => setForm((f) => ({ ...f, headers: f.headers.filter((_, i) => i !== index) }))}
              >
                ×
              </Button>
            </div>
          ))}
          <Button theme="default" variant="outline" onClick={() => set("headers", [...form.headers, { key: "", value: "" }])}>
            {t("mcp.addHeader")}
          </Button>
        </div>
        <Field label={t("mcp.toolAllowlist")} hint={t("mcp.toolListHint")}>
          <Input
            value={drafts.tool_allowlist}
            onChange={(value) => setDraft("tool_allowlist", value)}
            onBlur={() => commitDraft("tool_allowlist")}
          />
        </Field>
        <Field label={t("mcp.toolDenylist")} hint={t("mcp.toolListHint")}>
          <Input
            value={drafts.tool_denylist}
            onChange={(value) => setDraft("tool_denylist", value)}
            onBlur={() => commitDraft("tool_denylist")}
          />
        </Field>
        <div className="space-y-2">
          <Button
            theme="default"
            variant="outline"
            onClick={() => void loadCatalog()}
            disabled={!server || loadingCatalog}
            tag="button"
          >
            {t("mcp.fetchTools")}
          </Button>
          {!server ? <p className="text-xs text-slate-500">{t("mcp.savedOnlyToolsHint")}</p> : null}
          {catalog && catalog.length === 0 ? <p className="text-xs text-slate-500">{t("mcp.noTools")}</p> : null}
          {catalog && catalog.length > 0 ? (
            <div className="rounded-md border border-line p-2">
              <div className="mb-1 flex flex-wrap items-center justify-between gap-2 text-xs text-slate-500">
                <span>{t("mcp.toolCatalogHint")}</span>
                <div className="flex gap-1">
                  <Button theme="default" variant="outline" size="small" onClick={() => setAllTools("tool_allowlist")}>
                    {t("mcp.allowAll")}
                  </Button>
                  <Button theme="default" variant="outline" size="small" onClick={() => setAllTools("tool_denylist")}>
                    {t("mcp.denyAll")}
                  </Button>
                </div>
              </div>
              {catalog.map((tool) => (
                <div key={tool.name} className="flex items-center justify-between gap-2 py-0.5 text-sm">
                  <span title={tool.description}>{tool.name}</span>
                  <div className="flex gap-3">
                    <div className="flex items-center gap-1 text-xs">
                      <Checkbox
                        checked={parseToolList(drafts.tool_allowlist).includes(tool.name)}
                        onChange={() => toggleTool("tool_allowlist", tool.name)}
                        label={<span className="sr-only">{tool.name + " allowlist"}</span>}
                      />
                      <span onClick={() => toggleTool("tool_allowlist", tool.name)}>{t("mcp.toolAllowlist")}</span>
                    </div>
                    <div className="flex items-center gap-1 text-xs">
                      <Checkbox
                        checked={parseToolList(drafts.tool_denylist).includes(tool.name)}
                        onChange={() => toggleTool("tool_denylist", tool.name)}
                        label={<span className="sr-only">{tool.name + " denylist"}</span>}
                      />
                      <span onClick={() => toggleTool("tool_denylist", tool.name)}>{t("mcp.toolDenylist")}</span>
                    </div>
                  </div>
                </div>
              ))}
            </div>
          ) : null}
        </div>
        <Field label={t("mcp.timeout")}>
          <Input
            type="number"
            value={String(form.timeout_seconds)}
            onChange={(value) => set("timeout_seconds", Number(value))}
          />
        </Field>
        <div className="flex items-center gap-2">
          <Button theme="default" variant="outline" onClick={() => void runTest()} disabled={testing} tag="button">
            {t("mcp.test")}
          </Button>
          {testResult ? (
            <Badge tone={testResult.ok ? "green" : "red"}>
              {testResult.ok
                ? t("mcp.testOk", { ms: testResult.latency_ms, count: testResult.tool_count })
                : [t("mcp.testFailed"), testResult.message || testResult.error_kind].filter(Boolean).join(": ")}
            </Badge>
          ) : null}
        </div>
        {testResult?.ok ? (
          <div className="rounded-md border border-line p-2 text-xs text-slate-600">
            <div>{t("mcp.testInfo", { name: testResult.server_name, version: testResult.server_version })}</div>
            <div className="mt-1">{t("mcp.toolsPreview")}: {testResult.tools_preview.map((tool) => tool.name).join(", ") || "—"}</div>
          </div>
        ) : null}
          </>
        )}
        {error ? <ErrorText>{error}</ErrorText> : null}
      </div>
    </Drawer>
  );
}
