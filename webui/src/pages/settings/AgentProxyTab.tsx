import { useQuery } from "@tanstack/react-query";
import { useEffect, useState } from "react";
import { Button, Input, Select } from "tdesign-react";

import type { AgentProxyConfig, AgentProxyHostRule } from "@/api/types";
import { Field } from "@/components/td/Field";
import { QueryError } from "@/components/ui/QueryError";
import { Badge, Spinner } from "@/components/ui/primitives";
import { useToast } from "@/components/ui/Toast";
import { useApiMutation } from "@/hooks/useApiMutation";
import { useI18n } from "@/i18n";
import { api, downloadFile, fetchAuthenticatedFile } from "@/lib/api";

const SHA256_K = new Uint32Array([
  0x428a2f98, 0x71374491, 0xb5c0fbcf, 0xe9b5dba5, 0x3956c25b, 0x59f111f1, 0x923f82a4, 0xab1c5ed5,
  0xd807aa98, 0x12835b01, 0x243185be, 0x550c7dc3, 0x72be5d74, 0x80deb1fe, 0x9bdc06a7, 0xc19bf174,
  0xe49b69c1, 0xefbe4786, 0x0fc19dc6, 0x240ca1cc, 0x2de92c6f, 0x4a7484aa, 0x5cb0a9dc, 0x76f988da,
  0x983e5152, 0xa831c66d, 0xb00327c8, 0xbf597fc7, 0xc6e00bf3, 0xd5a79147, 0x06ca6351, 0x14292967,
  0x27b70a85, 0x2e1b2138, 0x4d2c6dfc, 0x53380d13, 0x650a7354, 0x766a0abb, 0x81c2c92e, 0x92722c85,
  0xa2bfe8a1, 0xa81a664b, 0xc24b8b70, 0xc76c51a3, 0xd192e819, 0xd6990624, 0xf40e3585, 0x106aa070,
  0x19a4c116, 0x1e376c08, 0x2748774c, 0x34b0bcb5, 0x391c0cb3, 0x4ed8aa4a, 0x5b9cca4f, 0x682e6ff3,
  0x748f82ee, 0x78a5636f, 0x84c87814, 0x8cc70208, 0x90befffa, 0xa4506ceb, 0xbef9a3f7, 0xc67178f2,
]);

function rotr(value: number, bits: number): number {
  return (value >>> bits) | (value << (32 - bits));
}

// sha256 计算字节数组的 SHA-256 摘要；不依赖仅在安全上下文可用的 crypto.subtle。
function sha256(message: Uint8Array): Uint8Array {
  const paddedLength = Math.ceil((message.length + 9) / 64) * 64;
  const padded = new Uint8Array(paddedLength);
  padded.set(message);
  padded[message.length] = 0x80;
  const view = new DataView(padded.buffer);
  const bitLength = message.length * 8;
  view.setUint32(paddedLength - 8, Math.floor(bitLength / 0x100000000));
  view.setUint32(paddedLength - 4, bitLength >>> 0);
  const hash = new Uint32Array([
    0x6a09e667, 0xbb67ae85, 0x3c6ef372, 0xa54ff53a,
    0x510e527f, 0x9b05688c, 0x1f83d9ab, 0x5be0cd19,
  ]);
  const words = new Uint32Array(64);
  for (let offset = 0; offset < paddedLength; offset += 64) {
    for (let i = 0; i < 16; i += 1) words[i] = view.getUint32(offset + i * 4);
    for (let i = 16; i < 64; i += 1) {
      const x = words[i - 15];
      const y = words[i - 2];
      const s0 = rotr(x, 7) ^ rotr(x, 18) ^ (x >>> 3);
      const s1 = rotr(y, 17) ^ rotr(y, 19) ^ (y >>> 10);
      words[i] = (words[i - 16] + s0 + words[i - 7] + s1) >>> 0;
    }
    let a = hash[0];
    let b = hash[1];
    let c = hash[2];
    let d = hash[3];
    let e = hash[4];
    let f = hash[5];
    let g = hash[6];
    let h = hash[7];
    for (let i = 0; i < 64; i += 1) {
      const s1 = rotr(e, 6) ^ rotr(e, 11) ^ rotr(e, 25);
      const ch = (e & f) ^ (~e & g);
      const temp1 = (h + s1 + ch + SHA256_K[i] + words[i]) >>> 0;
      const s0 = rotr(a, 2) ^ rotr(a, 13) ^ rotr(a, 22);
      const maj = (a & b) ^ (a & c) ^ (b & c);
      const temp2 = (s0 + maj) >>> 0;
      h = g;
      g = f;
      f = e;
      e = (d + temp1) >>> 0;
      d = c;
      c = b;
      b = a;
      a = (temp1 + temp2) >>> 0;
    }
    hash[0] = (hash[0] + a) >>> 0;
    hash[1] = (hash[1] + b) >>> 0;
    hash[2] = (hash[2] + c) >>> 0;
    hash[3] = (hash[3] + d) >>> 0;
    hash[4] = (hash[4] + e) >>> 0;
    hash[5] = (hash[5] + f) >>> 0;
    hash[6] = (hash[6] + g) >>> 0;
    hash[7] = (hash[7] + h) >>> 0;
  }
  const digest = new Uint8Array(32);
  const digestView = new DataView(digest.buffer);
  for (let i = 0; i < 8; i += 1) digestView.setUint32(i * 4, hash[i]);
  return digest;
}

