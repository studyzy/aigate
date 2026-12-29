import type { ReactNode } from "react";

type IconProps = { className?: string };

const DEFAULT_SIZE = "h-[18px] w-[18px] shrink-0";

function Icon({
  children,
  className = DEFAULT_SIZE,
}: {
  children: ReactNode;
  className?: string;
}) {
  return (
    <svg
      viewBox="0 0 20 20"
      aria-hidden="true"
      fill="none"
      stroke="currentColor"
      strokeWidth="1.6"
      strokeLinecap="round"
      strokeLinejoin="round"
      className={className}
    >
      {children}
    </svg>
  );
}

export function PlusIcon({ className }: IconProps) {
  return (
    <Icon className={className}>
      <path d="M10 4.2v11.6M4.2 10h11.6" />
    </Icon>
  );
}

export function SessionsIcon({ className }: IconProps) {
  return (
    <Icon className={className}>
      <path d="M8 5.5h8M8 10h8M8 14.5h8" />
      <circle cx="4" cy="5.5" r="1" fill="currentColor" stroke="none" />
      <circle cx="4" cy="10" r="1" fill="currentColor" stroke="none" />
      <circle cx="4" cy="14.5" r="1" fill="currentColor" stroke="none" />
    </Icon>
  );
}

export function SettingsIcon({ className }: IconProps) {
  return (
    <Icon className={className}>
      <path d="M3.2 5.5h6.6M13.8 5.5h3M3.2 10h2.4M9.8 10h7" />
      <path d="M3.2 14.5h8.6M13.8 14.5h3" />
      <circle cx="11.8" cy="5.5" r="2" />
      <circle cx="7.7" cy="10" r="2" />
      <circle cx="13.8" cy="14.5" r="2" />
    </Icon>
  );
}

export function HelpIcon({ className }: IconProps) {
  return (
    <Icon className={className}>
      <circle cx="10" cy="10" r="7.2" />
      <path d="M7.9 7.7a2.3 2.3 0 114 1.4c-.7.6-1.9 1.1-1.9 2.3" />
      <path d="M10 13.9h.01" />
    </Icon>
  );
}

export function SendIcon({ className }: IconProps) {
  return (
    <Icon className={className}>
      <path d="M17.4 2.8 2.8 8.1l5.4 2.6 2.6 5.4 6.6-13.3z" />
      <path d="M8.2 10.7 17.4 2.8" />
    </Icon>
  );
}

export function StopIcon({ className }: IconProps) {
  return (
    <Icon className={className}>
      <rect x="6" y="6" width="8" height="8" rx="1.4" fill="currentColor" stroke="none" />
    </Icon>
  );
}

export function MinimizeIcon({ className }: IconProps) {
  return (
    <Icon className={className}>
      <path d="M4.5 10h11" />
    </Icon>
  );
}

export function FullscreenIcon({ restore, className }: IconProps & { restore: boolean }) {
  return (
    <Icon className={className}>
      {restore ? (
        <>
          <path d="M8 3v5H3M12 3v5h5M8 17v-5H3M12 17v-5h5" />
        </>
      ) : (
        <>
          <path d="M7.5 3H3v4.5M12.5 3H17v4.5M7.5 17H3v-4.5M12.5 17H17v-4.5" />
        </>
      )}
    </Icon>
  );
}

export function ChevronDownIcon({ className }: IconProps) {
  return (
    <Icon className={className ?? "h-4 w-4 shrink-0"}>
      <path d="M5.5 8l4.5 4.5L14.5 8" />
    </Icon>
  );
}

export function ArrowDownIcon({ className }: IconProps) {
  return (
    <Icon className={className ?? "h-4 w-4 shrink-0"}>
      <path d="M10 4.5v11M5.5 11L10 15.5 14.5 11" />
    </Icon>
  );
}

export function CheckIcon({ className }: IconProps) {
  return (
    <Icon className={className ?? "h-3.5 w-3.5 shrink-0"}>
      <path d="M4.5 10.4l3.3 3.2 7.7-7.6" />
    </Icon>
  );
}

export function XIcon({ className }: IconProps) {
  return (
    <Icon className={className ?? "h-3.5 w-3.5 shrink-0"}>
      <path d="M5.5 5.5l9 9M14.5 5.5l-9 9" />
    </Icon>
  );
}

export function AlertIcon({ className }: IconProps) {
  return (
    <Icon className={className ?? "h-3.5 w-3.5 shrink-0"}>
      <path d="M10 3.2 17.3 16H2.7L10 3.2z" />
      <path d="M10 8v3.6M10 13.9h.01" />
    </Icon>
  );
}

export function ClockIcon({ className }: IconProps) {
  return (
    <Icon className={className ?? "h-3.5 w-3.5 shrink-0"}>
      <circle cx="10" cy="10" r="7" />
      <path d="M10 6v4.2l2.6 1.6" />
    </Icon>
  );
}

export function BanIcon({ className }: IconProps) {
  return (
    <Icon className={className ?? "h-3.5 w-3.5 shrink-0"}>
      <circle cx="10" cy="10" r="7" />
      <path d="M5.1 5.1l9.8 9.8" />
    </Icon>
  );
}

export function InfoIcon({ className }: IconProps) {
  return (
    <Icon className={className ?? "h-3.5 w-3.5 shrink-0"}>
      <circle cx="10" cy="10" r="7" />
      <path d="M10 9v4.2M10 6.3h.01" />
    </Icon>
  );
}

export function PencilIcon({ className }: IconProps) {
  return (
    <Icon className={className ?? "h-4 w-4 shrink-0"}>
      <path d="M13.6 3.8l2.6 2.6L7.2 15.4l-3.4.8.8-3.4L13.6 3.8z" />
      <path d="M12.2 5.2l2.6 2.6" />
    </Icon>
  );
}

export function TrashIcon({ className }: IconProps) {
  return (
    <Icon className={className ?? "h-4 w-4 shrink-0"}>
      <path d="M4.5 6.5h11M8 6.5V4.2h4v2.3M6 6.5l.8 9.3h6.4l.8-9.3M8.8 9.2v4.2M11.2 9.2v4.2" />
    </Icon>
  );
}

export function RefreshIcon({ className }: IconProps) {
  return (
    <Icon className={className ?? "h-4 w-4 shrink-0"}>
      <path d="M16.5 10a6.5 6.5 0 1 1-1.9-4.6" />
      <path d="M16.5 3.5v3.6h-3.6" />
    </Icon>
  );
}

export function ExternalLinkIcon({ className }: IconProps) {
  return (
    <Icon className={className ?? "h-4 w-4 shrink-0"}>
      <path d="M11.5 4H16v4.5M16 4l-7 7" />
      <path d="M9 5.5H5.8A1.8 1.8 0 0 0 4 7.3v6.9A1.8 1.8 0 0 0 5.8 16h6.9a1.8 1.8 0 0 0 1.8-1.8V11" />
    </Icon>
  );
}
