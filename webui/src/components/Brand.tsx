import logoMark from "@/assets/logo-mark.svg";

/** Brand 是侧栏与登录页共用的标识：品牌图形 + 应用名。 */
export function Brand({
  name,
  subtitle,
  size = "md",
  inverted = false,
}: {
  name: string;
  subtitle?: string;
  size?: "md" | "lg";
  inverted?: boolean;
}) {
  const tile = size === "lg" ? "h-11 w-11" : "h-9 w-9";
  const image = size === "lg" ? "h-7 w-7" : "h-6 w-6";
  const text = size === "lg" ? "text-lg" : "text-sm";
  return (
    <span className="flex items-center gap-2.5">
      <span className={"flex shrink-0 items-center justify-center rounded-xl bg-white shadow-sm ring-1 ring-line " + tile}>
        <img src={logoMark} alt="" aria-hidden="true" className={image} />
      </span>
      <span className="flex min-w-0 flex-col leading-tight">
        <span className={"truncate font-semibold tracking-tight " + (inverted ? "text-white " : "text-slate-900 ") + text}>
          {name}
        </span>
        {subtitle ? (
          <span className={"truncate text-[10px] font-semibold uppercase tracking-[0.18em] " + (inverted ? "text-blue-200/70" : "text-slate-400")}>
            {subtitle}
          </span>
        ) : null}
      </span>
    </span>
  );
}
