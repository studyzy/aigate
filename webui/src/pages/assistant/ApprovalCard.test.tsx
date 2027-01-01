const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});

import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterAll, afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { setLang } from "@/i18n";
import type { ApprovalCardData, ApprovalView } from "@/lib/assistantApi";
import { changeInput } from "@/test/tdesign";
import { ApiError } from "@/lib/errors";

import { ApprovalCard } from "./ApprovalCard";

function makeCard(overrides: Partial<ApprovalCardData> = {}): ApprovalCardData {
  return {
    approval_id: "appr-1",
    mode: "manual",
    operation: { id: "op-1", label: "Update user", method: "PATCH", path: "/admin/users/{id}" },
    target: { resource_ids: { id: "42" }, query_target_ids: { project_id: "7" } },
    changes: [{ field: "display_name", to: "New Name" }],
    impact_label: "Affects permissions",
    destructive: false,
    reason: "The assistant wants to rename the user",
    raw_arguments: { path: { id: 42 }, body: { display_name: "New Name", password: "[REDACTED]" } },
    masked_field_count: 1,
    secret_fields: [],
    required_secret_fields: [],
    risk_level: "low",
    risk_score: 10,
    risk_threshold: 80,
    expires_at: new Date(Date.now() + 60_000).toISOString(),
    timeout_seconds: 600,
    ...overrides,
  };
}

function makeApproval(overrides: Partial<ApprovalView> = {}): ApprovalView {
  return {
    id: "appr-1",
    session_id: "s-1",
    run_id: "run-1",
    tool_call_id: "tc-1",
    tool_name: "aigate_users",
    operation: "PATCH /admin/users/{id}",
    status: "pending",
    mode_snapshot: "manual",
    risk_score: 10,
    risk_level: "low",
    reason: "",
    decided_by: "",
    http_status: 0,
    created_at: new Date().toISOString(),
    expires_at: new Date(Date.now() + 60_000).toISOString(),
    ...overrides,
  };
}

