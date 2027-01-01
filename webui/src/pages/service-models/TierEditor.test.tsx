// 本环境 NODE_ENV=production 会加载 React 生产构建，@testing-library/react 的 act 不可用。
// vi.hoisted 先于所有 import 执行，把 React 切到 development 构建；用例结束后还原。
const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});

import "@testing-library/jest-dom/vitest";

import { fireEvent, render, screen, within } from "@testing-library/react";
import { useState } from "react";
import { afterAll, beforeEach, describe, expect, it, vi } from "vitest";

import type { ServiceModelTarget } from "@/api/types";
import { setLang } from "@/i18n";
import { changeInput, selectOptionIn, selectOptionTexts } from "@/test/tdesign";

import { TierEditor, type TierCatalog } from "./TierEditor";
import {
  DEFAULT_FALLBACK_TIER_ID,
  DEFAULT_TIERS,
  nextTierId,
  normalizeTiers,
  type TierDraft,
} from "./tierConfig";

const CATALOG: TierCatalog = {
  choices: [
    { id: 9, label: "#9 · Model 9" },
    { id: 10, label: "#10 · Model 10" },
    { id: 11, label: "#11 · Model 11" },
  ],
  labelOf: (id) => CATALOG.choices.find((choice) => choice.id === id)?.label,
};

function makeTarget(overrides: Partial<ServiceModelTarget> = {}): ServiceModelTarget {
  return {
    id: 1,
    service_model_id: 5,
    provider_model_id: 9,
    priority: 0,
    enabled: true,
    auto_created: false,
    tier: "simple",
    created_at: "",
    updated_at: "",
    ...overrides,
  };
}

function cloneTiers(tiers: TierDraft[]): TierDraft[] {
  return tiers.map((tier) => ({ ...tier }));
}

// TDesign Input/Select 的 data-testid 落在页面外层容器 div 上，真实 input 在其内部。
function inputOf(testId: string): HTMLInputElement {
  return screen.getByTestId(testId).querySelector("input") as HTMLInputElement;
}

function Harness({
  initialTiers = DEFAULT_TIERS,
  initialFallback = DEFAULT_FALLBACK_TIER_ID,
  initialDefaultModelID = 0,
  initialTargets = [],
  onChangeTiers,
  onChangeFallback,
  onChangeDefault,
  onAddTarget,
  onRemoveTarget,
  onMoveTarget,
  busy,
}: {
  initialTiers?: TierDraft[];
  initialFallback?: string;
  initialDefaultModelID?: number;
  initialTargets?: ServiceModelTarget[];
  onChangeTiers?: (next: TierDraft[]) => void;
  onChangeFallback?: (tierID: string) => void;
  onChangeDefault?: (modelID: number) => void;
  onAddTarget?: (providerModelID: number, tier: string) => void;
  onRemoveTarget?: (targetID: number) => void;
  onMoveTarget?: (targetID: number, tier: string) => void;
  busy?: boolean;
}) {
  const [tiers, setTiers] = useState<TierDraft[]>(() => cloneTiers(initialTiers));
  const [fallback, setFallback] = useState(initialFallback);
  const [defaultModelID, setDefaultModelID] = useState(initialDefaultModelID);
  const [targets, setTargets] = useState<ServiceModelTarget[]>(initialTargets);
  return (
    <TierEditor
      tiers={tiers}
      fallbackTier={fallback}
      defaultModelID={defaultModelID}
      targets={targets}
      catalog={CATALOG}
      onChangeTiers={(next) => {
        onChangeTiers?.(next);
        setTiers(next);
      }}
      onChangeFallback={(id) => {
        onChangeFallback?.(id);
        setFallback(id);
      }}
      onChangeDefault={(id) => {
        onChangeDefault?.(id);
        setDefaultModelID(id);
      }}
      onAddTarget={(providerModelID, tier) => {
        onAddTarget?.(providerModelID, tier);
        setTargets((prev) => [
          ...prev,
          makeTarget({
            id: 100 + prev.length,
            provider_model_id: providerModelID,
            tier,
          }),
        ]);
      }}
      onRemoveTarget={(targetID) => {
        onRemoveTarget?.(targetID);
        setTargets((prev) => prev.filter((target) => target.id !== targetID));
      }}
      onMoveTarget={(targetID, tier) => {
        onMoveTarget?.(targetID, tier);
        setTargets((prev) =>
          prev.map((target) => (target.id === targetID ? { ...target, tier } : target)),
        );
      }}
      busy={busy}
    />
  );
}

