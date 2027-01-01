import { useQueryClient } from "@tanstack/react-query";
import { useState } from "react";

import type { Credential, SecretItem } from "@/api/types";
import { Button, Input } from "tdesign-react";
import { Dialog } from "@/components/td/Dialog";
import { Field } from "@/components/td/Field";
import { ErrorText } from "@/components/ui/primitives";
import { useI18n } from "@/i18n";
import { api } from "@/lib/api";

export function CredentialFormDialog({
  credential,
  onClose,
  onSaved,
}: {
  credential: Credential | null;
  onClose: () => void;
  onSaved?: (credential: Credential) => void;
}) {
  const { t } = useI18n();
  const client = useQueryClient();
  const isEdit = credential !== null;
  const headerIndex = credential?.secrets.findIndex((s) => (s.location || "header") === "header") ?? -1;
  const initialApiKey = credential?.secrets[headerIndex]?.value ?? "";
  const [name, setName] = useState(credential?.name ?? "");
  const [apiKey, setApiKey] = useState(initialApiKey);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);

  async function submit() {
    setError("");
    const trimmedName = name.trim();
    if (trimmedName === "") {
      setError(t("credential.nameRequired"));
      return;
    }
    if (!isEdit && apiKey.trim() === "") {
      setError(t("credential.apiKeyRequired"));
      return;
    }
    let secrets: SecretItem[] | undefined;
    if (!isEdit) {
      secrets = apiKey.trim() === "" ? undefined : [{ key: "api_key", value: apiKey, location: "header" }];
    } else if (apiKey !== initialApiKey && apiKey.trim() !== "") {
      // 编辑时保留全部现有密钥项，只替换首个 header 密钥的值；其余掩码值由后端 preserveMaskedSecrets 还原。
      const existing = credential.secrets;
      secrets =
        headerIndex >= 0
          ? existing.map((s, i) => (i === headerIndex ? { ...s, value: apiKey } : s))
          : [...existing, { key: "api_key", value: apiKey, location: "header" }];
    }
    const body: Record<string, unknown> = { name: trimmedName };
    if (secrets) body.secrets = secrets;
    setBusy(true);
    try {
      const saved = isEdit
        ? await api<Credential>("/admin/credentials/" + credential.id, { method: "PUT", body: JSON.stringify(body) })
        : await api<Credential>("/admin/credentials", {
            method: "POST",
            body: JSON.stringify({ ...body, secrets, enabled: true }),
          });
      await client.invalidateQueries({ queryKey: ["credentials"] });
      onSaved?.(saved);
      onClose();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <Dialog
      open={true}
      onClose={onClose}
      ariaLabel={isEdit ? t("credential.edit") : t("credential.new")}
      title={isEdit ? t("credential.edit") : t("credential.new")}
      width={448}
      closeOnOverlayClick={false}
      closeBtn={false}
      footer={
        <>
          <Button theme="default" variant="outline" onClick={onClose}>{t("common.cancel")}</Button>
          <Button theme="primary" onClick={() => void submit()} disabled={busy} tag="button">
            {isEdit ? t("common.save") : t("common.create")}
          </Button>
        </>
      }
    >
      <div className="mt-1 space-y-3">
        <Field label={t("credential.name")}>
          <div data-testid="credential-name">
            <Input value={name} onChange={(value) => setName(value)} />
          </div>
        </Field>
        <Field label={t("credential.apiKey")}>
          <div data-testid="credential-api-key">
            <Input
              type="password"
              value={apiKey}
              onChange={(value) => setApiKey(value)}
              onFocus={(_value, context) => context.e.currentTarget.select()}
              placeholder={t("credential.apiKeyPlaceholder")}
            />
          </div>
        </Field>
        {isEdit ? <p className="text-xs text-slate-500">{t("credential.apiKeyEditHint")}</p> : null}
        {error ? <ErrorText>{error}</ErrorText> : null}
      </div>
    </Dialog>
  );
}
