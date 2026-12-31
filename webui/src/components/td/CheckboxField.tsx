import type { ReactNode } from "react";
import { Checkbox } from "tdesign-react";

export interface CheckboxFieldProps {
  label: ReactNode;
  checked: boolean;
  onChange: (checked: boolean) => void;
  disabled?: boolean;
  hint?: string;
  error?: string;
  testId?: string;
  className?: string;
  ariaLabel?: string;
}

export function CheckboxField({ label, checked, onChange, disabled, hint, error, testId, className, ariaLabel }: CheckboxFieldProps) {
  return (
    <div className={className ? `block ${className}` : "block"} data-testid={testId} aria-label={ariaLabel}>
      <Checkbox
        checked={checked}
        disabled={disabled}
        onChange={(value) => onChange(value)}
        label={label}
      />
      {error ? <div className="mt-1 text-xs text-red-600 dark:text-red-400">{error}</div> : null}
      {hint && !error ? <div className="mt-1 text-xs leading-relaxed text-slate-500">{hint}</div> : null}
    </div>
  );
}
