import type { ReactNode } from "react";

export interface FieldProps {
  label: string;
  hint?: string;
  error?: string;
  hintId?: string;
  children: ReactNode;
}

// Field 用于单个非 Checkbox 控件：沿用隐式 <label> 包裹，使 label 关联到 TDesign 控件内部的 input/textarea。
// 禁止把 Checkbox（自身渲染 <label>）或含多个输入控件的复合行传进来（后者用 GroupField）。
export function Field({ label, hint, error, hintId, children }: FieldProps) {
  return (
    <label className="block">
      <span className="mb-1.5 block text-[13px] font-medium text-slate-700">{label}</span>
      {children}
      {error ? <span className="mt-1 block text-xs text-red-600 dark:text-red-400">{error}</span> : null}
      {hint && !error ? (
        <span id={hintId} className="mt-1.5 block text-xs leading-relaxed text-slate-500">
          {hint}
        </span>
      ) : null}
    </label>
  );
}

export function GroupField({ label, hint, error, hintId, children }: FieldProps) {
  return (
    <div role="group" aria-label={label} className="block">
      <span className="mb-1.5 block text-[13px] font-medium text-slate-700">{label}</span>
      {children}
      {error ? <span className="mt-1 block text-xs text-red-600 dark:text-red-400">{error}</span> : null}
      {hint && !error ? (
        <span id={hintId} className="mt-1.5 block text-xs leading-relaxed text-slate-500">
          {hint}
        </span>
      ) : null}
    </div>
  );
}
