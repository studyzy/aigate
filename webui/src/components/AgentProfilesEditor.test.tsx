// 本环境 NODE_ENV=production 会加载 React 生产构建，@testing-library/react 的 act 不可用。
const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});

import "@testing-library/jest-dom/vitest";

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterAll, afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type { AgentProfile } from "@/api/types";
import { ToastProvider } from "@/components/ui/Toast";
import { setLang } from "@/i18n";
import { zhCN } from "@/i18n/zh-CN";
import { api } from "@/lib/api";
import { rasterizeImageFileToIcon } from "@/lib/iconUpload";

import { AgentProfilesEditor } from "./AgentProfilesEditor";

vi.mock("@/lib/api", () => ({ api: vi.fn() }));

vi.mock("@/lib/iconUpload", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/lib/iconUpload")>();
  return {
    ...actual,
    rasterizeImageFileToIcon: vi.fn(),
  };
});

function renderEditor(props?: { suggestedNames?: string[] }) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  return render(
    <QueryClientProvider client={client}>
      <ToastProvider>
        <AgentProfilesEditor {...props} />
      </ToastProvider>
    </QueryClientProvider>,
  );
}

function brandIconOf(row: HTMLElement): string | null {
  return row.querySelector("[data-brand-icon]")?.getAttribute("data-brand-icon") ?? null;
}

function previewIconOf(index: number): string | null {
  return brandIconOf(screen.getAllByTestId("agent-profile-row")[index]);
}

function parsePutBody(callIndex: number): { profiles: AgentProfile[] } {
  const call = vi.mocked(api).mock.calls.filter(([path]) => path === "/admin/settings/agent-profiles")[callIndex];
  return JSON.parse(String(call?.[1]?.body)) as { profiles: AgentProfile[] };
}