describe("TierEditor", () => {
  afterAll(() => {
    process.env.NODE_ENV = ORIGINAL_NODE_ENV;
  });

  beforeEach(() => {
    setLang("en");
  });

  it("renders the three default tiers with built-in headers", () => {
    render(<Harness />);
    expect(screen.getByTestId("tier-card-simple")).toBeInTheDocument();
    expect(screen.getByTestId("tier-card-medium")).toBeInTheDocument();
    expect(screen.getByTestId("tier-card-complex")).toBeInTheDocument();
    expect(
      within(screen.getByTestId("tier-card-simple")).getByText("Tier 1 of 3 · Built-in"),
    ).toBeInTheDocument();
    expect(within(screen.getByTestId("tier-card-simple")).getByText("SIMPLE")).toBeInTheDocument();
    expect(
      within(screen.getByTestId("tier-card-complex")).getByText("Tier 3 of 3 · Built-in"),
    ).toBeInTheDocument();
  });

  it("appends a custom tier with a unique id and writes edits back", async () => {
    const onChangeTiers = vi.fn();
    render(<Harness onChangeTiers={onChangeTiers} />);
    fireEvent.click(screen.getByTestId("tier-add"));
    expect(screen.getByTestId("tier-card-t1")).toBeInTheDocument();
    expect(
      within(screen.getByTestId("tier-card-t1")).getByText("Tier 4 of 4 · Custom"),
    ).toBeInTheDocument();
    expect(onChangeTiers).toHaveBeenLastCalledWith([
      ...DEFAULT_TIERS,
      { id: "t1", name: "", description: "" },
    ]);

    await changeInput(screen.getByTestId("tier-name-t1"), "HARD");
    await changeInput(screen.getByTestId("tier-description-t1"), "Hard tasks only");
    expect(onChangeTiers).toHaveBeenLastCalledWith([
      ...DEFAULT_TIERS,
      { id: "t1", name: "HARD", description: "Hard tasks only" },
    ]);
  });

  it("toggles a tier between read-only and editable", async () => {
    const onChangeTiers = vi.fn();
    render(<Harness onChangeTiers={onChangeTiers} />);
    expect(screen.queryByTestId("tier-name-simple")).toBeNull();
    fireEvent.click(screen.getByTestId("tier-edit-simple"));
    // TDesign Input 用 maxlength 在 JS 层截断而非渲染原生 maxlength 属性，这里断言截断行为。
    await changeInput(screen.getByTestId("tier-name-simple"), "x".repeat(70));
    expect(inputOf("tier-name-simple").value).toHaveLength(64);
    await changeInput(screen.getByTestId("tier-description-simple"), "y".repeat(520));
    expect(inputOf("tier-description-simple").value).toHaveLength(500);
    await changeInput(screen.getByTestId("tier-name-simple"), "EASY");
    await changeInput(screen.getByTestId("tier-description-simple"), "Easy requests");
    expect(onChangeTiers).toHaveBeenLastCalledWith([
      { ...DEFAULT_TIERS[0], name: "EASY", description: "Easy requests" },
      DEFAULT_TIERS[1],
      DEFAULT_TIERS[2],
    ]);
    fireEvent.click(screen.getByTestId("tier-edit-simple"));
    expect(screen.queryByTestId("tier-name-simple")).toBeNull();
    expect(
      within(screen.getByTestId("tier-card-simple")).getByText("EASY"),
    ).toBeInTheDocument();
  });

  it("validates trimmed names as required and case-insensitively unique", async () => {
    render(<Harness />);
    fireEvent.click(screen.getByTestId("tier-edit-simple"));
    await changeInput(screen.getByTestId("tier-name-simple"), "   ");
    expect(screen.getByText("Tier name is required")).toBeInTheDocument();

    await changeInput(screen.getByTestId("tier-name-simple"), "medium");
    expect(screen.getByText("Tier names must be unique")).toBeInTheDocument();

    await changeInput(screen.getByTestId("tier-name-simple"), "easy");
    expect(screen.queryByText("Tier names must be unique")).toBeNull();
    expect(screen.queryByText("Tier name is required")).toBeNull();
  });

  it("disables the edit toggle and text inputs while busy", () => {
    const { rerender } = render(<Harness busy={false} />);
    fireEvent.click(screen.getByTestId("tier-edit-simple"));
    rerender(<Harness busy />);
    expect(screen.getByTestId("tier-edit-simple")).toBeDisabled();
    expect(inputOf("tier-name-simple")).toBeDisabled();
    expect(inputOf("tier-description-simple")).toBeDisabled();
    expect(screen.getByTestId("tier-remove-simple")).toBeDisabled();
    expect(screen.getByTestId("tier-add")).toBeDisabled();
    expect(screen.getByTestId("tier-restore-defaults")).toBeDisabled();
    expect(inputOf("tier-fallback")).toBeDisabled();
    expect(inputOf("tier-default-model")).toBeDisabled();
  });

  it("drops removed tier edit state when a tier id comes back", () => {
    render(<Harness />);
    fireEvent.click(screen.getByTestId("tier-edit-simple"));
    expect(screen.getByTestId("tier-name-simple")).toBeInTheDocument();
    fireEvent.click(screen.getByTestId("tier-remove-simple"));
    expect(screen.queryByTestId("tier-card-simple")).toBeNull();
    fireEvent.click(screen.getByTestId("tier-restore-defaults"));
    expect(screen.getByTestId("tier-card-simple")).toBeInTheDocument();
    expect(screen.queryByTestId("tier-name-simple")).toBeNull();
  });

  it("removes a tier and moves its fallback without writing target tiers", () => {
    const onChangeTiers = vi.fn();
    const onChangeFallback = vi.fn();
    const onMoveTarget = vi.fn();
    render(
      <Harness
        initialTargets={[
          makeTarget({ id: 1, tier: "simple" }),
          makeTarget({ id: 2, provider_model_id: 10, tier: "medium" }),
        ]}
        onChangeTiers={onChangeTiers}
        onChangeFallback={onChangeFallback}
        onMoveTarget={onMoveTarget}
      />,
    );
    fireEvent.click(screen.getByTestId("tier-remove-medium"));
    expect(screen.queryByTestId("tier-card-medium")).toBeNull();
    expect(onChangeTiers).toHaveBeenLastCalledWith([DEFAULT_TIERS[0], DEFAULT_TIERS[2]]);
    expect(onChangeFallback).toHaveBeenCalledWith("simple");
    // 目标 tier 迁移留给外层保存，取消时不落库。
    expect(onMoveTarget).not.toHaveBeenCalled();
    expect(screen.getByTestId("tier-unassigned").textContent).toContain("#10 · Model 10");
  });

  it("does not recycle an id still referenced by orphaned targets", () => {
    render(
      <Harness
        initialTiers={[
          { id: "simple", name: "Simple", description: "" },
          { id: "t1", name: "Custom", description: "" },
        ]}
        initialFallback="simple"
        initialTargets={[
          makeTarget({ id: 1, tier: "simple" }),
          makeTarget({ id: 2, provider_model_id: 10, tier: "t1" }),
        ]}
      />,
    );
    fireEvent.click(screen.getByTestId("tier-remove-t1"));
    expect(screen.getByTestId("tier-unassigned").textContent).toContain("#10 · Model 10");

    fireEvent.click(screen.getByTestId("tier-add"));
    // t1 仍被残留目标引用，新层级必须取 t2，否则会静默继承本应显示为未分配的模型。
    expect(screen.getByTestId("tier-card-t2")).toBeInTheDocument();
    expect(screen.queryByTestId("tier-card-t1")).toBeNull();
    expect(screen.getByTestId("tier-unassigned").textContent).toContain("#10 · Model 10");
  });

  it("keeps the last tier from being removed", () => {
    render(<Harness initialTiers={[DEFAULT_TIERS[0]]} initialFallback="simple" />);
    expect(screen.getByTestId("tier-remove-simple")).toBeDisabled();
    expect(screen.getByText("At least one tier is required")).toBeInTheDocument();
  });

  it("restores defaults without writing invalid target tiers", () => {
    const onChangeTiers = vi.fn();
    const onChangeFallback = vi.fn();
    const onMoveTarget = vi.fn();
    render(
      <Harness
        initialTiers={[
          { id: "simple", name: "S", description: "" },
          { id: "t1", name: "T", description: "" },
        ]}
        initialFallback="t1"
        initialTargets={[
          makeTarget({ id: 1, tier: "simple" }),
          makeTarget({ id: 2, provider_model_id: 10, tier: "t1" }),
        ]}
        onChangeTiers={onChangeTiers}
        onChangeFallback={onChangeFallback}
        onMoveTarget={onMoveTarget}
      />,
    );
    fireEvent.click(screen.getByTestId("tier-restore-defaults"));
    expect(onChangeTiers).toHaveBeenLastCalledWith(DEFAULT_TIERS);
    expect(onChangeFallback).toHaveBeenCalledWith(DEFAULT_FALLBACK_TIER_ID);
    expect(onMoveTarget).not.toHaveBeenCalled();
    expect(screen.getByTestId("tier-unassigned")).toBeInTheDocument();
    expect(screen.getByText(/clear the rest/)).toBeInTheDocument();
  });

  it("writes fallback and default model changes back", async () => {
    const onChangeFallback = vi.fn();
    const onChangeDefault = vi.fn();
    render(
      <Harness
        initialTargets={[makeTarget({ id: 1, provider_model_id: 9, tier: "simple" })]}
        onChangeFallback={onChangeFallback}
        onChangeDefault={onChangeDefault}
      />,
    );
    const fallback = screen.getByTestId("tier-fallback");
    expect(await selectOptionTexts(fallback)).toEqual(["SIMPLE", "MEDIUM", "COMPLEX"]);
    const defaultModel = screen.getByTestId("tier-default-model");
    expect(await selectOptionTexts(defaultModel)).toEqual(["Not set", "#9 · Model 9"]);

    await selectOptionIn(fallback, "COMPLEX");
    expect(onChangeFallback).toHaveBeenCalledWith("complex");
    await selectOptionIn(defaultModel, "#9 · Model 9");
    expect(onChangeDefault).toHaveBeenCalledWith(9);
  });

  it("shows unassigned and unknown-tier targets and allows assigning them", async () => {
    const onMoveTarget = vi.fn();
    render(
      <Harness
        initialTargets={[
          makeTarget({ id: 1, provider_model_id: 9, tier: "simple" }),
          makeTarget({ id: 2, provider_model_id: 10, tier: "unknown" }),
          makeTarget({ id: 3, provider_model_id: 11, tier: "" }),
        ]}
        onMoveTarget={onMoveTarget}
      />,
    );
    const unassigned = screen.getByTestId("tier-unassigned");
    expect(within(unassigned).getByText("#10 · Model 10")).toBeInTheDocument();
    expect(within(unassigned).getByText("#11 · Model 11")).toBeInTheDocument();
    await selectOptionIn(within(unassigned).getByTestId("tier-target-tier-2"), "MEDIUM");
    expect(onMoveTarget).toHaveBeenCalledWith(2, "medium");
    await selectOptionIn(screen.getByTestId("tier-target-tier-3"), "SIMPLE");
    expect(onMoveTarget).toHaveBeenCalledWith(3, "simple");
  });

  it("assigns targets to tiers, moves them and removes them", async () => {
    const onAddTarget = vi.fn();
    const onMoveTarget = vi.fn();
    const onRemoveTarget = vi.fn();
    render(
      <Harness
        initialTargets={[makeTarget({ id: 1, provider_model_id: 9, tier: "simple" })]}
        onAddTarget={onAddTarget}
        onMoveTarget={onMoveTarget}
        onRemoveTarget={onRemoveTarget}
      />,
    );
    const simple = screen.getByTestId("tier-card-simple");
    expect(within(simple).getByText("#9 · Model 9")).toBeInTheDocument();
    const addSelect = within(simple).getByTestId("tier-add-model-simple");
    expect(await selectOptionTexts(addSelect)).toEqual(["Select a model", "#10 · Model 10", "#11 · Model 11"]);
    await selectOptionIn(addSelect, "#10 · Model 10");
    expect(onAddTarget).toHaveBeenCalledWith(10, "simple");

    await selectOptionIn(within(simple).getByTestId("tier-target-tier-1"), "COMPLEX");
    expect(onMoveTarget).toHaveBeenCalledWith(1, "complex");
    const complex = screen.getByTestId("tier-card-complex");
    fireEvent.click(within(complex).getByTestId("tier-target-remove-1"));
    expect(onRemoveTarget).toHaveBeenCalledWith(1);
  });
});

