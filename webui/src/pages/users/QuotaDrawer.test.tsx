const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterAll, beforeEach, describe, expect, it, vi } from "vitest";

import type { QuotaRule, User } from "@/api/types";
import { setLang } from "@/i18n";
import { api } from "@/lib/api";
import type { QuotaSource } from "@/lib/quotaRules";

import { QuotaDrawer } from "./QuotaDrawer";

vi.mock("@/lib/api", () => ({ api: vi.fn() }));

function makeUser(tokenQuotaRules: string): User {
  return {
    id: 7,
    username: "alice",
    role: "user",
    group_id: 3,
    api_token_prefix: "sk-test",
    enabled: true,
    token_quota_rules: tokenQuotaRules,
    rpm_limit: 5,
    tpm_limit: 10,
    max_parallel_requests: 2,
    created_at: "",
    updated_at: "",
  };
}

function renderDrawer(user: User, inheritedRules: QuotaRule[] = [], source: QuotaSource = "group") {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <QuotaDrawer
        user={user}
        inheritedRules={inheritedRules}
        source={source}
        onClose={() => undefined}
        onSaved={() => undefined}
      />
    </QueryClientProvider>,
  );
}

function lastBody() {
  const call = vi.mocked(api).mock.calls.at(-1);
  return JSON.parse(String(call?.[1]?.body));
}

describe("QuotaDrawer", () => {
  afterAll(() => {
    process.env.NODE_ENV = ORIGINAL_NODE_ENV;
  });

  beforeEach(() => {
    setLang("en");
    vi.mocked(api).mockReset();
    vi.mocked(api).mockResolvedValue({} as never);
  });

  it("saves inherited policy as an empty string", async () => {
    renderDrawer(makeUser(""), [{ mode: "month", limit: 100 }]);

    fireEvent.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => expect(api).toHaveBeenCalledTimes(1));
    expect(vi.mocked(api).mock.calls[0]?.[0]).toBe("/admin/users/7");
    expect(vi.mocked(api).mock.calls[0]?.[1]?.method).toBe("PUT");
    expect(lastBody()).toEqual({
      token_quota_rules: "",
      rpm_limit: 5,
      tpm_limit: 10,
      max_parallel_requests: 2,
    });
  });

  it("saves explicitly unlimited policy as an empty array", async () => {
    renderDrawer(makeUser(""));

    fireEvent.change(screen.getByLabelText("Policy"), { target: { value: "unlimited" } });
    fireEvent.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => expect(api).toHaveBeenCalledTimes(1));
    expect(lastBody().token_quota_rules).toBe("[]");
  });

  it("prefills inherited rules when switching to custom", async () => {
    const inherited: QuotaRule[] = [{ mode: "month", limit: 100, unit: "cost", soft_limit: 80 }];
    renderDrawer(makeUser(""), inherited);

    fireEvent.change(screen.getByLabelText("Policy"), { target: { value: "custom" } });

    expect((screen.getByLabelText(/^Limit/) as HTMLInputElement).value).toBe("100");
    expect((screen.getByLabelText("Unit") as HTMLSelectElement).value).toBe("cost");
    expect((screen.getByLabelText(/Soft limit/) as HTMLInputElement).value).toBe("80");
  });

  it("blocks saving when the soft limit is not below the hard limit", async () => {
    renderDrawer(makeUser('[{"mode":"day","limit":100,"soft_limit":50}]'));

    fireEvent.change(screen.getByLabelText(/Soft limit/), { target: { value: "100" } });
    fireEvent.click(screen.getByRole("button", { name: "Save" }));

    expect((await screen.findByRole("alert")).textContent).toContain("Soft limit must be less than the limit");
    expect(api).not.toHaveBeenCalled();
  });

  it("disables custom rules while the inherited quota source is unavailable", () => {
    renderDrawer(makeUser(""), [], "unknown");

    expect(screen.getByText("The inherited quota source is unavailable; custom rules are disabled.")).toBeTruthy();
    expect(screen.getByRole("option", { name: "Custom rules" }).hasAttribute("disabled")).toBe(true);
  });

  it("starts a new custom rule from unlimited when no inherited rule exists", () => {
    renderDrawer(makeUser(""), [], "none");

    fireEvent.change(screen.getByLabelText("Policy"), { target: { value: "custom" } });

    expect((screen.getByLabelText(/^Limit/) as HTMLInputElement).value).toBe("-1");
  });

  it("keeps edited custom rules when toggling through unlimited", () => {
    renderDrawer(makeUser('[{"mode":"day","limit":100}]'));

    fireEvent.change(screen.getByLabelText(/^Limit/), { target: { value: "200" } });
    fireEvent.change(screen.getByLabelText("Policy"), { target: { value: "unlimited" } });
    fireEvent.change(screen.getByLabelText("Policy"), { target: { value: "custom" } });

    expect((screen.getByLabelText(/^Limit/) as HTMLInputElement).value).toBe("200");
  });

  it("saves edited rate limits", async () => {
    renderDrawer(makeUser(""));

    fireEvent.change(screen.getByLabelText("RPM"), { target: { value: "60" } });
    fireEvent.change(screen.getByLabelText("TPM"), { target: { value: "6000" } });
    fireEvent.change(screen.getByLabelText("Concurrency"), { target: { value: "8" } });
    fireEvent.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => expect(api).toHaveBeenCalledTimes(1));
    expect(lastBody()).toEqual({
      token_quota_rules: "",
      rpm_limit: 60,
      tpm_limit: 6000,
      max_parallel_requests: 8,
    });
  });

  it("shows the save error instead of closing the drawer", async () => {
    vi.mocked(api).mockRejectedValueOnce(new Error("save failed"));
    renderDrawer(makeUser(""));

    fireEvent.click(screen.getByRole("button", { name: "Save" }));

    expect((await screen.findByRole("alert")).textContent).toContain("save failed");
  });
});