describe("ApprovalCard", () => {
  afterAll(() => {
    process.env.NODE_ENV = ORIGINAL_NODE_ENV;
  });

  beforeEach(() => {
    setLang("en");
  });

  afterEach(() => {
    cleanup();
    setLang("en");
  });

  it("renders structured operation, target, changes, impact, risk, reason and masked raw arguments", () => {
    const { container } = render(
      <ApprovalCard
        card={makeCard({
          destructive: true,
          changes: [
            { field: "display_name", from: "Old Name", to: "New Name" },
            { field: "role", to: "admin" },
            { field: "password", sensitive: true, to: "[REDACTED]" },
          ],
          reason: "**keep markdown literal**",
        })}
        onDecision={vi.fn(async () => undefined)}
      />,
    );
    expect(screen.getByText("Update user")).toBeTruthy();
    expect(screen.getByText("PATCH /admin/users/{id}")).toBeTruthy();
    expect(screen.getByText("Resource IDs:")).toBeTruthy();
    const targetLink = screen.getByRole("link", { name: "42" });
    expect(targetLink.getAttribute("href")).toBe("/ui/users/42");
    expect(screen.getByText("Query targets:")).toBeTruthy();
    expect(screen.getByText(/project_id:/)).toBeTruthy();
    expect(screen.getByText("7")).toBeTruthy();
    expect(screen.getByText("Changes")).toBeTruthy();
    expect(screen.getByText("display_name")).toBeTruthy();
    expect(screen.getByText("Old Name")).toBeTruthy();
    expect(screen.getByText("New Name")).toBeTruthy();
    expect(screen.getByText("Affects permissions")).toBeTruthy();
    expect(screen.getByText("[masked]")).toBeTruthy();
    expect(screen.getByText("Irreversible")).toBeTruthy();
    expect(screen.getByText(/Risk score 10/)).toBeTruthy();
    expect(screen.getByText("Assistant rationale")).toBeTruthy();
    expect(screen.getByText("**keep markdown literal**")).toBeTruthy();
    expect(container.querySelector("strong")).toBeNull();
    expect(screen.getByText("Raw arguments (1 sensitive fields masked)")).toBeTruthy();
    expect(screen.getAllByText(/\[REDACTED\]/).length).toBeGreaterThan(0);
  });

  it("renders status and risk badges with TDesign Tag", () => {
    render(<ApprovalCard card={makeCard({ destructive: true })} onDecision={vi.fn(async () => undefined)} />);
    expect(document.querySelector(".t-tag")).toBeTruthy();
  });

  it("keeps approve disabled until required secret fields are filled and clears them after approval", async () => {
    const onDecision = vi.fn(async () => undefined);
    render(
      <ApprovalCard
        card={makeCard({
          secret_fields: ["password"],
          required_secret_fields: ["password"],
        })}
        onDecision={onDecision}
      />,
    );
    const approve = screen.getByRole("button", { name: "Approve and run" }) as HTMLButtonElement;
    expect(approve.disabled).toBe(true);
    const input = screen.getByLabelText(/password/i) as HTMLInputElement;
    expect(input.getAttribute("type")).toBe("password");
    expect(input.getAttribute("autocomplete")).toBe("off");
    await changeInput(input, "s3cret");
    expect(approve.disabled).toBe(false);
    fireEvent.click(approve);
    await waitFor(() =>
      expect(onDecision).toHaveBeenCalledWith("appr-1", { approve: true, secrets: { password: "s3cret" } }),
    );
    await waitFor(() => expect(input.value).toBe(""));
  });

  it("posts approval without secrets when none are required", async () => {
    const onDecision = vi.fn(async () => undefined);
    render(<ApprovalCard card={makeCard()} onDecision={onDecision} />);
    fireEvent.click(screen.getByRole("button", { name: "Approve and run" }));
    await waitFor(() => expect(onDecision).toHaveBeenCalledWith("appr-1", { approve: true }));
  });

  it("allows approving while optional secret fields stay empty and sends only filled ones", async () => {
    const onDecision = vi.fn(async () => undefined);
    render(
      <ApprovalCard
        card={makeCard({
          secret_fields: ["password", "smtp_password"],
          required_secret_fields: [],
        })}
        onDecision={onDecision}
      />,
    );
    const approve = screen.getByRole("button", { name: "Approve and run" }) as HTMLButtonElement;
    expect(approve.disabled).toBe(false);
    await changeInput(screen.getByLabelText(/^smtp_password$/), "optional-secret");
    fireEvent.click(approve);
    await waitFor(() =>
      expect(onDecision).toHaveBeenCalledWith("appr-1", { approve: true, secrets: { smtp_password: "optional-secret" } }),
    );
  });

  it("denies with a quick reason option", async () => {
    const onDecision = vi.fn(async () => undefined);
    render(<ApprovalCard card={makeCard()} onDecision={onDecision} />);
    fireEvent.click(screen.getByRole("button", { name: "Deny" }));
    const dialog = screen.getByRole("alertdialog", { name: "Deny this operation" });
    expect(dialog).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Too risky" }));
    fireEvent.click(screen.getByRole("button", { name: "Deny operation" }));
    await waitFor(() =>
      expect(onDecision).toHaveBeenCalledWith("appr-1", { approve: false, reason: "Too risky" }),
    );
    await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
  });

  it("shows a countdown that is not live-announced", () => {
    const fixedNow = 1_700_000_000_000;
    render(
      <ApprovalCard
        card={makeCard({ expires_at: new Date(fixedNow + 30_000).toISOString() })}
        now={() => fixedNow}
        onDecision={vi.fn(async () => undefined)}
      />,
    );
    const countdown = screen.getByText("Remaining time: 30s");
    expect(countdown.getAttribute("aria-live")).toBe("off");
  });

  it("shows the Chinese expired text and disables actions when the card has expired", async () => {
    setLang("zh-CN");
    const onExpired = vi.fn();
    render(
      <ApprovalCard
        card={makeCard({
          expires_at: new Date(Date.now() - 1000).toISOString(),
          timeout_seconds: 600,
        })}
        onDecision={vi.fn(async () => undefined)}
        onExpired={onExpired}
      />,
    );
    expect(screen.getByText("已超时（600 秒未确认），未执行")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "批准执行" })).toBeNull();
    expect(screen.queryByRole("button", { name: "拒绝" })).toBeNull();
    await waitFor(() => expect(onExpired).toHaveBeenCalledWith("appr-1"));
  });

  it("renders the auto-review conclusion separately from the assistant rationale", () => {
    const card = makeCard({
      mode: "auto_review",
      status: "denied",
      reason: "Assistant rationale text",
      risk_level: "high",
      risk_score: 85,
      risk_threshold: 80,
    });
    render(
      <ApprovalCard
        card={card}
        approval={makeApproval({
          status: "denied",
          reason: "Reviewer says too risky",
          mode_snapshot: "auto_review",
          decided_by: "auto_review",
        })}
        resolved={{
          approval_id: "appr-1",
          status: "denied",
          outcome: "denied",
          decided_by: "auto_review",
          risk_score: 85,
          risk_threshold: 80,
          risk_level: "high",
          reason: "Reviewer says too risky",
          expires_at: card.expires_at,
        }}
        onDecision={vi.fn(async () => undefined)}
      />,
    );
    expect(screen.getByText("Reviewer conclusion")).toBeTruthy();
    expect(screen.getByText("Risk score: 85")).toBeTruthy();
    expect(screen.getByText("Threshold: 80")).toBeTruthy();
    expect(screen.getByText("Risk level: High")).toBeTruthy();
    expect(screen.getByText("The reviewer denied this operation. Revise the request (for example, reduce its scope or risk) and try again; denied operations are never retried automatically.")).toBeTruthy();
    expect(screen.getByText("Reviewer says too risky")).toBeTruthy();
    expect(screen.getByText("Denied; the operation was not executed")).toBeTruthy();
    expect(screen.getByText("Assistant rationale")).toBeTruthy();
    expect(screen.getByText("Assistant rationale text")).toBeTruthy();
  });

  it("renders full-auto auto-approval warning and executed result", () => {
    const card = makeCard({
      mode: "full_auto",
      source: "full_auto",
      decided_by: "full_auto",
      status: "approved",
      risk_score: 0,
    });
    render(
      <ApprovalCard
        card={card}
        resolved={{
          approval_id: "appr-1",
          status: "executed",
          outcome: "executed",
          decided_by: "full_auto",
          risk_score: 0,
          expires_at: card.expires_at,
          executed: true,
          http_status: 200,
        }}
        onDecision={vi.fn(async () => undefined)}
      />,
    );
    expect(screen.getByText(/Fully automatic mode: operations can run without human confirmation/)).toBeTruthy();
    expect(screen.getByText("Auto-approved by fully automatic mode")).toBeTruthy();
    expect(screen.getByText("Executed (HTTP status 200)")).toBeTruthy();
  });

  it("shows execution failure status code and sanitized reason", () => {
    render(
      <ApprovalCard
        card={makeCard({ status: "failed" })}
        resolved={{
          approval_id: "appr-1",
          status: "failed",
          outcome: "failed",
          decided_by: "admin:1",
          risk_score: 0,
          reason: "upstream rejected the request",
          expires_at: new Date(Date.now() + 60_000).toISOString(),
          executed: false,
          http_status: 502,
        }}
        onDecision={vi.fn(async () => undefined)}
      />,
    );
    expect(screen.getByText("Execution failed (HTTP status 502)")).toBeTruthy();
    expect(screen.getByText("upstream rejected the request")).toBeTruthy();
  });

  it("maps decision conflicts to an expiry message", async () => {
    const onDecision = vi.fn(async () => {
      throw new ApiError("assistant state conflict", 409);
    });
    render(<ApprovalCard card={makeCard()} onDecision={onDecision} />);
    fireEvent.click(screen.getByRole("button", { name: "Approve and run" }));
    const alert = await screen.findByRole("alert");
    expect(alert.textContent).toContain("The approval has expired or was already handled.");
  });

  it("localizes risk levels and the masked marker in Chinese", () => {
    setLang("zh-CN");
    render(
      <ApprovalCard
        card={makeCard({
          risk_level: "high",
          risk_score: 90,
          changes: [{ field: "password", sensitive: true, to: "[REDACTED]" }],
        })}
        onDecision={vi.fn(async () => undefined)}
      />,
    );
    expect(screen.getByText(/高 · 风险分 90/)).toBeTruthy();
    expect(screen.getByText("[已脱敏]")).toBeTruthy();
  });
});
