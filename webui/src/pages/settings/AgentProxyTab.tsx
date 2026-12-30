import { useQuery } from "@tanstack/react-query";
import { useEffect, useState } from "react";

import type { AgentProxyConfig, AgentProxyHostRule } from "@/api/types";
import { QueryError } from "@/components/ui/QueryError";
import { Badge, Button, Field, Input, Select, Spinner } from "@/components/ui/primitives";
import { useToast } from "@/components/ui/Toast";
import { useApiMutation } from "@/hooks/useApiMutation";
import { useI18n } from "@/i18n";
import { api, downloadFile } from "@/lib/api";

/** AgentProxyTab 展示 Agent 透明代理启用状态、编辑主机规则，并提供根 CA 证书下载。 */
export function AgentProxyTab() {
  const { t } = useI18n();
  const toast = useToast();
  const query = useQuery({
    queryKey: ["agent-proxy-config"],
    queryFn: () => api<AgentProxyConfig>("/admin/proxy/config"),
  });
  const [hosts, setHosts] = useState<AgentProxyHostRule[] | null>(null);
  const [downloadingCa, setDownloadingCa] = useState(false);

  // 只在首次拿到配置时回填草稿，保存失败时保留用户编辑。
  useEffect(() => {
    if (query.data && hosts === null) setHosts(query.data.hosts);
  }, [query.data, hosts]);

  const save = useApiMutation<AgentProxyConfig, AgentProxyHostRule[]>(
    [["agent-proxy-config"]],
    (next) =>
      api<AgentProxyConfig>("/admin/proxy/config", {
        method: "PUT",
        body: JSON.stringify({ hosts: next }),
      }),
    {
      onSuccess: (data) => {
        setHosts(data.hosts);
        toast(t("common.saved"), "success");
      },
    },
  );

  async function downloadCa() {
    if (downloadingCa) return;
    setDownloadingCa(true);
    try {
      await downloadFile("/admin/proxy/ca", "aigate-proxy-ca.pem");
    } catch (err) {
      toast(err instanceof Error ? err.message : String(err));
    } finally {
      setDownloadingCa(false);
    }
  }

  // 失败必须先于 loading 判断，否则永远停在加载态。
  if (query.isError) return <QueryError error={query.error} onRetry={() => void query.refetch()} />;
  if (!query.data || hosts === null) return <Spinner label={t("common.loading")} />;

  function updateHost(index: number, next: AgentProxyHostRule) {
    setHosts((prev) => (prev ? prev.map((rule, i) => (i === index ? next : rule)) : prev));
  }

  return (
    <div className="space-y-4">
      <div className="rounded-2xl border border-line bg-surface p-5 shadow-card">
        <div className="text-sm font-medium text-slate-700">{t("settings.agentProxy.title")}</div>
        <p className="mt-1 text-xs leading-relaxed text-slate-500">{t("settings.agentProxy.hint")}</p>
        <div className="mt-3 flex items-center gap-2">
          <span className="text-sm text-slate-700">{t("settings.agentProxy.status")}</span>
          <span data-testid="agent-proxy-status">
            <Badge tone={query.data.proxy_enabled ? "green" : "slate"}>
              {query.data.proxy_enabled
                ? t("settings.agentProxy.enabled")
                : t("settings.agentProxy.disabled")}
            </Badge>
          </span>
        </div>
      </div>

      <div className="space-y-3 rounded-2xl border border-line bg-surface p-5 shadow-card">
        <div>
          <h3 className="text-sm font-medium text-slate-700">{t("settings.agentProxy.hostsTitle")}</h3>
          <p className="mt-1 text-xs leading-relaxed text-slate-500">
            {t("settings.agentProxy.hostsHint")}
          </p>
        </div>
        {hosts.length === 0 ? (
          <p className="text-xs text-slate-500">{t("settings.agentProxy.emptyHosts")}</p>
        ) : null}
        {hosts.map((rule, index) => (
          <div
            key={index}
            className="flex flex-wrap items-end gap-2 rounded-lg border border-line p-3"
            data-testid="agent-proxy-row"
          >
            <div className="min-w-[16rem] flex-[2]">
              <Field label={t("settings.agentProxy.host")}>
                <Input
                  value={rule.host}
                  onChange={(event) => updateHost(index, { ...rule, host: event.target.value })}
                  className="font-mono"
                  data-testid="agent-proxy-host"
                />
              </Field>
            </div>
            <div className="min-w-[10rem] flex-1">
              <Field label={t("settings.agentProxy.action")}>
                <Select
                  value={rule.action}
                  onChange={(event) =>
                    updateHost(index, {
                      ...rule,
                      action: event.target.value as AgentProxyHostRule["action"],
                    })
                  }
                  data-testid="agent-proxy-action"
                >
                  <option value="inspect">{t("settings.agentProxy.actionInspect")}</option>
                  <option value="tunnel">{t("settings.agentProxy.actionTunnel")}</option>
                </Select>
              </Field>
            </div>
            <Button
              variant="danger-ghost"
              aria-label={t("common.delete")}
              onClick={() =>
                setHosts((prev) => (prev ? prev.filter((_, i) => i !== index) : prev))
              }
              data-testid="agent-proxy-remove"
            >
              {t("common.delete")}
            </Button>
          </div>
        ))}
        <div className="flex flex-wrap items-center gap-2">
          <Button
            variant="secondary"
            onClick={() => setHosts((prev) => [...(prev ?? []), { host: "", action: "inspect" }])}
            data-testid="agent-proxy-add"
          >
            {t("settings.agentProxy.addHost")}
          </Button>
          <Button
            className="ml-auto"
            onClick={() => save.mutate(hosts)}
            disabled={save.isPending}
            data-testid="agent-proxy-save"
          >
            {save.isPending ? t("common.loading") : t("settings.agentProxy.saveHosts")}
          </Button>
        </div>
      </div>

      <div className="space-y-3 rounded-2xl border border-line bg-surface p-5 shadow-card">
        <div className="text-sm font-medium text-slate-700">{t("settings.agentProxy.caTitle")}</div>
        <p className="text-xs leading-relaxed text-slate-500">{t("settings.agentProxy.caHint")}</p>
        <Button
          variant="secondary"
          onClick={() => void downloadCa()}
          disabled={!query.data.proxy_enabled || downloadingCa}
          data-testid="agent-proxy-download-ca"
        >
          {t("settings.agentProxy.downloadCa")}
        </Button>
      </div>
    </div>
  );
}
