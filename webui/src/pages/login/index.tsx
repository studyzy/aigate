import { useState, type FormEvent } from "react";
import { useNavigate } from "react-router-dom";

import { Brand } from "@/components/Brand";
import { LangSwitch } from "@/components/LangSwitch";
import { ThemeSwitch } from "@/components/ThemeSwitch";
import { useI18n } from "@/i18n";
import { api } from "@/lib/api";
import { clearToken, setToken } from "@/lib/session";

export function LoginPage() {
  const { t } = useI18n();
  const navigate = useNavigate();
  const [token, setValue] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);

  async function onSubmit(e: FormEvent) {
    e.preventDefault();
    setError("");
    setBusy(true);
    // 先用候选 token 打一次只读接口校验，失败即丢弃。
    setToken(token.trim());
    try {
      await api("/admin/settings");
      navigate("/", { replace: true });
    } catch (err) {
      clearToken();
      setError(err instanceof Error && err.message !== "unauthorized" ? err.message : t("login.invalid"));
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="flex min-h-full flex-col lg:flex-row">
      <div className="absolute right-4 top-4 z-20 flex items-center gap-4">
        <LangSwitch />
        <ThemeSwitch />
      </div>
      <section className="relative hidden overflow-hidden bg-slate-950 p-10 text-white lg:flex lg:w-[46%] lg:flex-col lg:justify-between">
        <div
          aria-hidden="true"
          className="pointer-events-none absolute inset-0"
          style={{
            background:
              "radial-gradient(720px 420px at 15% 10%, rgba(37,99,235,0.45), transparent 62%), " +
              "radial-gradient(640px 480px at 90% 90%, rgba(14,165,233,0.32), transparent 60%), " +
              "linear-gradient(150deg, #0b1220 0%, #0f1e3d 55%, #102a56 100%)",
          }}
        />
        <div
          aria-hidden="true"
          className="pointer-events-none absolute inset-0 opacity-[0.18]"
          style={{
            backgroundImage:
              "linear-gradient(to right, rgba(148,163,184,0.25) 1px, transparent 1px), " +
              "linear-gradient(to bottom, rgba(148,163,184,0.25) 1px, transparent 1px)",
            backgroundSize: "48px 48px",
            maskImage: "radial-gradient(ellipse at 50% 35%, black 35%, transparent 78%)",
            WebkitMaskImage: "radial-gradient(ellipse at 50% 35%, black 35%, transparent 78%)",
          }}
        />
        <div className="relative">
          <Brand name={t("app.name")} subtitle={t("app.subtitle")} size="lg" inverted />
        </div>
        <div className="relative max-w-md">
          <h1 className="text-3xl font-semibold leading-tight tracking-tight">{t("login.heroTitle")}</h1>
          <p className="mt-4 text-[15px] leading-relaxed text-blue-100/80">{t("login.heroSubtitle")}</p>
          <ul className="mt-8 space-y-3 text-sm text-blue-50/90">
            {[t("login.featureRouting"), t("login.featureQuota"), t("login.featureObservability")].map((item) => (
              <li key={item} className="flex items-center gap-3">
                <span className="flex h-5 w-5 shrink-0 items-center justify-center rounded-full bg-blue-500/25 text-blue-200 ring-1 ring-blue-400/30">
                  <svg viewBox="0 0 16 16" aria-hidden="true" className="h-3 w-3" fill="none" stroke="currentColor" strokeWidth="2">
                    <path d="M3.4 8.4 6.4 11.4 12.6 4.8" strokeLinecap="round" strokeLinejoin="round" />
                  </svg>
                </span>
                {item}
              </li>
            ))}
          </ul>
        </div>
        <p className="relative text-xs text-blue-200/80">{t("login.selfHosted")}</p>
      </section>

      <section className="relative flex flex-1 items-center justify-center p-6 sm:p-10">
        <form
          className="w-full max-w-sm rounded-2xl border border-line bg-surface p-7 shadow-card"
          onSubmit={onSubmit}
        >
          <div className="mb-6 lg:hidden">
            <Brand name={t("app.name")} subtitle={t("app.subtitle")} size="lg" />
          </div>
          <h1 className="text-xl font-semibold tracking-tight text-slate-900">{t("login.title")}</h1>
          <p className="mt-1.5 text-sm leading-relaxed text-slate-500">{t("login.hint")}</p>
          <label className="mt-6 block text-[13px] font-medium text-slate-700" htmlFor="token">
            {t("login.token")}
          </label>
          <input
            id="token"
            type="password"
            autoComplete="off"
            autoFocus
            className="mt-1.5 h-10 w-full rounded-lg border border-line bg-surface px-3 text-sm text-slate-900 shadow-sm outline-none transition-colors hover:border-line-strong focus-visible:border-blue-500 focus-visible:ring-2 focus-visible:ring-blue-500/20"
            value={token}
            onChange={(e) => setValue(e.target.value)}
          />
          {error ? (
            <p className="mt-2 rounded-lg bg-red-50 px-3 py-2 text-sm text-red-600" role="alert">
              {error}
            </p>
          ) : null}
          <button
            type="submit"
            disabled={busy || token.trim() === ""}
            className="mt-6 w-full rounded-lg bg-blue-600 px-3 py-2.5 text-sm font-medium text-[rgb(var(--c-on-accent))] shadow-sm transition-colors hover:bg-blue-700 focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-blue-500 disabled:cursor-not-allowed disabled:opacity-50"
          >
            {t("login.submit")}
          </button>
        </form>
      </section>
    </div>
  );
}
