import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { AutoComplete, Button, DatePicker, Input, Table, type TableProps } from "tdesign-react";

import type { CurrencyRate, CurrencyRateInput } from "@/api/types";
import { ConfirmDialog } from "@/components/td/ConfirmDialog";
import { Drawer } from "@/components/td/Drawer";
import { Field } from "@/components/td/Field";
import { fromPickerValue, toPickerText } from "@/components/td/dateValue";
import { QueryError } from "@/components/ui/QueryError";
import { useToast } from "@/components/ui/Toast";
import { EmptyState, ErrorText, PageHeader, Spinner } from "@/components/ui/primitives";
import { useI18n } from "@/i18n";
import { api } from "@/lib/api";
import { formatDateTime, toLocalInput } from "@/lib/format";
import { inputToMicros, microsToInput } from "@/lib/micros";

// 汇率以 rate_micros 的 1e-6 定点比率存储与编辑，与金额的纳元刻度（1e-9）不同。
// CURRENCIES 是常见 ISO 4217 币种，建议只是便利；两边都允许手输（服务端只校验三位大写）。
const CURRENCIES = ["CNY", "USD", "HKD", "EUR", "GBP", "JPY", "SGD", "AUD", "CAD", "KRW"];

/** CurrencyRatePage 维护「1 单位 from = rate 单位 to」的汇率快照，按币种对成对追加。 */
export function CurrencyRatePage() {
  const { t } = useI18n();
  const toast = useToast();
  const client = useQueryClient();
  const [from, setFrom] = useState("USD");
  const [to, setTo] = useState("CNY");
  const [adding, setAdding] = useState(false);
  const [deleting, setDeleting] = useState<CurrencyRate | null>(null);
  const [busy, setBusy] = useState(false);

  const query = useQuery({
    queryKey: ["currency-rates", from, to],
    queryFn: () =>
      api<{ from_currency: string; to_currency: string; rates: CurrencyRate[] }>(
        "/admin/currency-rates?from=" + encodeURIComponent(from) + "&to=" + encodeURIComponent(to),
      ),
    // 币种必须是三位大写才查得动；输入过程中不发请求。
    enabled: /^[A-Z]{3}$/.test(from) && /^[A-Z]{3}$/.test(to),
  });

  const rates = query.data?.rates ?? [];
  const sameCurrency = from === to;
  const columns: TableProps<CurrencyRate>["columns"] = [
    {
      colKey: "pair",
      title: t("rates.pair"),
      cell: ({ row }) => (
        <span className="font-mono text-xs">
          {row.from_currency} → {row.to_currency}
        </span>
      ),
    },
    {
      colKey: "rate",
      title: t("rates.rate"),
      cell: ({ row }) => (
        <span className="font-medium" data-testid="rate-value">
          {microsToInput(row.rate_micros)}
        </span>
      ),
    },
    {
      colKey: "effectiveAt",
      title: t("rates.effectiveAt"),
      cell: ({ row }) => (
        <span className="text-xs text-slate-600">{formatDateTime(row.effective_at)}</span>
      ),
    },
    {
      colKey: "actions",
      title: t("common.actions"),
      align: "right",
      cell: ({ row }) => (
        <Button
          theme="danger"
          variant="text"
          disabled={busy}
          tag="button"
          onClick={() => setDeleting(row)}
        >
          {t("common.delete")}
        </Button>
      ),
    },
  ];

  async function remove(rate: CurrencyRate) {
    setBusy(true);
    try {
      await api("/admin/currency-rates/" + rate.id, { method: "DELETE" });
      await client.invalidateQueries({ queryKey: ["currency-rates", from, to] });
      toast(t("common.saved"), "success");
    } catch (err) {
      toast(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
      setDeleting(null);
    }
  }

  return (
    <section>
      <PageHeader
        title={t("rates.title")}
        actions={
          <Button onClick={() => setAdding(true)} disabled={sameCurrency} tag="button">
            {t("rates.new")}
          </Button>
        }
      />

      <p className="mb-3 text-xs text-slate-500">{t("rates.hint")}</p>

      <div className="mb-4 flex flex-wrap items-end gap-2">
        <div className="w-32">
          <Field label={t("rates.from")}>
            <div data-testid="rate-from">
              <AutoComplete
                value={from}
                options={CURRENCIES}
                popupProps={{ destroyOnClose: true }}
                onChange={(value) => setFrom(String(value).trim().toUpperCase())}
              />
            </div>
          </Field>
        </div>
        <span className="pb-2 text-slate-500">→</span>
        <div className="w-32">
          <Field label={t("rates.to")}>
            <div data-testid="rate-to">
              <AutoComplete
                value={to}
                options={CURRENCIES}
                popupProps={{ destroyOnClose: true }}
                onChange={(value) => setTo(String(value).trim().toUpperCase())}
              />
            </div>
          </Field>
        </div>
      </div>

      {sameCurrency ? (
        <p className="text-sm text-amber-700">{t("rates.sameCurrency")}</p>
      ) : query.isError ? (
        <QueryError error={query.error} onRetry={() => void query.refetch()} />
      ) : query.isLoading ? (
        <Spinner label={t("common.loading")} />
      ) : rates.length === 0 ? (
        <EmptyState title={t("rates.empty")} description={t("rates.emptyHint")} />
      ) : (
        <div
          className="aigate-table overflow-hidden rounded-2xl border border-line bg-surface shadow-card"
          data-testid="rate-list"
        >
          <Table columns={columns} data={rates} rowKey="id" />
        </div>
      )}

      {adding ? (
        <RateDrawer
          from={from}
          to={to}
          onClose={() => setAdding(false)}
          onCreated={() => {
            setAdding(false);
            void client.invalidateQueries({ queryKey: ["currency-rates", from, to] });
          }}
        />
      ) : null}

      <ConfirmDialog
        open={deleting !== null}
        title={t("common.delete")}
        description={deleting ? deleting.from_currency + " → " + deleting.to_currency : undefined}
        danger
        busy={busy}
        onCancel={() => setDeleting(null)}
        onConfirm={() => deleting && void remove(deleting)}
      />
    </section>
  );
}

function RateDrawer({
  from,
  to,
  onClose,
  onCreated,
}: {
  from: string;
  to: string;
  onClose: () => void;
  onCreated: () => void;
}) {
  const { t } = useI18n();
  const toast = useToast();
  const [rate, setRate] = useState("");
  const [effectiveAt, setEffectiveAt] = useState(() => toLocalInput(new Date()));
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);

  async function submit() {
    setError("");
    const micros = inputToMicros(rate);
    // 服务端只接受 1e-6 … 1000（rate_micros 上限 1e9），这里提前给出同样的约束。
    if (micros === null || micros <= 0 || micros > 1_000_000_000) {
      setError(t("rates.invalidRate"));
      return;
    }
    const when = effectiveAt ? new Date(effectiveAt) : null;
    if (!when || Number.isNaN(when.getTime())) {
      setError(t("rates.effectiveRequired"));
      return;
    }
    setBusy(true);
    try {
      const body: CurrencyRateInput = {
        from_currency: from,
        to_currency: to,
        effective_at: when.toISOString(),
        rate_micros: micros,
      };
      await api("/admin/currency-rates", { method: "POST", body: JSON.stringify(body) });
      toast(t("common.saved"), "success");
      onCreated();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <Drawer
      open
      title={t("rates.new")}
      onClose={onClose}
      footer={
        <>
          <Button theme="default" variant="outline" onClick={onClose}>{t("common.cancel")}</Button>
          <Button onClick={() => void submit()} disabled={busy} tag="button">{t("common.save")}</Button>
        </>
      }
    >
      <div className="space-y-3">
        <p className="text-xs text-slate-500">{t("rates.formHint", { from, to })}</p>
        <Field label={t("rates.rate")} hint={t("rates.rateHint", { from, to })}>
          <div data-testid="rate-input">
            <Input value={rate} onChange={(value) => setRate(value)} placeholder="7.1" />
          </div>
        </Field>
        <Field label={t("rates.effectiveAt")}>
          <DatePicker
            enableTimePicker
            allowInput
            needConfirm={false}
            clearable
            format="YYYY-MM-DD HH:mm"
            value={toPickerText("datetime-local", effectiveAt)}
            onChange={(value) => setEffectiveAt(fromPickerValue("datetime-local", value))}
          />
        </Field>
        {error ? <ErrorText>{error}</ErrorText> : null}
      </div>
    </Drawer>
  );
}