describe("tierConfig", () => {
  it("falls back to the default tiers for non-array or all-invalid input", () => {
    expect(normalizeTiers(undefined)).toEqual(DEFAULT_TIERS);
    expect(normalizeTiers("bad")).toEqual(DEFAULT_TIERS);
    expect(normalizeTiers({})).toEqual(DEFAULT_TIERS);
    expect(normalizeTiers([])).toEqual(DEFAULT_TIERS);
    expect(normalizeTiers([null, 3, { id: "" }, { name: "only name" }])).toEqual(DEFAULT_TIERS);
  });

  it("normalizes entries, drops duplicate ids and keeps empty descriptions", () => {
    const raw = [
      { id: " simple ", name: " Simple ", description: "  Easy  " },
      { id: "simple", name: "Duplicate", description: "dup" },
      { id: "custom", name: "CUSTOM" },
      { id: 42, name: "bad id" },
    ];
    expect(normalizeTiers(raw)).toEqual([
      { id: "simple", name: "Simple", description: "Easy" },
      { id: "custom", name: "CUSTOM", description: "" },
    ]);
  });

  it("caps the tier list at 32 entries", () => {
    const raw = Array.from({ length: 40 }, (_, index) => ({
      id: "tier" + index,
      name: "T" + index,
      description: "",
    }));
    expect(normalizeTiers(raw)).toHaveLength(32);
  });

  it("clamps names and descriptions to backend limits and drops oversized ids", () => {
    const tiers = normalizeTiers([
      { id: "x".repeat(65), name: "DROPPED", description: "" },
      { id: "ok", name: "  " + "n".repeat(80) + "  ", description: "d".repeat(600) },
    ]);
    expect(tiers).toEqual([
      { id: "ok", name: "n".repeat(64), description: "d".repeat(500) },
    ]);
  });

  it("generates the first unused tN id", () => {
    expect(nextTierId([])).toBe("t1");
    expect(nextTierId([{ id: "t1", name: "", description: "" }])).toBe("t2");
    expect(
      nextTierId([
        { id: "t1", name: "", description: "" },
        { id: "t3", name: "", description: "" },
      ]),
    ).toBe("t2");
    expect(nextTierId([{ id: "t2", name: "", description: "" }])).toBe("t1");
  });
});
