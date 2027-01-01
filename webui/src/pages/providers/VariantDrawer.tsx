import { useQueryClient } from "@tanstack/react-query";
import { useState } from "react";

import type { Credential, ProviderModel } from "@/api/types";
import { Button, Checkbox, Input, Select } from "tdesign-react";
import { Drawer } from "@/components/td/Drawer";
import { Field } from "@/components/td/Field";
import { ErrorText } from "@/components/ui/primitives";
import { useI18n } from "@/i18n";
import { api } from "@/lib/api";

/** VariantDrawer 只编辑单条凭据变体：凭据、上游地址与启停；模型级字段在模型组抽屉里改。 */
export function VariantDrawer({
  model,
  credentials,
  noCredentialAvailable = true,
  onClose,
}: {
  model: ProviderModel;
  credentials: Credential[];
  noCredentialAvailable?: boolean;
  onClose: () => void;
}) {
  const { t } = useI18n();
  const client = useQueryClient();
  const [credentialID, setCredentialID] = useState(model.credential_id);
  const [url, setUrl] = useState(model.url);
  const [enabled, setEnabled] = useState(model.enabled);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const currentInList = credentials.some((c) => c.id === model.credential_id);
  const customPassthrough = (model.protocol_types ?? []).includes("custom-passthrough");

  async function submit() {
    setError("");
    setBusy(true);
    try {
      await api("/admin/provider-models/" + model.id, {
        method: "PUT",
        body: JSON.stringify({ credential_id: credentialID, url, enabled }),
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
      title={t("model.variantEdit")}
      onClose={onClose}
      footer={
        <>
          <Button theme="default" variant="outline" onClick={onClose}>{t("common.cancel")}</Button>
          <Button theme="primary" onClick={() => void submit()} disabled={busy} tag="button">{t("common.save")}</Button>
        </>
      }
    >
      <div className="space-y-3">
        <Field label={t("model.credential")}>
          <div data-testid="variant-credential">
            <Select
              value={String(credentialID)}
              popupProps={{ destroyOnClose: true }}
              onChange={(value) => setCredentialID(Number(value))}
              options={[
                ...(model.credential_id === 0 || noCredentialAvailable
                  ? [{ value: "0", label: t("provider.noCredential") }]
                  : []),
                ...credentials.map((c) => ({ value: String(c.id), label: c.name })),
                ...(model.credential_id > 0 && !currentInList
                  ? [{ value: String(model.credential_id), label: "#" + model.credential_id }]
                  : []),
              ]}
            />
          </div>
        </Field>
        <Field label={t("model.url")} hint={customPassthrough ? t("provider.customBaseUrlHint") : undefined}>
          <div data-testid="variant-url">
            <Input value={url} onChange={(value) => setUrl(value)} />
          </div>
        </Field>
        <div className="flex items-center gap-2 text-sm" data-testid="variant-enabled">
          <Checkbox
            checked={enabled}
            onChange={(checked) => setEnabled(checked)}
            label={t("common.enabled")}
          />
        </div>
        {error ? <ErrorText>{error}</ErrorText> : null}
      </div>
    </Drawer>
  );
}
