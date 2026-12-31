import { useRef, useState } from "react";
import { Button, Input } from "tdesign-react";

import { EntityIcon } from "@/components/EntityIcon";
import { Dialog } from "@/components/td/Dialog";
import { useToast } from "@/components/ui/Toast";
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
  const fileInputRef = useRef<HTMLInputElement>(null);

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

      <Dialog
        open={open}
        role="dialog"
        ariaLabel={t("agentIdentify.iconDialogTitle", { name: agentName })}
        title={t("agentIdentify.iconDialogTitle", { name: agentName })}
        width={512}
        closeOnOverlayClick={true}
        closeBtn={true}
        testId="agent-identify-icon-dialog"
        closeTestId="agent-identify-icon-close"
        onClose={closeDialog}
      >
        <div className="space-y-4">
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

          <div data-testid="agent-identify-icon-search">
            <label>
              <span className="sr-only">{t("agentIdentify.searchBuiltin")}</span>
              <Input
                value={search}
                onChange={(value) => setSearch(value)}
                placeholder={t("agentIdentify.searchBuiltin")}
              />
            </label>
          </div>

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
              <Button
                theme="default"
                variant="outline"
                size="small"
                onClick={() => fileInputRef.current?.click()}
              >
                {t("agentIdentify.uploadIcon")}
              </Button>
              <input
                ref={fileInputRef}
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
              <Button
                theme="default"
                variant="outline"
                size="small"
                tag="button"
                disabled={!icon}
                onClick={() => onChange(null)}
                data-testid="agent-identify-icon-reset"
              >
                {t("agentIdentify.iconReset")}
              </Button>
            </div>
            <Button theme="primary" onClick={closeDialog} data-testid="agent-identify-icon-done">
              {t("agentIdentify.iconDone")}
            </Button>
          </div>
        </div>
      </Dialog>
    </>
  );
}