// pemCertificateFingerprint 解析证书 PEM 为 DER 并返回大写冒号分隔的 SHA-256 指纹；空值或非法 PEM 返回 null。
function pemCertificateFingerprint(pem: string): string | null {
  const match = /-----BEGIN CERTIFICATE-----([\s\S]*?)-----END CERTIFICATE-----/.exec(pem);
  if (!match) return null;
  const base64 = match[1].replace(/\s+/g, "");
  if (base64 === "") return null;
  let binary: string;
  try {
    binary = atob(base64);
  } catch {
    return null;
  }
  if (binary === "") return null;
  const der = new Uint8Array(binary.length);
  for (let i = 0; i < binary.length; i += 1) der[i] = binary.charCodeAt(i);
  return Array.from(sha256(der), (byte) => byte.toString(16).toUpperCase().padStart(2, "0")).join(":");
}

/** AgentProxyTab 展示 Agent 透明代理启用状态、编辑主机规则，并提供根 CA 证书下载。 */
export function AgentProxyTab() {
  const { t } = useI18n();
  const toast = useToast();
  const query = useQuery({
    queryKey: ["agent-proxy-config"],
    queryFn: () => api<AgentProxyConfig>("/admin/proxy/config"),
  });
  const caQuery = useQuery({
    queryKey: ["agent-proxy-ca"],
    queryFn: async () => {
      const res = await fetchAuthenticatedFile("/admin/proxy/ca");
      return pemCertificateFingerprint(await res.text());
    },
    enabled: query.data?.proxy_enabled === true,
    retry: false,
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
                <div className="[&_.t-input]:font-mono">
                  <Input
                    value={rule.host}
                    onChange={(value) => updateHost(index, { ...rule, host: value })}
                    data-testid="agent-proxy-host"
                  />
                </div>
              </Field>
            </div>
            <div className="min-w-[10rem] flex-1">
              <Field label={t("settings.agentProxy.action")}>
                <div data-testid="agent-proxy-action">
                  <Select
                    value={rule.action}
                    popupProps={{ destroyOnClose: true }}
                    options={[
                      { value: "inspect", label: t("settings.agentProxy.actionInspect") },
                      { value: "tunnel", label: t("settings.agentProxy.actionTunnel") },
                    ]}
                    onChange={(value) =>
                      updateHost(index, {
                        ...rule,
                        action: value as AgentProxyHostRule["action"],
                      })
                    }
                  />
                </div>
              </Field>
            </div>
            <Button
              theme="danger"
              variant="text"
              size="small"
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
            theme="default"
            variant="outline"
            onClick={() => setHosts((prev) => [...(prev ?? []), { host: "", action: "inspect" }])}
            data-testid="agent-proxy-add"
          >
            {t("settings.agentProxy.addHost")}
          </Button>
          <Button
            theme="primary"
            tag="button"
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
        {query.data.proxy_enabled ? (
          caQuery.isPending ? (
            <p className="text-xs text-slate-500">{t("common.loading")}</p>
          ) : caQuery.data ? (
            <div>
              <div className="text-xs font-medium text-slate-700">
                {t("settings.agentProxy.caFingerprint")}
              </div>
              <code className="break-all font-mono text-xs text-slate-600" data-testid="agent-proxy-ca-fingerprint">
                {caQuery.data}
              </code>
            </div>
          ) : (
            <p className="text-xs text-slate-500" data-testid="agent-proxy-ca-unavailable">
              {t("settings.agentProxy.caUnavailable")}
            </p>
          )
        ) : null}
        <Button
          theme="default"
          variant="outline"
          tag="button"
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
