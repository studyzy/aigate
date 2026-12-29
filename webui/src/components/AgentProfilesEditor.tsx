import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useId, useState } from "react";

import type { AgentIconsResponse, AgentProfile } from "@/api/types";
import { EntityIcon } from "@/components/EntityIcon";
import { QueryError } from "@/components/ui/QueryError";
import { Button, Field, Input } from "@/components/ui/primitives";
import { useToast } from "@/components/ui/Toast";
import { useApiMutation } from "@/hooks/useApiMutation";
import { useI18n } from "@/i18n";
import { api } from "@/lib/api";
import { listBuiltinIcons, resolveAgentIcon } from "@/lib/brandIcons";
import { rasterizeImageFileToIcon } from "@/lib/iconUpload";

const BUILTIN_ICONS = listBuiltinIcons();

/** AgentProfilesEditor 管理自定义 Agent 名称与图标绑定，保存后自动刷新全局 agent-icons 缓存。 */
export function AgentProfilesEditor({ suggestedNames }: { suggestedNames?: string[] } = {}) {
  const { t } = useI18n();
  const toast = useToast();
  const queryClient = useQueryClient();
  const datalistId = useId();

  const query = useQuery({
    queryKey: ["agent-icons"],
    queryFn: () => api<AgentIconsResponse>("/api/user/agent-icons"),
  });
  const { data } = query;

  const [draft, setDraft] = useState<AgentProfile[]>([]);
  const [dirty, setDirty] = useState(false);
  const [pickerIndex, setPickerIndex] = useState<number | null>(null);
  const [search, setSearch] = useState("");

  useEffect(() => {
    if (!dirty && data?.profiles) {
      setDraft(data.profiles);
    }
  }, [data, dirty]);

  const saveMutation = useApiMutation<AgentIconsResponse, AgentProfile[]>(
    [["agent-icons"]],
    (profiles) =>
      api<AgentIconsResponse>("/admin/settings/agent-profiles", {
        method: "PUT",
        body: JSON.stringify({ profiles }),
      }),
    {
      onSuccess: (saved) => {
        const profiles = saved.profiles ?? [];
        setDraft(profiles);
        setDirty(false);
        setPickerIndex(null);
        queryClient.setQueryData<AgentIconsResponse>(["agent-icons"], { profiles });
        toast(t("common.saved"), "success");
      },
    },
  );

  const nameCounts = new Map<string, number>();
  for (const row of draft) {
    const key = row.name.trim().toLowerCase();
    if (!key) continue;
    nameCounts.set(key, (nameCounts.get(key) ?? 0) + 1);
  }
  const hasDuplicate = Array.from(nameCounts.values()).some((count) => count > 1);

  function updateRow(index: number, patch: Partial<AgentProfile>) {
    setDraft((prev) => prev.map((row, i) => (i === index ? { ...row, ...patch } : row)));
    setDirty(true);
  }

  function togglePicker(index: number) {
    setPickerIndex((prev) => (prev === index ? null : index));
    setSearch("");
  }

  async function handleUpload(index: number, file: File) {
    try {
      const dataUri = await rasterizeImageFileToIcon(file);
      updateRow(index, { icon: dataUri });
    } catch {
      toast(t("agentIdentify.iconUploadFailed"));
    }
  }

  function handleSave() {
    // 首次 GET 未成功返回数据前禁止提交，避免把未加载的空草稿覆盖到线上。
    if (!data || query.isLoading || hasDuplicate) return;
    const profiles = draft
      .filter((row) => row.name.trim().toLowerCase() !== "" && row.icon !== "")
      .map((row) => ({ name: row.name.trim().toLowerCase(), icon: row.icon }));
    saveMutation.mutate(profiles);
  }

  const keyword = search.trim().toLowerCase();
  const filteredIcons = keyword ? BUILTIN_ICONS.filter((item) => item.key.includes(keyword)) : BUILTIN_ICONS;

  return (
    <div className="space-y-3">
      <div>
        <h3 className="text-sm font-medium text-slate-700">{t("agentIdentify.profilesTitle")}</h3>
        <p className="mt-1 text-xs text-slate-500">{t("agentIdentify.profilesHint")}</p>
      </div>

      <datalist id={datalistId}>
        {(suggestedNames ?? []).map((name) => (
          <option key={name} value={name} />
        ))}
      </datalist>

      {hasDuplicate ? (
        <p role="alert" className="text-xs text-red-600 dark:text-red-400">
          {t("agentIdentify.duplicateAgent")}
        </p>
      ) : null}

      {query.isError && !data ? (
        <QueryError error={query.error} onRetry={() => void query.refetch()} />
      ) : null}

      {draft.length === 0 ? <p className="text-xs text-slate-500">{t("agentIdentify.emptyProfiles")}</p> : null}
      {draft.map((row, index) => {
        const key = row.name.trim().toLowerCase();
        const customIcons = key ? { [key]: row.icon } : undefined;
        const previewIcon = resolveAgentIcon(row.name, customIcons);
        const pickerOpen = pickerIndex === index;

        return (
          <div key={index} className="space-y-2 rounded-lg border border-line p-3" data-testid="agent-profile-row">
            <div className="flex flex-wrap items-end gap-2">
              <div className="flex h-9 items-center">
                <EntityIcon icon={previewIcon} />
              </div>
              <div className="min-w-[12rem] flex-1">
                <Field label={t("agentIdentify.name")}>
                  <Input
                    value={row.name}
                    list={suggestedNames && suggestedNames.length > 0 ? datalistId : undefined}
                    onChange={(e) => updateRow(index, { name: e.target.value })}
                    data-testid="agent-profile-name"
                  />
                </Field>
              </div>
              <div className="flex flex-wrap items-center gap-2">
                <Button
                  variant="secondary"
                  size="sm"
                  aria-expanded={pickerOpen}
                  onClick={() => togglePicker(index)}
                  data-testid="agent-profile-builtin"
                >
                  {t("agentIdentify.chooseBuiltin")}
                </Button>
                <label className="inline-flex cursor-pointer items-center justify-center gap-1.5 whitespace-nowrap rounded-lg border border-line bg-surface px-2.5 py-1.5 text-xs font-medium text-slate-700 shadow-sm transition-colors hover:border-line-strong hover:bg-surface-hover">
                  {t("agentIdentify.uploadIcon")}
                  <input
                    type="file"
                    accept="image/png,image/jpeg,image/webp,image/svg+xml"
                    className="hidden"
                    onChange={(e) => {
                      const input = e.currentTarget;
                      const file = input.files?.[0];
                      input.value = "";
                      if (file) void handleUpload(index, file);
                    }}
                    data-testid="agent-profile-upload"
                  />
                </label>
                <Button
                  variant="danger-ghost"
                  size="sm"
                  aria-label={t("common.delete")}
                  onClick={() => {
                    setDraft((prev) => prev.filter((_, i) => i !== index));
                    setDirty(true);
                    setPickerIndex(null);
                  }}
                  data-testid="agent-profile-remove"
                >
                  {t("common.delete")}
                </Button>
              </div>
            </div>

            {pickerOpen ? (
              <div className="space-y-2 rounded-lg border border-line bg-surface-muted/30 p-2" data-testid="agent-profile-builtin-panel">
                <Input
                  value={search}
                  onChange={(e) => setSearch(e.target.value)}
                  placeholder={t("agentIdentify.searchBuiltin")}
                  aria-label={t("agentIdentify.searchBuiltin")}
                  data-testid="agent-profile-builtin-search"
                />
                <div className="grid max-h-56 grid-cols-6 gap-1.5 overflow-y-auto sm:grid-cols-8">
                  {filteredIcons.map((item) => (
                    <button
                      key={item.key}
                      type="button"
                      title={item.key}
                      aria-label={item.key}
                      onClick={() => {
                        updateRow(index, { icon: "builtin:" + item.key });
                        setPickerIndex(null);
                        setSearch("");
                      }}
                      className="flex items-center justify-center rounded-md border border-line bg-surface p-2 hover:border-blue-500"
                      data-testid={`agent-profile-builtin-option-${item.key}`}
                    >
                      <img src={item.src} alt="" className="h-6 w-6 object-contain" />
                    </button>
                  ))}
                </div>
              </div>
            ) : null}
          </div>
        );
      })}

      <div className="flex flex-wrap items-center gap-2">
        <Button
          variant="secondary"
          onClick={() => {
            setDraft((prev) => [...prev, { name: "", icon: "" }]);
            setDirty(true);
          }}
          data-testid="agent-profile-add"
        >
          {t("agentIdentify.addProfile")}
        </Button>
        <Button
          onClick={handleSave}
          disabled={!data || query.isLoading || hasDuplicate || saveMutation.isPending}
          data-testid="agent-profile-save"
        >
          {saveMutation.isPending ? t("common.loading") : t("agentIdentify.saveProfiles")}
        </Button>
      </div>
    </div>
  );
}
