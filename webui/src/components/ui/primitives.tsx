import clsx from "clsx";
import type { ReactNode } from "react";
import { Alert, Card as TdCard, Empty, Loading, Tag } from "tdesign-react";

const cardTones = {
  blue: "bg-blue-50 text-blue-700 ring-blue-100 dark:bg-blue-500/10 dark:text-blue-300 dark:ring-blue-500/20",
  emerald: "bg-emerald-50 text-emerald-700 ring-emerald-100 dark:bg-emerald-500/10 dark:text-emerald-400 dark:ring-emerald-500/20",
  amber: "bg-amber-50 text-amber-700 ring-amber-100 dark:bg-amber-500/10 dark:text-amber-400 dark:ring-amber-500/20",
  violet: "bg-violet-50 text-violet-700 ring-violet-100 dark:bg-violet-500/10 dark:text-violet-400 dark:ring-violet-500/20",
  rose: "bg-rose-50 text-rose-700 ring-rose-100 dark:bg-rose-500/10 dark:text-rose-400 dark:ring-rose-500/20",
  slate: "bg-slate-100 text-slate-700 ring-slate-200 dark:bg-slate-500/10 dark:text-slate-300 dark:ring-slate-500/20",
};

export function Card({
  title,
  value,
  hint,
  valueTestId,
  icon,
  tone = "blue",
  className,
}: {
  title: string;
  value: string;
  hint?: string;
  valueTestId?: string;
  icon?: ReactNode;
  tone?: keyof typeof cardTones;
  className?: string;
}) {
  return (
    <TdCard
      className={clsx("h-full min-w-0", className)}
      shadow
      title={<span className="text-xs font-semibold leading-tight tracking-wide text-slate-500">{title}</span>}
      actions={
        icon ? (
          <span className={clsx("flex h-7 w-7 shrink-0 items-center justify-center rounded-lg ring-1", cardTones[tone])}>
            {icon}
          </span>
        ) : undefined
      }
    >
      <div className="break-words text-lg font-semibold tabular-nums tracking-tight text-slate-900 sm:text-xl lg:text-2xl" data-testid={valueTestId}>
        {value}
      </div>
      {hint ? <div className="mt-1.5 text-xs leading-relaxed text-slate-500">{hint}</div> : null}
    </TdCard>
  );
}

const badgeThemes = {
  slate: "default",
  green: "success",
  red: "danger",
  amber: "warning",
} as const;

export function Badge({ tone = "slate", children }: { tone?: "slate" | "green" | "red" | "amber"; children: ReactNode }) {
  return (
    <Tag theme={badgeThemes[tone]} variant="light" shape="round" size="small">
      {children}
    </Tag>
  );
}

export function PageHeader({ title, description, actions }: { title: string; description?: ReactNode; actions?: ReactNode }) {
  return (
    <div className="mb-5 flex flex-wrap items-end justify-between gap-3">
      <div className="min-w-0">
        <h1 className="text-[26px] font-semibold leading-tight tracking-tight text-slate-900">{title}</h1>
        {description ? <p className="mt-1.5 max-w-3xl text-pretty text-sm leading-relaxed text-slate-500">{description}</p> : null}
      </div>
      {actions ? <div className="flex flex-wrap items-center gap-2">{actions}</div> : null}
    </div>
  );
}

export function ErrorText({ children }: { children: ReactNode }) {
  return (
    <div role="alert">
      <Alert theme="error" message={children} className="text-sm" />
    </div>
  );
}

export function Spinner({ label }: { label: string }) {
  return (
    <div role="status" aria-live="polite" className="py-10 text-center text-sm text-slate-500">
      <Loading text={label} />
    </div>
  );
}

export function EmptyState({ title, description, action }: { title: string; description?: string; action?: ReactNode }) {
  return (
    <div className="rounded-2xl border border-dashed border-line-strong bg-surface-muted/40 px-6 py-12">
      <Empty title={title} description={description} action={action ? <>{action}</> : undefined} />
    </div>
  );
}
