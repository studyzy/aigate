// 本环境 NODE_ENV=production 会加载 React 生产构建，@testing-library/react 的 act 不可用。
// vi.hoisted 先于所有 import 执行，把 React 切到 development 构建；用例结束后还原。
const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});

import { render, screen } from "@testing-library/react";
import { afterAll, beforeEach, describe, expect, it } from "vitest";

import type { UsageSummaryRow } from "@/api/types";
import { setLang } from "@/i18n";

import { ActivityHeatmap } from "./ActivityHeatmap";

function usageRow(date: string, totalTokens: number, costNanos = "1000000000"): UsageSummaryRow {
  return {
    date,
    prompt_tokens: 0,
    completion_tokens: 0,
    total_tokens: totalTokens,
    prompt_cache_read_tokens: 0,
    prompt_cache_write_tokens: 0,
    request_count: totalTokens > 0 ? 1 : 0,
    cost_vendor_nanos: "0",
    cost_platform_nanos: costNanos,
  };
}

function cellLevel(container: HTMLElement, date: string): string | null {
  return container.querySelector('[data-date="' + date + '"]')?.getAttribute("data-level") ?? null;
}

describe("ActivityHeatmap", () => {
  afterAll(() => {
    process.env.NODE_ENV = ORIGINAL_NODE_ENV;
  });

  beforeEach(() => {
    setLang("en");
  });

  it("只渲染范围内日期，范围外按整周补齐占位", () => {
    const { container } = render(
      <ActivityHeatmap start="2026-12-21" end="2026-12-25" rows={[]} currency="USD" />,
    );
    const cells = container.querySelectorAll("[data-date]");
    expect(cells).toHaveLength(5);
    expect(container.querySelectorAll('[data-empty="true"]')).toHaveLength(2);
    cells.forEach((cell) => {
      expect(cell.getAttribute("data-date")).toBeTruthy();
      expect(cell.getAttribute("data-level")).toBeTruthy();
      expect(cell.getAttribute("title")).toBeTruthy();
      expect(cell.getAttribute("aria-label")).toBeTruthy();
    });
  });

  it("按范围内非零最大值分 4 档着色，并随数据重算", () => {
    const rows = [
      usageRow("2026-12-21", 0),
      usageRow("2026-12-22", 10),
      usageRow("2026-12-23", 25),
      usageRow("2026-12-24", 50),
      usageRow("2026-12-25", 100),
    ];
    const { container, rerender } = render(
      <ActivityHeatmap start="2026-12-21" end="2026-12-25" rows={rows} currency="USD" />,
    );
    expect([
      cellLevel(container, "2026-12-21"),
      cellLevel(container, "2026-12-22"),
      cellLevel(container, "2026-12-23"),
      cellLevel(container, "2026-12-24"),
      cellLevel(container, "2026-12-25"),
    ]).toEqual(["0", "1", "1", "2", "4"]);

    rerender(
      <ActivityHeatmap
        start="2026-12-21"
        end="2026-12-25"
        rows={[usageRow("2026-12-22", 10), usageRow("2026-12-24", 0)]}
        currency="USD"
      />,
    );
    expect(cellLevel(container, "2026-12-22")).toBe("4");
    expect(cellLevel(container, "2026-12-23")).toBe("0");
    expect(cellLevel(container, "2026-12-24")).toBe("0");
  });

  it("跨月范围按周列显示月份标签", () => {
    render(<ActivityHeatmap start="2026-12-21" end="2027-01-03" rows={[]} currency="USD" />);
    expect(screen.getAllByText("Dec").length).toBeGreaterThanOrEqual(1);
    expect(screen.getByText("Jan")).toBeTruthy();
  });

  it("单月范围只显示当前月份标签", () => {
    render(<ActivityHeatmap start="2026-12-21" end="2026-12-25" rows={[]} currency="USD" />);
    expect(screen.getAllByText("Dec")).toHaveLength(1);
    expect(screen.queryByText("Jan")).toBeNull();
  });

  it("左侧只显示周一、周三、周五标签", () => {
    render(<ActivityHeatmap start="2026-12-21" end="2026-12-25" rows={[]} currency="USD" />);
    expect(screen.getByText("Mon")).toBeTruthy();
    expect(screen.getByText("Wed")).toBeTruthy();
    expect(screen.getByText("Fri")).toBeTruthy();
    expect(screen.queryByText("Tue")).toBeNull();
    expect(screen.queryByText("Thu")).toBeNull();
    expect(screen.queryByText("Sat")).toBeNull();
    expect(screen.queryByText("Sun")).toBeNull();
  });

  it("显示图例；范围内无数据时仍渲染网格并提示空态", () => {
    const { container } = render(
      <ActivityHeatmap start="2026-12-21" end="2026-12-25" rows={[]} currency="USD" />,
    );
    expect(screen.getByText("Less")).toBeTruthy();
    expect(screen.getByText("More")).toBeTruthy();
    expect(container.querySelectorAll("[data-date]")).toHaveLength(5);
    expect(screen.getByText("No usage in this range")).toBeTruthy();
  });

  it("只有 0 值行时也视为范围内无数据", () => {
    render(
      <ActivityHeatmap
        start="2026-12-21"
        end="2026-12-25"
        rows={[usageRow("2026-12-24", 0)]}
        currency="USD"
      />,
    );
    expect(screen.getByText("No usage in this range")).toBeTruthy();
  });

  it("有非零数据时不显示空态提示", () => {
    render(
      <ActivityHeatmap
        start="2026-12-21"
        end="2026-12-25"
        rows={[usageRow("2026-12-24", 5)]}
        currency="USD"
      />,
    );
    expect(screen.queryByText("No usage in this range")).toBeNull();
  });

  it("每格 title 与 aria-label 含日期、总 Token 与费用且文本一致", () => {
    const { container } = render(
      <ActivityHeatmap
        start="2026-12-21"
        end="2026-12-25"
        rows={[usageRow("2026-12-22T08:00:00Z", 10, "1000000000")]}
        currency="USD"
      />,
    );
    const cell = container.querySelector('[data-date="2026-12-22"]');
    expect(cell).not.toBeNull();
    const title = cell?.getAttribute("title") ?? "";
    expect(cell?.getAttribute("aria-label")).toBe(title);
    expect(title).toContain("2026-12-22");
    expect(title).toContain("10");
    expect(title).toContain("$1.00");
  });

  it("占位格无 data-date 与 data-level，并对无障碍隐藏", () => {
    const { container } = render(
      <ActivityHeatmap
        start="2026-12-21"
        end="2026-12-25"
        rows={[usageRow("2026-12-24", 5)]}
        currency="USD"
      />,
    );
    const placeholders = container.querySelectorAll('[data-empty="true"]');
    expect(placeholders).toHaveLength(2);
    placeholders.forEach((cell) => {
      expect(cell.hasAttribute("data-date")).toBe(false);
      expect(cell.hasAttribute("data-level")).toBe(false);
      expect(cell.getAttribute("aria-hidden")).toBe("true");
    });
  });

  it("起止日期非法时不渲染", () => {
    const { container } = render(
      <ActivityHeatmap start="2026-02-30" end="2026-03-01" rows={[]} currency="USD" />,
    );
    expect(container.firstChild).toBeNull();
  });
});