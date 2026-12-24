// 本环境 NODE_ENV=production 会加载 React 生产构建，@testing-library/react 的 act 不可用。
// vi.hoisted 先于所有 import 执行，把 React 切到 development 构建；用例结束后还原。
const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});

import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterAll, beforeEach, describe, expect, it, vi } from "vitest";

import { ToastProvider } from "@/components/ui/Toast";
import { setLang } from "@/i18n";
import { api } from "@/lib/api";

import { MyProfilePage } from "./profile";

vi.mock("@/lib/api", () => ({
  api: vi.fn(() => Promise.resolve({})),
}));

vi.mock("@/lib/auth", () => ({
  useAuth: () => ({ id: 1, username: "alice", email: "alice@example.com", role: "user" }),
}));

function renderPage() {
  return render(
    <ToastProvider>
      <MyProfilePage />
    </ToastProvider>,
  );
}

describe("MyProfilePage", () => {
  afterAll(() => {
    process.env.NODE_ENV = ORIGINAL_NODE_ENV;
  });

  beforeEach(() => {
    setLang("en");
    vi.mocked(api).mockClear();
  });

  it("shows the signed-in email and changes the password", async () => {
    renderPage();

    expect(await screen.findByText("alice@example.com")).toBeTruthy();
    fireEvent.change(screen.getByLabelText("Current password"), { target: { value: "old-password" } });
    fireEvent.change(screen.getByLabelText(/^New password/), { target: { value: "new-password" } });
    fireEvent.click(screen.getByRole("button", { name: "Change password" }));

    await waitFor(() => expect(api).toHaveBeenCalledTimes(1));
    expect(api).toHaveBeenCalledWith("/api/user/password", expect.objectContaining({ method: "PUT" }));
    const body = JSON.parse(String(vi.mocked(api).mock.calls[0][1]?.body)) as Record<string, string>;
    expect(body).toEqual({ current_password: "old-password", new_password: "new-password" });

    expect(await screen.findByText("Password changed")).toBeTruthy();
    expect((screen.getByLabelText("Current password") as HTMLInputElement).value).toBe("");
    expect((screen.getByLabelText(/^New password/) as HTMLInputElement).value).toBe("");
  });

  it("shows the gateway error message when the change is rejected", async () => {
    vi.mocked(api).mockRejectedValueOnce(new Error("invalid current password"));
    renderPage();

    fireEvent.change(await screen.findByLabelText("Current password"), { target: { value: "wrong-password" } });
    fireEvent.change(screen.getByLabelText(/^New password/), { target: { value: "new-password" } });
    fireEvent.click(screen.getByRole("button", { name: "Change password" }));

    expect(await screen.findByText("invalid current password")).toBeTruthy();
  });
});
