import { useQueryClient } from "@tanstack/react-query";
import { useState } from "react";

import type { ConnectivityResult, Credential, ProviderModel, ProviderModelGroupUpdate } from "@/api/types";
import { Button, Input, Select } from "tdesign-react";
import { ConfirmDialog } from "@/components/td/ConfirmDialog";
import { Drawer } from "@/components/td/Drawer";
import { Field } from "@/components/td/Field";
import { useToast } from "@/components/ui/Toast";
import { Badge, ErrorText } from "@/components/ui/primitives";
import { useI18n } from "@/i18n";
import { api } from "@/lib/api";
import { parseTokenCount } from "@/lib/tokens";

import { runBatch } from "./batch";
import { CapabilityFields, type CapabilityValues } from "./capabilities";
import { modelConfigInconsistent, type ModelGroup } from "./groups";
import { VariantDrawer } from "./VariantDrawer";

/** parseLimit 把限额文本收敛成整数：空串、NaN、小数、越界都返回 null，由提交点内联报错。
 *  quota_day 的 -1 是「不限」的合法值，其余限额 0 表示不限。 */
function parseLimit(raw: string, min: number): number | null {
  const text = raw.trim();
  if (!/^-?\d+$/.test(text)) return null;
  const value = Number(text);
  return Number.isSafeInteger(value) && value >= min ? value : null;
}

