import { useState, type FormEvent } from "react";

import { Button, Field, Input, PageHeader } from "@/components/ui/primitives";
import { useToast } from "@/components/ui/Toast";
import { useI18n } from "@/i18n";
import { api } from "@/lib/api";
import { useAuth } from "@/lib/auth";

/** MyProfilePage 展示当前登录身份，并允许用户修改自己的密码。 */
export function MyProfilePage() {
  const { t } = useI18n();
  const user = useAuth();
  const toast = useToast();
  const [currentPassword, setCurrentPassword] = useState("");
  const [newPassword, setNewPassword] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);

  async function onSubmit(event: FormEvent) {
    event.preventDefault();
    setError("");
    setBusy(true);
    try {
      await api("/api/user/password", {
        method: "PUT",
        body: JSON.stringify({ current_password: currentPassword, new_password: newPassword }),
      });
      setCurrentPassword("");
      setNewPassword("");
      toast(t("profile.changed"), "success");
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <section className="space-y-4">
      <PageHeader title={t("nav.myProfile")} />

      <div className="rounded-2xl border border-line bg-surface p-5 shadow-card">
        <h2 className="mb-3 text-sm font-medium text-slate-700">{t("profile.account")}</h2>
        <dl className="grid gap-2 text-sm sm:grid-cols-2">
          <div>
            <dt className="text-slate-500">{t("profile.username")}</dt>
            <dd className="font-medium text-slate-900">{user.username}</dd>
          </div>
          <div>
            <dt className="text-slate-500">{t("profile.displayName")}</dt>
            <dd className="font-medium text-slate-900">{user.display_name || "—"}</dd>
          </div>
          <div>
            <dt className="text-slate-500">{t("profile.email")}</dt>
            <dd className="font-medium text-slate-900">{user.email || "—"}</dd>
          </div>
        </dl>
      </div>

      <form
        className="max-w-md space-y-3 rounded-2xl border border-line bg-surface p-5 shadow-card"
        onSubmit={onSubmit}
      >
        <h2 className="text-sm font-medium text-slate-700">{t("profile.passwordTitle")}</h2>
        <Field label={t("profile.currentPassword")}>
          <Input
            type="password"
            autoComplete="current-password"
            value={currentPassword}
            onChange={(e) => setCurrentPassword(e.target.value)}
          />
        </Field>
        <Field label={t("profile.newPassword")} hint={t("profile.passwordHint")}>
          <Input
            type="password"
            autoComplete="new-password"
            value={newPassword}
            onChange={(e) => setNewPassword(e.target.value)}
          />
        </Field>
        {error ? (
          <p role="alert" className="rounded-lg bg-red-50 px-3 py-2 text-sm text-red-600">
            {error}
          </p>
        ) : null}
        <Button type="submit" disabled={busy || currentPassword === "" || newPassword === ""}>
          {t("profile.submit")}
        </Button>
      </form>
    </section>
  );
}
