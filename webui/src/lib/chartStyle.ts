// 折线图的统一展示常量：SVG presentation attribute 不解析 var()，通过内联 style 应用 CSS 变量；stroke 保留合法 hex 供图例与降级使用。
import type { CSSProperties } from "react";

export const CHART_GRID = { stroke: "#e2e8f0", style: { stroke: "rgb(var(--chart-grid))" } };
export const CHART_AXIS_TICK = { fill: "#64748b", style: { fill: "rgb(var(--slate-500))" } };
export const CHART_SERIES: Record<
  "light" | "dark",
  Record<"requests" | "tokens", { stroke: string; style: CSSProperties }>
> = {
  light: {
    requests: { stroke: "#2563eb", style: { stroke: "rgb(var(--chart-requests))" } },
    tokens: { stroke: "#059669", style: { stroke: "rgb(var(--chart-tokens))" } },
  },
  dark: {
    requests: { stroke: "#60a5fa", style: { stroke: "rgb(var(--chart-requests))" } },
    tokens: { stroke: "#4ed17e", style: { stroke: "rgb(var(--chart-tokens))" } },
  },
};
export const CHART_TOOLTIP_STYLE: CSSProperties = {
  backgroundColor: "rgb(var(--surface-overlay))",
  borderColor: "rgb(var(--border))",
  color: "rgb(var(--slate-700))",
};
export const CHART_TOOLTIP_LABEL_STYLE: CSSProperties = { color: "rgb(var(--slate-500))" };

/** formatCompactNumber 把坐标轴刻度按当前语言缩写（en: 26M，zh-CN: 2.6亿）。 */
export function formatCompactNumber(value: number, locale: string): string {
  return new Intl.NumberFormat(locale, { notation: "compact", maximumFractionDigits: 1 }).format(value);
}