/** ModelVariants 列出同一模型下的凭据变体，并支持逐条测试/编辑/删除以及添加新变体。 */
export function ModelVariants({ group, credentials }: { group: ModelGroup; credentials: Credential[] }) {
  const { t } = useI18n();
  const toast = useToast();
  const client = useQueryClient();
  const [editing, setEditing] = useState<ProviderModel | null>(null);
  const [deleting, setDeleting] = useState<ProviderModel | null>(null);
  const [deletingBusy, setDeletingBusy] = useState(false);
  const [addCred, setAddCred] = useState<number | null>(null);
  const [adding, setAdding] = useState(false);

  function credentialLabel(credentialID: number): string {
    if (credentialID === 0) return t("provider.noCredential");
    return credentials.find((c) => c.id === credentialID)?.name ?? "—";
  }

  async function test(id: number) {
    try {
      const res = await api<ConnectivityResult>("/admin/provider-models/" + id + "/connectivity", { method: "POST" });
      if (res.ok) {
        const parts = [t("model.testOk", { ms: res.latency_ms ?? 0 })];
        if (res.reply) parts.push(t("model.testReply", { reply: res.reply }));
        if (res.upstream_id) parts.push(res.upstream_model ? res.upstream_model + " · " + res.upstream_id : res.upstream_id);
        toast(parts.join(" · "), "success");
      } else {
        toast(res.message ?? res.error_kind ?? t("usage.status"));
      }
    } catch (err) {
      toast(err instanceof Error ? err.message : String(err));
    }
  }

  async function setAllEnabled(enabled: boolean) {
    const ids = group.rows.map((r) => r.id);
    const { failed, firstError } = await runBatch(ids, (id) =>
      api("/admin/provider-models/" + id, { method: "PUT", body: JSON.stringify({ enabled }) }),
    );
    await client.invalidateQueries({ queryKey: ["provider-models"] });
    if (failed > 0) {
      toast(t("provider.batchFailed", { failed, total: ids.length }) + (firstError ? `: ${firstError}` : ""));
    }
  }

  async function removeVariant(target: ProviderModel) {
    setDeletingBusy(true);
    try {
      await api("/admin/provider-models/" + target.id, { method: "DELETE" });
      await client.invalidateQueries({ queryKey: ["provider-models"] });
    } catch (err) {
      toast(err instanceof Error ? err.message : String(err));
    } finally {
      setDeletingBusy(false);
      setDeleting(null);
    }
  }

  const usedCreds = new Set(group.rows.map((r) => r.credential_id));
  const options: Array<{ id: number; label: string }> = [
    ...credentials.filter((c) => !usedCreds.has(c.id)).map((c) => ({ id: c.id, label: c.name })),
    ...(usedCreds.has(0) ? [] : [{ id: 0, label: t("provider.noCredential") }]),
  ];
  const selectedAdd = addCred !== null && options.some((o) => o.id === addCred) ? addCred : (options[0]?.id ?? null);
  const editingOtherCreds = editing
    ? new Set(group.rows.filter((r) => r.id !== editing.id).map((r) => r.credential_id))
    : new Set<number>();
  const editingCredentials = editing
    ? credentials.filter((c) => c.id === editing.credential_id || !editingOtherCreds.has(c.id))
    : [];

  async function addVariant() {
    if (selectedAdd === null) return;
    setAdding(true);
    try {
      await api("/admin/provider-model-groups/" + group.rep.id + "/variants", {
        method: "POST",
        body: JSON.stringify({ credential_id: selectedAdd }),
      });
      await client.invalidateQueries({ queryKey: ["provider-models"] });
      setAddCred(null);
    } catch (err) {
      toast(err instanceof Error ? err.message : String(err));
    } finally {
      setAdding(false);
    }
  }

  return (
    <div className="space-y-2">
      <div className="space-y-2">
        {group.rows.map((row) => (
          <div
            key={row.id}
            className="rounded-lg border border-line bg-surface p-2 text-sm"
            data-testid={"variant-row-" + row.id}
          >
            <div className="flex flex-wrap items-center gap-2">
              <div className="min-w-0 flex-1">
                <div className="flex items-center gap-2">
                  <span className="truncate text-xs font-medium">{credentialLabel(row.credential_id)}</span>
                  {row.enabled ? <Badge tone="green">{t("common.enabled")}</Badge> : <Badge>{t("common.disabled")}</Badge>}
                </div>
                <div className="truncate font-mono text-xs text-slate-500" title={row.url}>
                  {row.url}
                </div>
              </div>
                <div className="flex items-center gap-1">
                <Button theme="default" variant="text" size="small" onClick={() => void test(row.id)}>{t("model.test")}</Button>
                <Button theme="default" variant="text" size="small" onClick={() => setEditing(row)}>{t("common.edit")}</Button>
                <Button theme="danger" variant="text" size="small" onClick={() => setDeleting(row)}>
                  {t("common.delete")}
                </Button>
              </div>
            </div>
          </div>
        ))}
      </div>

      <div className="flex flex-wrap items-center gap-2">
        <Button theme="default" variant="text" size="small" onClick={() => void setAllEnabled(true)}>{t("provider.enableAll")}</Button>
        <Button theme="default" variant="text" size="small" onClick={() => void setAllEnabled(false)}>{t("provider.disableAll")}</Button>
        <label data-testid={"add-variant-credential-" + group.rep.id} className="block w-56">
          <span className="sr-only">{t("provider.selectCredential")}</span>
          <Select
            value={selectedAdd === null ? "" : String(selectedAdd)}
            popupProps={{ destroyOnClose: true }}
            onChange={(value) => setAddCred(Number(value))}
            disabled={selectedAdd === null || adding}
            options={
              options.length === 0
                ? [{ value: "", label: t("common.empty") }]
                : options.map((o) => ({ value: String(o.id), label: o.label }))
            }
          />
        </label>
        <Button theme="primary" onClick={() => void addVariant()} disabled={selectedAdd === null || adding} tag="button">
          {t("provider.addVariant")}
        </Button>
      </div>

      {editing ? (
        <VariantDrawer
          key={editing.id}
          model={editing}
          credentials={editingCredentials}
          noCredentialAvailable={editing.credential_id === 0 || !editingOtherCreds.has(0)}
          onClose={() => setEditing(null)}
        />
      ) : null}
      <ConfirmDialog
        open={deleting !== null}
        title={t("common.delete")}
        description={deleting ? credentialLabel(deleting.credential_id) + " · " + deleting.url : undefined}
        danger
        busy={deletingBusy}
        onCancel={() => setDeleting(null)}
        onConfirm={() => deleting && void removeVariant(deleting)}
      />
    </div>
  );
}

