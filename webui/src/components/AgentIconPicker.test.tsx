// 本环境 NODE_ENV=production 会加载 React 生产构建，@testing-library/react 的 act 不可用。
const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});

import "@testing-library/jest-dom/vitest";

import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { useState } from "react";
import { afterAll, afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { ToastProvider } from "@/components/ui/Toast";
import { setLang } from "@/i18n";
import { zhCN } from "@/i18n/zh-CN";
import { resolveAgentIcon } from "@/lib/brandIcons";
import { rasterizeImageFileToIcon } from "@/lib/iconUpload";
import { changeInput, pressEscape } from "@/test/tdesign";

import { AgentIconPicker } from "./AgentIconPicker";

vi.mock("@/lib/iconUpload", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/lib/iconUpload")>();
  return {
    ...actual,
    rasterizeImageFileToIcon: vi.fn(),
  };
});

function Controlled({
  agentName = "openclaw",
  initialIcon,
  onChange,
}: {
  agentName?: string;
  initialIcon?: string;
  onChange?: (icon: string | null) => void;
}) {
  const [icon, setIcon] = useState<string | undefined>(initialIcon);
  return (
    <AgentIconPicker
      agentName={agentName}
      icon={icon}
      onChange={(next) => {
        setIcon(next ?? undefined);
        onChange?.(next);
      }}
    />
  );
}

function renderPicker(props?: { agentName?: string; initialIcon?: string; onChange?: (icon: string | null) => void }) {
  return render(
    <ToastProvider>
      <Controlled {...props} />
    </ToastProvider>,
  );
}

function brandIconOf(element: HTMLElement): string | null {
  return element.querySelector("[data-brand-icon]")?.getAttribute("data-brand-icon") ?? null;
}

describe("AgentIconPicker", () => {
  afterAll(() => {
    process.env.NODE_ENV = ORIGINAL_NODE_ENV;
  });

  afterEach(() => {
    cleanup();
  });

  beforeEach(() => {
    setLang("zh-CN");
    vi.mocked(rasterizeImageFileToIcon).mockReset();
  });

  it("shows default icon on trigger and opens dialog with large preview", async () => {
    renderPicker();
    const trigger = screen.getByTestId("agent-identify-icon");
    const defaultKey = resolveAgentIcon("openclaw").key;
    expect(trigger).toHaveAttribute("aria-label", zhCN["agentIdentify.iconButtonLabel"].replace("{name}", "openclaw"));
    expect(brandIconOf(trigger)).toBe(defaultKey);

    fireEvent.click(trigger);
    const dialog = await screen.findByRole("dialog");
    expect(dialog).toHaveAttribute(
      "aria-label",
      zhCN["agentIdentify.iconDialogTitle"].replace("{name}", "openclaw"),
    );
    expect(screen.getByTestId("agent-identify-icon-preview")).toHaveAttribute("data-brand-icon", defaultKey);
    expect(screen.getByTestId("agent-identify-icon-reset")).toBeDisabled();
    // closeBtn={true}：标题栏必须提供可访问的关闭按钮。
    expect(within(dialog).getByRole("button", { name: zhCN["common.close"] })).toBeInTheDocument();
    expect(screen.getByTestId("agent-identify-icon-close")).toBeInTheDocument();
  });

  it("filters builtin icons and applies selection without closing dialog", async () => {
    const onChange = vi.fn();
    renderPicker({ onChange });
    fireEvent.click(screen.getByTestId("agent-identify-icon"));

    await changeInput(await screen.findByTestId("agent-identify-icon-search"), "codex");
    const option = screen.getByTestId("agent-identify-icon-option-codex");
    expect(option).toBeInTheDocument();
    expect(option.querySelector("span")).toHaveClass("bg-[#ffffff]");
    expect(screen.queryByTestId("agent-identify-icon-option-pi")).toBeNull();

    fireEvent.click(screen.getByTestId("agent-identify-icon-option-codex"));
    expect(onChange).toHaveBeenCalledWith("builtin:codex");
    await waitFor(() =>
      expect(screen.getByTestId("agent-identify-icon-preview")).toHaveAttribute("data-brand-icon", "codex"),
    );
    expect(screen.getByRole("dialog")).toBeInTheDocument();
  });

  it("rasterizes uploaded image, clears file input, and keeps previous icon with toast on failure", async () => {
    const dataUri = "data:image/png;base64,iVBORw0KGgo=";
    vi.mocked(rasterizeImageFileToIcon).mockResolvedValueOnce(dataUri);
    renderPicker();
    fireEvent.click(screen.getByTestId("agent-identify-icon"));

    const input = (await screen.findByTestId("agent-identify-icon-upload")) as HTMLInputElement;
    expect(input.accept).toBe("image/png,image/jpeg,image/webp,image/svg+xml");
    const file = new File(["fake-bytes"], "logo.png", { type: "image/png" });
    fireEvent.change(input, { target: { files: [file] } });

    await waitFor(() =>
      expect(screen.getByTestId("agent-identify-icon-preview")).toHaveAttribute("data-brand-icon", "custom"),
    );
    expect(vi.mocked(rasterizeImageFileToIcon)).toHaveBeenCalledWith(file);
    expect(input.value).toBe("");

    vi.mocked(rasterizeImageFileToIcon).mockRejectedValueOnce(new Error("canvas failed"));
    fireEvent.change(input, { target: { files: [new File(["x"], "bad.svg", { type: "image/svg+xml" })] } });

    expect(await screen.findByText(zhCN["agentIdentify.iconUploadFailed"])).toBeInTheDocument();
    expect(screen.getByTestId("agent-identify-icon-preview")).toHaveAttribute("data-brand-icon", "custom");
  });

  it("restores default icon and disables reset", async () => {
    const onChange = vi.fn();
    renderPicker({ initialIcon: "builtin:codex", onChange });
    fireEvent.click(screen.getByTestId("agent-identify-icon"));

    const reset = await screen.findByTestId("agent-identify-icon-reset");
    expect(reset).toBeEnabled();
    fireEvent.click(reset);
    expect(onChange).toHaveBeenCalledWith(null);
    await waitFor(() =>
      expect(screen.getByTestId("agent-identify-icon-preview")).toHaveAttribute(
        "data-brand-icon",
        resolveAgentIcon("openclaw").key,
      ),
    );
    await waitFor(() => expect(screen.getByTestId("agent-identify-icon-reset")).toBeDisabled());
  });

  it("closes dialog with done button and Escape", async () => {
    renderPicker();
    fireEvent.click(screen.getByTestId("agent-identify-icon"));
    fireEvent.click(await screen.findByTestId("agent-identify-icon-done"));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());

    fireEvent.click(screen.getByTestId("agent-identify-icon"));
    expect(await screen.findByRole("dialog")).toBeInTheDocument();
    await pressEscape();
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  });
});
