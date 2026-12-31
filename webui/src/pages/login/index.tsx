import { useEffect, useState, type FormEvent } from "react";
import { useNavigate, useSearchParams } from "react-router-dom";
import { CheckIcon } from "tdesign-icons-react";
import { Button, Input } from "tdesign-react";

import { Brand } from "@/components/Brand";
import { LangSwitch } from "@/components/LangSwitch";
import { ThemeSwitch } from "@/components/ThemeSwitch";
import { Field } from "@/components/td/Field";
import { useI18n } from "@/i18n";
import { api } from "@/lib/api";
import { homePathForRole, type AuthUser } from "@/lib/auth";
import { clearCSRFToken, clearToken, setCSRFToken, setToken } from "@/lib/session";

type Mode = "password" | "token";

type LoginResponse = {
  user: Pick<AuthUser, "id" | "username" | "email" | "role">;
  csrf_token: string;
};

type MeResponse = AuthUser & { csrf_token?: string };

type AuthProvidersResponse = { oidc?: { enabled?: boolean; display_name?: string } };

export function LoginPage() {
  const { t } = useI18n();
  const navigate = useNavigate();
  const [searchParams, setSearchParams] = useSearchParams();
  const [mode, setMode] = useState<Mode>("password");
  const [account, setAccount] = useState("");
  const [password, setPassword] = useState("");
  const [token, setValue] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  // OIDC 未启用、字段缺失或请求失败时都按关闭处理，密码与 token 登录不受影响。
  const [oidc, setOidc] = useState<{ enabled: boolean; display_name: string } | null>(null);
  // 失败提示只展示一次：挂载时捕获参数，随后清掉查询串，避免刷新后重复提示。
  const [ssoError] = useState(() => searchParams.get("sso_error") === "1");

  useEffect(() => {
    let cancelled = false;
    api<AuthProvidersResponse>("/api/auth/providers")
      .then((res) => {
        if (cancelled) return;
        const enabled = res?.oidc?.enabled === true;
        setOidc(enabled ? { enabled, display_name: res?.oidc?.display_name ?? "" } : null);
      })
      .catch(() => {
        if (!cancelled) setOidc(null);
      });
    return () => {
      cancelled = true;
    };
  }, []);

  useEffect(() => {
    if (!searchParams.has("sso_error")) return;
    setSearchParams({}, { replace: true });
  }, [searchParams, setSearchParams]);

  function switchMode(next: Mode) {
    setMode(next);
    setError("");
  }

  async function onPasswordSubmit(e: FormEvent) {
    e.preventDefault();
    setError("");
    setBusy(true);
    // 邮箱登录走 Cookie 会话；清掉旧 token，避免 Authorization 覆盖 Cookie。
    clearToken();
    clearCSRFToken();
    try {
      const res = await api<LoginResponse>("/api/auth/login", {
        method: "POST",
        body: JSON.stringify({ identifier: account.trim(), password }),
      });
      setCSRFToken(res.csrf_token);
      navigate(homePathForRole(res.user.role), { replace: true });
    } catch (err) {
      setError(
        err instanceof Error && err.message !== "unauthorized"
          ? err.message
          : t("login.invalidCredentials"),
      );
    } finally {
      setBusy(false);
    }
  }

  async function onTokenSubmit(e: FormEvent) {
    e.preventDefault();
    setError("");
    setBusy(true);
    // 先用候选 token 打一次 /api/user/me 校验身份与角色，失败即丢弃。
    // 剔除粘贴带入的零宽字符等非可见 ASCII，避免拼 Authorization 头触发 fetch 非 Latin-1 报错。
    const cleanToken = token.replace(/[^\x21-\x7e]/g, "");
    if (!cleanToken) {
      setBusy(false);
      return;
    }
    setToken(cleanToken);
    try {
      const me = await api<MeResponse>("/api/user/me");
      clearCSRFToken();
      navigate(homePathForRole(me.role), { replace: true });
    } catch (err) {
      clearToken();
      setError(
        err instanceof Error && err.message !== "unauthorized" ? err.message : t("login.invalid"),
      );
    } finally {
      setBusy(false);
    }
  }

  const isToken = mode === "token";
  const canSubmit = isToken
    ? token.trim() !== ""
    : account.trim() !== "" && password !== "";

  return (
    <div className="flex min-h-full flex-col lg:flex-row">
      <div className="absolute right-4 top-4 z-20 flex items-center gap-4">
        <LangSwitch />
        <ThemeSwitch />
      </div>
      <section className="relative hidden overflow-hidden bg-[#0b1220] p-10 lg:flex lg:w-[46%] lg:flex-col lg:justify-between">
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
          <h1 className="text-3xl font-semibold leading-tight tracking-tight text-[#f8fafc]">{t("login.heroTitle")}</h1>
          <p className="mt-4 text-[15px] leading-relaxed text-sky-100/80">{t("login.heroSubtitle")}</p>
          <ul className="mt-8 space-y-3 text-sm text-sky-50/90">
            {[t("login.featureRouting"), t("login.featureQuota"), t("login.featureObservability")].map((item) => (
              <li key={item} className="flex items-center gap-3">
                <span className="flex h-5 w-5 shrink-0 items-center justify-center rounded-full bg-sky-500/25 text-sky-200 ring-1 ring-sky-400/30">
                  <CheckIcon size={12} />
                </span>
                {item}
              </li>
            ))}
          </ul>
        </div>
        <p className="relative text-xs text-sky-200/80">{t("login.selfHosted")}</p>
      </section>

      <section className="relative flex flex-1 items-center justify-center p-6 sm:p-10">
        <form
          className="w-full max-w-sm rounded-2xl border border-line bg-surface p-7 shadow-card"
          onSubmit={isToken ? onTokenSubmit : onPasswordSubmit}
        >
          <div className="mb-6 lg:hidden">
            <Brand name={t("app.name")} subtitle={t("app.subtitle")} size="lg" />
          </div>
          <h1 className="text-xl font-semibold tracking-tight text-slate-900">{t("login.title")}</h1>
          <p className="mt-1.5 text-sm leading-relaxed text-slate-500">
            {isToken ? t("login.tokenHint") : t("login.hint")}
          </p>

          {ssoError ? (
            <p className="mt-4 rounded-lg bg-red-50 px-3 py-2 text-sm text-red-700 dark:bg-red-500/10 dark:text-red-400" role="alert">
              {t("login.ssoFailed")}
            </p>
          ) : null}
          {oidc?.enabled ? (
            <a
              href="/api/auth/oidc/start"
              data-testid="login-oidc"
              className="mt-4 flex w-full items-center justify-center rounded-lg bg-blue-600 px-3 py-2.5 text-center text-sm font-medium text-[rgb(var(--c-on-accent))] shadow-sm transition-colors hover:bg-blue-700 focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-blue-500"
            >
              {oidc.display_name
                ? t("login.ssoWithProvider", { provider: oidc.display_name })
                : t("login.ssoDefault")}
            </a>
          ) : null}

          {isToken ? (
            <div className="mt-6">
              <Field label={t("login.token")}>
                <Input
                  type="password"
                  autocomplete="off"
                  autofocus
                  size="large"
                  value={token}
                  onChange={(value) => setValue(value)}
                />
              </Field>
            </div>
          ) : (
            <>
              <div className="mt-6">
                <Field label={t("login.account")}>
                  <Input
                    autocomplete="username"
                    autofocus
                    size="large"
                    value={account}
                    onChange={(value) => setAccount(value)}
                  />
                </Field>
              </div>
              <div className="mt-4">
                <Field label={t("login.password")}>
                  <Input
                    type="password"
                    autocomplete="current-password"
                    size="large"
                    value={password}
                    onChange={(value) => setPassword(value)}
                  />
                </Field>
              </div>
            </>
          )}

          {error ? (
            <p className="mt-2 rounded-lg bg-red-50 px-3 py-2 text-sm text-red-700 dark:bg-red-500/10 dark:text-red-400" role="alert">
              {error}
            </p>
          ) : null}
          <Button
            type="submit"
            tag="button"
            theme="primary"
            size="large"
            block
            disabled={busy || !canSubmit}
            className="mt-6"
          >
            {t("login.submit")}
          </Button>
          <Button
            type="button"
            theme="default"
            variant="text"
            block
            className="mt-4"
            onClick={() => switchMode(isToken ? "password" : "token")}
          >
            {isToken ? t("login.usePassword") : t("login.useToken")}
          </Button>
        </form>
      </section>
    </div>
  );
}
