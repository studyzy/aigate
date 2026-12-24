const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});

import { render, screen } from "@testing-library/react";
import { afterAll, beforeEach, describe, expect, it, vi } from "vitest";

import type { QuotaRule, QuotaRuleUsage, User } from "@/api/types";
import { setLang } from "@/i18n";

import { QuotaSummary } from "./QuotaSummary";

const user: User = {
  id: 7,
  username: "alice",
  role: "user",
  group_id: 3,
  api_token_prefix: "sk-test",
  enabled: true,
  token_quota_rules: "",
  rpm_limit: 0,
  tpm_limit: 0,
  max_parallel_requests: 0,
  created_at: "",
  updated_at: "",
};

function usage(overrides: Partial<QuotaRuleUsage> = {}): QuotaRuleUsage {
  return {
    rule_index: 0,
    mode: "month",
    limit: 10,
    unit: "cost",
    used: "2500000000",
    active: true,
    period_start: 1_700_000_000,
    period_end: 1_800_000_000,
    ...overrides,
  };
}

function renderSummary(rules: QuotaRule[], usages: QuotaRuleUsage[], source: "user" | "group" | "site" | "none" | "unknown") {
  return render(
    <QuotaSummary
      user={user}
      rules={rules}
      usages={usages}
      source={source}
      currency="CNY"
      onEdit={() => undefined}
    />,
  );
}

describe("QuotaSummary", () => {
  afterAll(() => {
    process.env.NODE_ENV = ORIGINAL_NODE_ENV;
  });

  beforeEach(() => {
    setLang("en");
  });

  it("shows the source and formats cost usage against a cost limit", () => {
    renderSummary([{ mode: "month", limit: 10, unit: "cost" }], [usage()], "group");

    expect(screen.getByText(/Group default/)).toBeTruthy();
    expect(screen.getByText(/¥2\.50 \/ ¥10\.00/)).toBeTruthy();
  });

  it("shows 100 percent for a zero limit and Unlimited for a negative limit", () => {
    renderSummary(
      [
        { mode: "day", limit: 0, unit: "token" },
        { mode: "month", limit: -1, unit: "token" },
      ],
      [
        usage({ rule_index: 0, mode: "day", limit: 0, unit: "token", used: "5" }),
        usage({ rule_index: 1, limit: -1, unit: "token", used: "5" }),
      ],
      "user",
    );

    expect(screen.getByText("100%")).toBeTruthy();
    expect(screen.getAllByText(/Unlimited$/)).toHaveLength(4);
  });

  it("marks an unavailable source instead of guessing", () => {
    renderSummary([], [], "unknown");

    expect(screen.getAllByText("Source unavailable")).toHaveLength(1);
  });

  it("distinguishes an explicit unlimited policy from an unset one", () => {
    const { rerender } = renderSummary([], [], "user");
    expect(screen.getByText("Unlimited")).toBeTruthy();

    rerender(
      <QuotaSummary
        user={user}
        rules={[]}
        usages={[]}
        source="none"
        currency="CNY"
        onEdit={() => undefined}
      />,
    );
    expect(screen.getByText("No periodic quota configured")).toBeTruthy();
  });

  it("does not crash when a usage has no matching rule", () => {
    renderSummary([], [usage({ rule_index: 9 })], "user");

    expect(screen.getByText(/¥2\.50 \/ ¥10\.00/)).toBeTruthy();
  });
});