/** ModelGroupDrawer 编辑一个模型组的模型级配置（显示名、配额、能力），底部管理凭据变体。 */
export function ModelGroupDrawer({
  group,
  credentials,
  onClose,
}: {
  group: ModelGroup;
  credentials: Credential[];
  onClose: () => void;
}) {
  const { t } = useI18n();
  const client = useQueryClient();
  const rep = group.rep;
  const [modelName, setModelName] = useState(rep.model_name);
  // 三个限额同样用字符串草稿承接：空串必须与 0 区分，不能直接变成 0（不限/清零）。
  const [quotaDay, setQuotaDay] = useState(String(rep.quota_day));
  const [rpmLimit, setRpmLimit] = useState(String(rep.rpm_limit));
  const [tpmLimit, setTpmLimit] = useState(String(rep.tpm_limit));
  // 空输入用空串承接（不能塞进 number，否则用户删空就变成 0 而无法区分「未配置」）。
  const [capabilities, setCapabilities] = useState<CapabilityValues>({
    contextWindow: rep.context_window > 0 ? String(rep.context_window) : "",
    maxOutputTokens: rep.max_output_tokens > 0 ? String(rep.max_output_tokens) : "",
    supportsImage: rep.supports_image,
    effortLevels: rep.effort_levels,
  });
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const inconsistent = modelConfigInconsistent(group.rows);

  async function submit() {
    setError("");
    const context = parseTokenCount(capabilities.contextWindow);
    const output = parseTokenCount(capabilities.maxOutputTokens);
    if (context === null || output === null) {
      setError(t("model.positiveIntegerRequired"));
      return;
    }
    const quota = parseLimit(quotaDay, -1);
    const rpm = parseLimit(rpmLimit, 0);
    const tpm = parseLimit(tpmLimit, 0);
    if (quota === null || rpm === null || tpm === null) {
      setError(t("model.positiveIntegerRequired"));
      return;
    }
    setBusy(true);
    try {
      const payload: ProviderModelGroupUpdate = {
        model_name: modelName,
        quota_day: quota,
        rpm_limit: rpm,
        tpm_limit: tpm,
        context_window: context,
        max_output_tokens: output,
        supports_image: capabilities.supportsImage,
        effort_levels: capabilities.effortLevels,
      };
      await api("/admin/provider-model-groups/" + rep.id, {
        method: "PUT",
        body: JSON.stringify(payload),
      });
      await client.invalidateQueries({ queryKey: ["provider-models"] });
      onClose();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <Drawer
      open
      title={t("model.edit")}
      onClose={onClose}
      footer={
        <>
          <Button theme="default" variant="outline" onClick={onClose}>{t("common.cancel")}</Button>
          <Button theme="primary" onClick={() => void submit()} disabled={busy} tag="button">{t("common.save")}</Button>
        </>
      }
    >
      <div className="space-y-3">
        {inconsistent ? <Badge tone="amber">{t("model.inconsistent")}</Badge> : null}
        <Field label={t("model.modelId")}>
          <Input value={group.modelId} disabled={true} />
        </Field>
        <Field label={t("model.name")}>
          <Input value={modelName} onChange={(value) => setModelName(value)} />
        </Field>
        <Field label={t("model.quotaDay")}>
          <Input type="number" value={quotaDay} onChange={(value) => setQuotaDay(value)} />
        </Field>
        <Field label={t("model.rpm")}>
          <Input type="number" value={rpmLimit} onChange={(value) => setRpmLimit(value)} />
        </Field>
        <Field label={t("model.tpm")}>
          <Input type="number" value={tpmLimit} onChange={(value) => setTpmLimit(value)} />
        </Field>

        <CapabilityFields value={capabilities} onChange={setCapabilities} />

        {error ? <ErrorText>{error}</ErrorText> : null}

        <div className="border-t border-line pt-3">
          <div className="mb-2 text-sm font-medium text-slate-700">{t("provider.credentialList")}</div>
          <ModelVariants group={group} credentials={credentials} />
        </div>
      </div>
    </Drawer>
  );
}
