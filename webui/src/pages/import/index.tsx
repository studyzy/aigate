import { useMemo, useRef, useState } from "react";
import { Button, Table, type TableProps } from "tdesign-react";

import type { ImportResult } from "@/api/types";
import { Card, EmptyState, PageHeader } from "@/components/ui/primitives";
import { useI18n } from "@/i18n";
import { api } from "@/lib/api";

interface ImportFile {
  user_groups?: unknown[];
  users?: unknown[];
  credentials?: unknown[];
  provider_models?: unknown[];
  service_models?: unknown[];
  targets?: unknown[];
  keys?: unknown[];
}

type Detail = ImportResult["details"][number];

export function ImportPage() {
  const { t } = useI18n();
  const [file, setFile] = useState<ImportFile | null>(null);
  const [fileName, setFileName] = useState("");
  const [error, setError] = useState("");
  const [result, setResult] = useState<ImportResult | null>(null);
  const [busy, setBusy] = useState(false);
  const fileInputRef = useRef<HTMLInputElement>(null);

  async function onPick(selected: File | null) {
    setResult(null);
    setError("");
    if (!selected) {
      setFile(null);
      return;
    }
    setFileName(selected.name);
    try {
      setFile(JSON.parse(await selected.text()) as ImportFile);
    } catch {
      setFile(null);
      setError(t("common.required"));
    }
  }

  async function run() {
    if (!file) return;
    setBusy(true);
    try {
      setResult(await api<ImportResult>("/admin/import", { method: "POST", body: JSON.stringify({ ...file, dry_run: false }) }));
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }

  const columns: TableProps<Detail>["columns"] = [
    { colKey: "kind", title: t("import.title"), cell: ({ row }) => row.kind },
    { colKey: "ref", title: t("webhook.name"), cell: ({ row }) => row.ref },
    { colKey: "action", title: t("common.actions"), cell: ({ row }) => row.action },
    { colKey: "message", title: t("webhook.deliveryError"), cell: ({ row }) => row.message ?? "—" },
  ];

  const rows = useMemo(
    () => (result?.details ?? []).map((d) => ({ ...d, __rowKey: d.kind + d.ref })),
    [result],
  );
  const emptyNode = <EmptyState title={t("common.empty")} />;

  return (
    <section className="max-w-4xl">
      <PageHeader title={t("import.title")} />
      <p className="mb-3 text-sm text-slate-600">{t("import.hint")}</p>

      <div className="rounded-2xl border border-line bg-surface p-5 shadow-card">
        <div className="flex flex-wrap items-center gap-3">
          <input
            ref={fileInputRef}
            type="file"
            accept="application/json,.json"
            className="hidden"
            onChange={(e) => onPick(e.target.files?.[0] ?? null)}
          />
          <Button theme="default" variant="outline" onClick={() => fileInputRef.current?.click()}>
            {t("import.select")}
          </Button>
          {fileName ? <span className="text-sm text-slate-600">{fileName}</span> : null}
        </div>
        {error ? <p className="mt-2 text-sm text-red-600 dark:text-red-400">{error}</p> : null}

        {/* 五段 payload：处理顺序 groups → users → credentials → provider_models → service_models → targets → keys。 */}
        {file ? (
          <div className="mt-4 border-t border-line pt-4">
            <h2 className="mb-2 text-sm font-medium text-slate-700">{t("import.preview")}</h2>
            <div className="grid grid-cols-2 gap-3 md:grid-cols-4">
              <Card title={t("nav.groups")} value={String(file.user_groups?.length ?? 0)} />
              <Card title={t("nav.users")} value={String(file.users?.length ?? 0)} />
              <Card title={t("import.segment.credentials")} value={String(file.credentials?.length ?? 0)} />
              <Card
                title={t("import.segment.providerModels")}
                value={String(file.provider_models?.length ?? 0)}
              />
              <Card
                title={t("import.segment.serviceModels")}
                value={String(file.service_models?.length ?? 0)}
              />
              <Card title={t("import.segment.targets")} value={String(file.targets?.length ?? 0)} />
              <Card title={t("nav.keys")} value={String(file.keys?.length ?? 0)} />
            </div>
          </div>
        ) : null}

        <div className="mt-4 flex flex-wrap items-center justify-end gap-3 border-t border-line pt-4">
          <Button
            data-testid="import-run"
            onClick={run}
            disabled={!file || busy}
            tag="button"
            theme={file && !busy ? "primary" : "default"}
            variant={file && !busy ? "base" : "outline"}
            className="disabled:cursor-not-allowed"
          >
            {t("import.run")}
          </Button>
        </div>
      </div>

      {result ? (
        <div className="mt-6 space-y-3">
          <p className="text-sm font-medium text-slate-700">
            {t("import.summary", {
              created: result.summary.created,
              skipped: result.summary.skipped,
              errors: result.summary.errors,
            })}
          </p>
          {rows.length === 0 ? (
            emptyNode
          ) : (
            <div className="aigate-table overflow-hidden rounded-2xl border border-line bg-surface shadow-card">
              <Table columns={columns} data={rows} rowKey="__rowKey" />
            </div>
          )}
        </div>
      ) : null}
    </section>
  );
}