describe("AgentProfilesEditor", () => {
  afterAll(() => {
    process.env.NODE_ENV = ORIGINAL_NODE_ENV;
  });

  afterEach(() => {
    cleanup();
  });

  beforeEach(() => {
    setLang("zh-CN");
    vi.mocked(api).mockReset();
    vi.mocked(rasterizeImageFileToIcon).mockReset();
    vi.mocked(api).mockImplementation(async (path, init) => {
      if (path === "/api/user/agent-icons") {
        return { profiles: [{ name: "hermes", icon: "builtin:pi" }] };
      }
      if (path === "/admin/settings/agent-profiles" && init?.method === "PUT") {
        const parsed = JSON.parse(String(init.body)) as { profiles: AgentProfile[] };
        return { profiles: parsed.profiles };
      }
      throw new Error("unexpected api call: " + path);
    });
  });

  it("loads initial profiles from GET /api/user/agent-icons and renders icon preview", async () => {
    renderEditor();

    const rows = await screen.findAllByTestId("agent-profile-row");
    expect(rows).toHaveLength(1);
    expect((screen.getAllByTestId("agent-profile-name")[0] as HTMLInputElement).value).toBe("hermes");
    expect(previewIconOf(0)).toBe("pi");
  });

  it("adds a row, picks a filtered builtin icon for preview and flags duplicate names", async () => {
    renderEditor();
    await screen.findAllByTestId("agent-profile-row");

    fireEvent.click(screen.getByTestId("agent-profile-add"));
    expect(screen.getAllByTestId("agent-profile-row")).toHaveLength(2);

    const newName = screen.getAllByTestId("agent-profile-name")[1];
    fireEvent.change(newName, { target: { value: "openclaw" } });

    fireEvent.click(screen.getAllByTestId("agent-profile-builtin")[1]);
    fireEvent.change(screen.getByTestId("agent-profile-builtin-search"), { target: { value: "codex" } });
    fireEvent.click(screen.getByTestId("agent-profile-builtin-option-codex"));

    expect(previewIconOf(1)).toBe("codex");
    expect(screen.queryByTestId("agent-profile-builtin-search")).toBeNull();

    // 重复名称（含大小写与首尾空格差异）提示并禁用保存
    fireEvent.change(screen.getAllByTestId("agent-profile-name")[1], { target: { value: " Hermes " } });
    expect(await screen.findByText(zhCN["agentIdentify.duplicateAgent"])).toBeInTheDocument();
    expect(screen.getByTestId("agent-profile-save")).toBeDisabled();

    fireEvent.change(screen.getAllByTestId("agent-profile-name")[1], { target: { value: "openclaw" } });
    expect(screen.queryByText(zhCN["agentIdentify.duplicateAgent"])).toBeNull();
    expect(screen.getByTestId("agent-profile-save")).toBeEnabled();
  });

  it("saves clean profiles via PUT, skips empty name/icon rows and syncs server response", async () => {
    vi.mocked(api).mockImplementation(async (path, init) => {
      if (path === "/api/user/agent-icons") {
        return { profiles: [{ name: "hermes", icon: "builtin:pi" }] };
      }
      if (path === "/admin/settings/agent-profiles" && init?.method === "PUT") {
        // 模拟服务端落库后返回的干净数组（过滤掉空 icon 行）
        return { profiles: [{ name: "hermes", icon: "builtin:pi" }] };
      }
      throw new Error("unexpected api call: " + path);
    });

    renderEditor();
    await screen.findAllByTestId("agent-profile-row");

    // 空行（无 name、无 icon）不应出现在提交体里
    fireEvent.click(screen.getByTestId("agent-profile-add"));

    fireEvent.click(screen.getByTestId("agent-profile-save"));

    await waitFor(() => {
      const putCalls = vi.mocked(api).mock.calls.filter(([p, i]) => p === "/admin/settings/agent-profiles" && i?.method === "PUT");
      expect(putCalls.length).toBeGreaterThanOrEqual(1);
    });
    expect(parsePutBody(0)).toEqual({
      profiles: [{ name: "hermes", icon: "builtin:pi" }],
    });

    // onSuccess 用服务端返回 data.profiles 回填 draft（清掉本地空草稿行）
    await waitFor(() => {
      expect(screen.getAllByTestId("agent-profile-row")).toHaveLength(1);
    });
    expect(await screen.findByText(zhCN["common.saved"])).toBeInTheDocument();
  });

  it("saves non-empty trimmed name and icon when adding and configuring a new row", async () => {
    renderEditor();
    await screen.findAllByTestId("agent-profile-row");

    fireEvent.click(screen.getByTestId("agent-profile-add"));
    fireEvent.change(screen.getAllByTestId("agent-profile-name")[1], { target: { value: " openclaw " } });
    fireEvent.click(screen.getAllByTestId("agent-profile-builtin")[1]);
    fireEvent.change(screen.getByTestId("agent-profile-builtin-search"), { target: { value: "codex" } });
    fireEvent.click(screen.getByTestId("agent-profile-builtin-option-codex"));

    fireEvent.click(screen.getByTestId("agent-profile-save"));
    await waitFor(() => {
      const putCalls = vi.mocked(api).mock.calls.filter(([p, i]) => p === "/admin/settings/agent-profiles" && i?.method === "PUT");
      expect(putCalls).toHaveLength(1);
    });
    expect(parsePutBody(0)).toEqual({
      profiles: [
        { name: "hermes", icon: "builtin:pi" },
        { name: "openclaw", icon: "builtin:codex" },
      ],
    });
  });

  it("rasterizes uploaded image to PNG data URI, clears file input, and saves it", async () => {
    const dataUri = "data:image/png;base64,iVBORw0KGgo=";
    vi.mocked(rasterizeImageFileToIcon).mockResolvedValueOnce(dataUri);

    renderEditor();
    await screen.findAllByTestId("agent-profile-row");

    const fileInput = screen.getAllByTestId("agent-profile-upload")[0] as HTMLInputElement;
    expect(fileInput.accept).toBe("image/png,image/jpeg,image/webp,image/svg+xml");
    const file = new File(["fake-bytes"], "logo.png", { type: "image/png" });
    fireEvent.change(fileInput, { target: { files: [file] } });

    await waitFor(() => {
      expect(previewIconOf(0)).toBe("custom");
    });
    expect(vi.mocked(rasterizeImageFileToIcon)).toHaveBeenCalledWith(file);
    expect(fileInput.value).toBe("");

    fireEvent.click(screen.getByTestId("agent-profile-save"));
    await waitFor(() => {
      expect(parsePutBody(0)).toEqual({
        profiles: [{ name: "hermes", icon: dataUri }],
      });
    });
  });

  it("toasts iconUploadFailed and keeps existing icon when upload processing fails", async () => {
    vi.mocked(rasterizeImageFileToIcon).mockRejectedValueOnce(new Error("canvas failed"));

    renderEditor();
    await screen.findAllByTestId("agent-profile-row");

    const fileInput = screen.getAllByTestId("agent-profile-upload")[0];
    fireEvent.change(fileInput, { target: { files: [new File(["x"], "bad.svg", { type: "image/svg+xml" })] } });

    expect(await screen.findByText(zhCN["agentIdentify.iconUploadFailed"])).toBeInTheDocument();
    expect(previewIconOf(0)).toBe("pi");
  });

  it("keeps save disabled and never issues PUT while initial GET is pending", async () => {
    vi.mocked(api).mockImplementation((path: string, init?: RequestInit) => {
      if (path === "/api/user/agent-icons") {
        return new Promise(() => {});
      }
      if (path === "/admin/settings/agent-profiles" && init?.method === "PUT") {
        return Promise.resolve({ profiles: [] });
      }
      return Promise.reject(new Error("unexpected api call: " + path));
    });

    renderEditor();
    const saveBtn = screen.getByTestId("agent-profile-save");
    expect(saveBtn).toBeDisabled();
    fireEvent.click(saveBtn);
    fireEvent.click(screen.getByTestId("agent-profile-add"));
    fireEvent.click(saveBtn);
    await new Promise((resolve) => setTimeout(resolve, 20));
    const putCalls = vi.mocked(api).mock.calls.filter(([, init]) => init?.method === "PUT");
    expect(putCalls).toHaveLength(0);
  });

  it("shows error and keeps save disabled with no PUT when initial GET rejects", async () => {
    vi.mocked(api).mockImplementation((path: string, init?: RequestInit) => {
      if (path === "/api/user/agent-icons") {
        return Promise.reject(new Error("500 icons unavailable"));
      }
      if (path === "/admin/settings/agent-profiles" && init?.method === "PUT") {
        return Promise.resolve({ profiles: [] });
      }
      return Promise.reject(new Error("unexpected api call: " + path));
    });

    renderEditor();
    expect(await screen.findByRole("alert")).toHaveTextContent("500 icons unavailable");
    const saveBtn = screen.getByTestId("agent-profile-save");
    expect(saveBtn).toBeDisabled();
    fireEvent.click(screen.getByTestId("agent-profile-add"));
    expect(screen.getByTestId("agent-profile-save")).toBeDisabled();
    fireEvent.click(screen.getByTestId("agent-profile-save"));
    await new Promise((resolve) => setTimeout(resolve, 20));
    const putCalls = vi.mocked(api).mock.calls.filter(([, init]) => init?.method === "PUT");
    expect(putCalls).toHaveLength(0);
  });

  it("normalizes saved profile name to trimmed lowercase canonical form", async () => {
    renderEditor();
    await screen.findAllByTestId("agent-profile-row");

    fireEvent.change(screen.getAllByTestId("agent-profile-name")[0], { target: { value: " OpenClaw " } });
    fireEvent.click(screen.getByTestId("agent-profile-add"));
    fireEvent.change(screen.getAllByTestId("agent-profile-name")[1], { target: { value: " Hermes-Dev " } });
    fireEvent.click(screen.getAllByTestId("agent-profile-builtin")[1]);
    fireEvent.click(screen.getByTestId("agent-profile-builtin-option-codex"));

    fireEvent.click(screen.getByTestId("agent-profile-save"));
    await waitFor(() => {
      expect(vi.mocked(api).mock.calls.filter(([p, i]) => p === "/admin/settings/agent-profiles" && i?.method === "PUT")).toHaveLength(1);
    });
    expect(parsePutBody(0)).toEqual({
      profiles: [
        { name: "openclaw", icon: "builtin:pi" },
        { name: "hermes-dev", icon: "builtin:codex" },
      ],
    });
  });

  it("closes builtin picker panel when deleting any row so it never shifts onto another row", async () => {
    vi.mocked(api).mockImplementation(async (path: string) => {
      if (path === "/api/user/agent-icons") {
        return {
          profiles: [
            { name: "hermes", icon: "builtin:pi" },
            { name: "codex", icon: "builtin:codex" },
          ],
        };
      }
      throw new Error("unexpected api call: " + path);
    });
    renderEditor();
    await screen.findAllByTestId("agent-profile-row");
    expect(screen.getAllByTestId("agent-profile-row")).toHaveLength(2);

    fireEvent.click(screen.getAllByTestId("agent-profile-builtin")[1]);
    expect(screen.getByTestId("agent-profile-builtin-panel")).toBeTruthy();

    fireEvent.click(screen.getAllByTestId("agent-profile-remove")[0]);
    expect(screen.getAllByTestId("agent-profile-row")).toHaveLength(1);
    expect(screen.queryByTestId("agent-profile-builtin-panel")).toBeNull();
  });

  it("removes rows and passes suggestedNames to the name datalist", async () => {
    renderEditor({ suggestedNames: ["openclaw", "hermes"] });
    await screen.findAllByTestId("agent-profile-row");

    const nameInput = screen.getAllByTestId("agent-profile-name")[0];
    const listId = nameInput.getAttribute("list");
    expect(listId).toBeTruthy();
    const options = Array.from(document.querySelectorAll(`datalist[id="${listId}"] option`)).map((o) => o.getAttribute("value"));
    expect(options).toEqual(["openclaw", "hermes"]);

    fireEvent.click(screen.getByTestId("agent-profile-remove"));
    await waitFor(() => {
      expect(screen.queryAllByTestId("agent-profile-row")).toHaveLength(0);
    });
    expect(screen.getByText(zhCN["agentIdentify.emptyProfiles"])).toBeInTheDocument();
  });
});
