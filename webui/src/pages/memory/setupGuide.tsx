import type { ReactNode } from "react";

import { useI18n } from "@/i18n";
import type { MessageKey } from "@/i18n/en";

const REPO_URL = "https://github.com/TencentCloud/TencentDB-Agent-Memory";

const MEMORY_CONFIG_EXAMPLE = `integrations:
  memory:
    type: core
    config:
      endpoint: http://127.0.0.1:8420
      credential_id: 7
      service_id: aigate
      cache_ttl_seconds: 300
      timeout_ms: 800
      char_budget: 6000
      inject: true
      extract: true`;

const START_FLAGS_EXAMPLE = "aigate -config /etc/aigate/aigate.yaml";

type GuideItem = { label: string; descriptionKey: MessageKey };

const CORE_ENV_ITEMS: GuideItem[] = [
  { label: "TDAI_GATEWAY_HOST / TDAI_GATEWAY_PORT", descriptionKey: "memory.guide.coreHostDesc" },
  { label: "TDAI_GATEWAY_API_KEY", descriptionKey: "memory.guide.coreApiKeyDesc" },
  { label: "TDAI_SKILL_ENABLED", descriptionKey: "memory.guide.coreSkillDesc" },
  { label: "V3_STRICT_ISOLATION", descriptionKey: "memory.guide.coreStrictDesc" },
  {
    label: "TDAI_LLM_API_KEY / TDAI_LLM_BASE_URL / TDAI_LLM_MODEL",
    descriptionKey: "memory.guide.coreLlmDesc",
  },
];

const AIGATE_CONFIG_ITEMS: GuideItem[] = [
  { label: "endpoint", descriptionKey: "memory.guide.aigateEndpoint" },
  { label: "credential_id", descriptionKey: "memory.guide.aigateCredentialId" },
  { label: "service_id", descriptionKey: "memory.guide.aigateService" },
  {
    label: "cache_ttl_seconds / timeout_ms / char_budget / inject / extract",
    descriptionKey: "memory.guide.aigateOptional",
  },
];

const BINDING_FIELDS: { labelKey: MessageKey; hintKey: MessageKey }[] = [
  { labelKey: "memory.apiKey", hintKey: "memory.apiKeyHint" },
  { labelKey: "memory.memoryUserId", hintKey: "memory.memoryUserIdHint" },
  { labelKey: "memory.teamId", hintKey: "memory.teamIdHint" },
  { labelKey: "memory.agentId", hintKey: "memory.agentIdHint" },
  { labelKey: "memory.taskId", hintKey: "memory.taskIdHint" },
  { labelKey: "common.enabled", hintKey: "memory.enabledHint" },
];

function GuideStep({ number, title, children }: { number: number; title: string; children: ReactNode }) {
  return (
    <section className="rounded-2xl border border-line bg-surface p-5 shadow-card">
      <div className="flex items-start gap-3">
        <span
          aria-hidden="true"
          className="flex h-6 w-6 shrink-0 items-center justify-center rounded-full bg-blue-50 text-xs font-semibold text-blue-700 ring-1 ring-blue-100 dark:bg-blue-500/10 dark:text-blue-300 dark:ring-blue-500/20"
        >
          {number}
        </span>
        <div className="min-w-0 flex-1">
          <h2 className="text-base font-semibold tracking-tight text-slate-900">{title}</h2>
          <div className="mt-2 space-y-3 text-sm leading-relaxed text-slate-600 dark:text-slate-300">
            {children}
          </div>
        </div>
      </div>
    </section>
  );
}

function GuideCodeList({ items }: { items: GuideItem[] }) {
  const { t } = useI18n();
  return (
    <ul className="space-y-1.5 text-xs leading-relaxed text-slate-600 dark:text-slate-300">
      {items.map((item) => (
        <li key={item.label}>
          <code className="break-all rounded bg-surface-muted px-1 py-0.5 font-mono text-[11px] font-medium text-slate-800 dark:text-slate-200">
            {item.label}
          </code>
          <span className="ml-2">{t(item.descriptionKey)}</span>
        </li>
      ))}
    </ul>
  );
}

export function MemorySetupGuide() {
  const { t } = useI18n();
  const codeBlockClass =
    "overflow-x-auto whitespace-pre rounded-xl border border-line bg-surface-muted/40 p-3 font-mono text-xs leading-relaxed text-slate-700 dark:text-slate-200";

  return (
    <div data-testid="memory-setup-guide" className="space-y-4">
      <div className="rounded-2xl border border-line bg-surface p-5 shadow-card">
        <h2 className="text-base font-semibold tracking-tight text-slate-900">{t("memory.emptyTitle")}</h2>
        <p className="mt-2 max-w-4xl text-sm leading-relaxed text-slate-600 dark:text-slate-300">
          {t("memory.emptyHint")}
        </p>
      </div>

      <GuideStep number={1} title={t("memory.guide.installTitle")}>
        <p>{t("memory.guide.installBody")}</p>
        <a
          href={REPO_URL}
          target="_blank"
          rel="noopener noreferrer"
          className="inline-flex min-h-11 items-center font-medium text-blue-600 hover:underline dark:text-blue-400"
        >
          {t("memory.guide.repoLink")}
        </a>
      </GuideStep>

      <GuideStep number={2} title={t("memory.guide.coreTitle")}>
        <p>{t("memory.guide.coreIntro")}</p>
        <GuideCodeList items={CORE_ENV_ITEMS} />
      </GuideStep>

      <GuideStep number={3} title={t("memory.guide.aigateTitle")}>
        <p>{t("memory.guide.aigateCredential")}</p>
        <p>{t("memory.guide.aigateConfig")}</p>
        <pre className={codeBlockClass}>{MEMORY_CONFIG_EXAMPLE}</pre>
        <GuideCodeList items={AIGATE_CONFIG_ITEMS} />
        <p>{t("memory.guide.aigateStart")}</p>
        <pre className={codeBlockClass}>{START_FLAGS_EXAMPLE}</pre>
        <p>{t("memory.guide.aigatePrivate")}</p>
      </GuideStep>

      <GuideStep number={4} title={t("memory.guide.identitiesTitle")}>
        <p>{t("memory.guide.identitiesBody")}</p>
      </GuideStep>

      <GuideStep number={5} title={t("memory.guide.bindingTitle")}>
        <p>{t("memory.guide.bindingIntro")}</p>
        <dl className="grid gap-x-4 gap-y-2 text-xs sm:grid-cols-[11rem_minmax(0,1fr)]">
          {BINDING_FIELDS.map((field) => (
            <div key={field.labelKey} className="contents">
              <dt className="font-medium text-slate-700 dark:text-slate-200">{t(field.labelKey)}</dt>
              <dd className="leading-relaxed text-slate-500 dark:text-slate-400">{t(field.hintKey)}</dd>
            </div>
          ))}
        </dl>
        <p>{t("memory.guide.bindingRules")}</p>
        <p>{t("memory.guide.bindingDone")}</p>
      </GuideStep>
    </div>
  );
}
