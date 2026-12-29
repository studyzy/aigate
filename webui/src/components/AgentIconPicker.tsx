import { useState } from "react";

import { EntityIcon } from "@/components/EntityIcon";
import { Button, Input } from "@/components/ui/primitives";
import { useToast } from "@/components/ui/Toast";
import { useModalA11y } from "@/components/ui/useModalA11y";
import { useI18n } from "@/i18n";
import { listBuiltinIcons, resolveAgentIcon, resolveConfiguredIcon } from "@/lib/brandIcons";
import { rasterizeImageFileToIcon } from "@/lib/iconUpload";

const BUILTIN_ICONS = listBuiltinIcons();

/** AgentIconPicker 显示规则行图标预览，点击打开浮窗选择内置图标、上传自定义图片或恢复默认。 */
export function AgentIconPicker({
  agentName,
  icon,
  onChange,
}: {
  agentName: string;
  icon: string | undefined;
  onChange: (icon: string | null) => void;
}) {
  const { t } = useI18n();
  const toast = useToast();
  const [open, setOpen] = useState(false);
  const [search, setSearch] = useState("");
  const panelRef = useModalA11y<HTMLDivElement>(open, closeDialog);

  const current = resolveConfiguredIcon(icon) ?? resolveAgentIcon(agentName);

  function closeDialog() {
    setOpen(false);
    setSearch("");
  }

  function openDialog() {
    setSearch("");
    setOpen(true);
  }

  async function handleUpload(file: File) {
    try {
      const dataUri = await rasterizeImageFileToIcon(file);
      onChange(dataUri);
    } catch {
      toast(t("agentIdentify.iconUploadFailed"));
    }
  }

  const keyword = search.trim().toLowerCase();
  const filteredIcons = keyword ? BUILTIN_ICONS.filter((item) => item.key.includes(keyword)) : BUILTIN_ICONS;

  return (
    <>
      <button
        type="button"
        aria-label={t("agentIdentify.iconButtonLabel", { name: agentName })}
        onClick={openDialog}
        data-testid="agent-identify-icon"
        className="inline-flex h-9 w-9 items-center justify-center rounded-lg border border-line bg-surface p-1.5 shadow-sm transition-colors hover:border-line-strong hover:bg-surface-hover focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-blue-500"
      >
        <EntityIcon icon={current} />
      </button>

      {open ? (
        <div
          className="fixed inset-0 z-50 flex items-center justify-center bg-scrim/35 p-4 backdrop-blur-[2px] dark:bg-scrim/60"
          onMouseDown={(e) => {
            if (e.target === e.currentTarget) closeDialog();
          }}
        >
          <div
            ref={panelRef}
            role="dialog"
            aria-modal="true"
            aria-label={t("agentIdentify.iconDialogTitle", { name: agentName })}
            tabIndex={-1}
            data-testid="agent-identify-icon-dialog"
            className="w-full max-w-lg space-y-4 rounded-2xl border border-line bg-surface p-5 shadow-pop outline-none"
          >
            <header className="flex items-center justify-between gap-3">
              <h2 className="text-base font-semibold tracking-tight text-slate-900">
                {t("agentIdentify.iconDialogTitle", { name: agentName })}
              </h2>
              <button
                type="button"
                aria-label={t("common.close")}
                onClick={closeDialog}
                data-testid="agent-identify-icon-close"
                className="inline-flex h-8 w-8 items-center justify-center rounded-lg text-slate-500 transition-colors hover:bg-surface-hover hover:text-slate-700 focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-blue-500"
              >
                <svg viewBox="0 0 20 20" aria-hidden="true" className="h-4 w-4" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round">
                  <path d="M5 5l10 10M15 5L5 15" />
                </svg>
              </button>
            </header>

            <div className="flex justify-center rounded-xl border border-line bg-surface-muted/40 p-4">
              <span className="inline-flex h-20 w-20 items-center justify-center rounded-xl bg-[#ffffff] p-2 ring-1 ring-black/10">
                <img
                  src={current.src}
                  alt=""
                  aria-hidden="true"
                  data-brand-icon={current.key}
                  data-testid="agent-identify-icon-preview"
                  className="h-full w-full object-contain"
                />
              </span>
            </div>

            <Input
              value={search}
              onChange={(e) => setSearch(e.target.value)}
              placeholder={t("agentIdentify.searchBuiltin")}
              aria-label={t("agentIdentify.searchBuiltin")}
              data-testid="agent-identify-icon-search"
            />

            <div className="grid max-h-64 grid-cols-6 gap-1.5 overflow-y-auto sm:grid-cols-8">
              {filteredIcons.map((item) => (
                <button
                  key={item.key}
                  type="button"
                  title={item.key}
                  aria-label={item.key}
                  aria-pressed={icon === "builtin:" + item.key}
                  onClick={() => onChange("builtin:" + item.key)}
                  className="flex items-center justify-center rounded-md border border-line bg-surface p-2 focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-blue-500 hover:border-blue-500"
                  data-testid={`agent-identify-icon-option-${item.key}`}
                >
                  <span className="inline-flex h-8 w-8 items-center justify-center rounded bg-[#ffffff] p-1 ring-1 ring-black/10">
                    <img src={item.src} alt="" className="h-full w-full object-contain" />
                  </span>
                </button>
              ))}
            </div>

            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex flex-wrap items-center gap-2">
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
                      if (file) void handleUpload(file);
                    }}
                    data-testid="agent-identify-icon-upload"
                  />
                </label>
                <Button
                  variant="secondary"
                  size="sm"
                  disabled={!icon}
                  onClick={() => onChange(null)}
                  data-testid="agent-identify-icon-reset"
                >
                  {t("agentIdentify.iconReset")}
                </Button>
              </div>
              <Button onClick={closeDialog} data-testid="agent-identify-icon-done">
                {t("agentIdentify.iconDone")}
              </Button>
            </div>
          </div>
        </div>
      ) : null}
    </>
  );
}
