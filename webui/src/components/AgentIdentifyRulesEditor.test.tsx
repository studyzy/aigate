// 本环境 NODE_ENV=production 会加载 React 生产构建，@testing-library/react 的 act 不可用。
const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});

import "@testing-library/jest-dom/vitest";

import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { useState } from "react";
import { afterAll, afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type { AgentIdentifyRule } from "@/api/types";
import { setLang } from "@/i18n";
import { zhCN } from "@/i18n/zh-CN";
import { OPENCLAW_PROMPT_RULE, HERMES_PROMPT_RULE } from "@/lib/agentTestInput";

import { AgentIdentifyRulesEditor } from "./AgentIdentifyRulesEditor";

function Controlled({
  initial,
  onChange,
  onSave,
  saving,
  initialIcons = {},
}: {
  initial: AgentIdentifyRule[];
  onChange: (next: AgentIdentifyRule[]) => void;
  onSave?: () => void;
  saving?: boolean;
  initialIcons?: Record<string, string>;
}) {
  const [value, setValue] = useState(initial);
  const [icons, setIcons] = useState<Record<string, string>>(initialIcons);
  return (
    <AgentIdentifyRulesEditor
      value={value}
      onChange={(next) => {
        onChange(next);
        setValue(next);
      }}
      icons={icons}
      onIconChange={(name, icon) => {
        setIcons((prev) => {
          const next = { ...prev };
          if (icon) next[name] = icon;
          else delete next[name];
          return next;
        });
      }}
      onSave={onSave}
      saving={saving}
    />
  );
}

const catchAll: AgentIdentifyRule = { source: "header", header: "User-Agent", pattern: "^([^/;(\\s]+)" };

function rowBrandIcon(index: number): string | null {
  return (
    screen.getAllByTestId("agent-identify-rule-row")[index].querySelector("[data-brand-icon]")?.getAttribute("data-brand-icon") ??
    null
  );
}

describe("AgentIdentifyRulesEditor", () => {
  afterAll(() => {
    process.env.NODE_ENV = ORIGINAL_NODE_ENV;
  });

  afterEach(() => {
    cleanup();
  });

  beforeEach(() => {
    setLang("zh-CN");
  });

  it("shows header input only for header rules and clears header when switching to system_prompt", () => {
    const initial: AgentIdentifyRule[] = [
      { source: "header", header: "User-Agent", pattern: "^codex" },
      { source: "system_prompt", pattern: "^You are", name: "openclaw" },
    ];
    const onChange = vi.fn();
    render(<Controlled initial={initial} onChange={onChange} />);

    expect(screen.getAllByTestId("agent-identify-rule-row")).toHaveLength(2);
    expect(screen.getAllByTestId("agent-identify-index").map((el) => el.textContent)).toEqual(["1", "2"]);
    expect(screen.getAllByTestId("agent-identify-header")).toHaveLength(1);
    expect(screen.getAllByTestId("agent-identify-pattern")[0]).toHaveClass("font-mono");

    const sources = screen.getAllByTestId("agent-identify-source") as HTMLSelectElement[];
    fireEvent.change(sources[0], { target: { value: "system_prompt" } });

    expect(onChange).toHaveBeenCalledTimes(1);
    const next = onChange.mock.calls[0][0] as AgentIdentifyRule[];
    expect(next[0].source).toBe("system_prompt");
    expect(next[0].header ?? "").toBe("");
    expect(screen.queryAllByTestId("agent-identify-header")).toHaveLength(0);

    fireEvent.change(screen.getAllByTestId("agent-identify-source")[1], { target: { value: "header" } });
    expect(onChange).toHaveBeenLastCalledWith([
      expect.objectContaining({ source: "system_prompt" }),
      expect.objectContaining({ source: "header" }),
    ]);
  });

  it("edits header, pattern and provides common header suggestions via datalist", () => {
    const onChange = vi.fn();
    render(<Controlled initial={[catchAll]} onChange={onChange} />);

    const headerInput = screen.getByTestId("agent-identify-header");
    const listId = headerInput.getAttribute("list");
    expect(listId).toBeTruthy();
    const options = Array.from(document.querySelectorAll(`datalist[id="${listId}"] option`)).map((o) => o.getAttribute("value"));
    expect(options).toEqual(expect.arrayContaining(["User-Agent", "X-Agent", "X-Client-Name"]));

    fireEvent.change(headerInput, { target: { value: "X-Agent" } });
    expect(onChange).toHaveBeenLastCalledWith([expect.objectContaining({ header: "X-Agent" })]);

    fireEvent.change(screen.getByTestId("agent-identify-pattern"), { target: { value: "^hermes" } });
    expect(onChange).toHaveBeenLastCalledWith([expect.objectContaining({ pattern: "^hermes" })]);
  });

  it("moves rules up and down and disables out-of-range moves", () => {
    const initial: AgentIdentifyRule[] = [
      { source: "header", header: "User-Agent", pattern: "^a", name: "a" },
      { source: "header", header: "User-Agent", pattern: "^b", name: "b" },
      { source: "header", header: "User-Agent", pattern: "^c", name: "c" },
    ];
    const onChange = vi.fn();
    render(<Controlled initial={initial} onChange={onChange} />);

    const ups = screen.getAllByTestId("agent-identify-up");
    const downs = screen.getAllByTestId("agent-identify-down");
    expect(ups[0]).toBeDisabled();
    expect(downs[2]).toBeDisabled();
    expect(ups[1]).toBeEnabled();

    fireEvent.click(ups[1]);
    expect(onChange).toHaveBeenLastCalledWith([initial[1], initial[0], initial[2]]);

    // 当前顺序为 [b, a, c]，把第 0 行 b 下移即还原为 [a, b, c]
    fireEvent.click(screen.getAllByTestId("agent-identify-down")[0]);
    expect(onChange).toHaveBeenLastCalledWith([initial[0], initial[1], initial[2]]);
  });

  it("appends default header rule and inserts presets before the catch-all rule", () => {
    const initial: AgentIdentifyRule[] = [
      { source: "header", header: "User-Agent", pattern: "^codex" },
      catchAll,
    ];
    const onChange = vi.fn();
    render(<Controlled initial={initial} onChange={onChange} />);

    fireEvent.click(screen.getByTestId("agent-identify-add"));
    let next = onChange.mock.calls.at(-1)![0] as AgentIdentifyRule[];
    expect(next).toHaveLength(3);
    expect(next[2]).toMatchObject({ source: "header" });

    // 重新用固定初始列表验证预置插入位置
    cleanup();
    const onPresetChange = vi.fn();
    render(<Controlled initial={initial} onChange={onPresetChange} />);
    fireEvent.click(screen.getByTestId("agent-identify-add-openclaw"));
    next = onPresetChange.mock.calls.at(-1)![0] as AgentIdentifyRule[];
    expect(next).toHaveLength(3);
    expect(next[0]).toEqual(initial[0]);
    expect(next[1]).toEqual(OPENCLAW_PROMPT_RULE);
    expect(next[2]).toEqual(catchAll);

    // 重复添加同 name 的预置规则直接跳过
    fireEvent.click(screen.getByTestId("agent-identify-add-openclaw"));
    expect(onPresetChange).toHaveBeenCalledTimes(1);

    // 预置规则统一插入到兜底规则前，后插入的 Hermes 落在 OpenClaw 之后、兜底之前
    fireEvent.click(screen.getByTestId("agent-identify-add-hermes"));
    next = onPresetChange.mock.calls.at(-1)![0] as AgentIdentifyRule[];
    expect(next[1]).toEqual(OPENCLAW_PROMPT_RULE);
    expect(next[2]).toEqual(HERMES_PROMPT_RULE);
    expect(next[3]).toEqual(catchAll);
  });

  it("keeps non-empty name and omits name key when cleared", () => {
    const initial: AgentIdentifyRule[] = [{ source: "header", header: "User-Agent", pattern: "^(codex)" }];
    const onChange = vi.fn();
    render(<Controlled initial={initial} onChange={onChange} />);

    const nameInput = screen.getByTestId("agent-identify-name");
    fireEvent.change(nameInput, { target: { value: "myagent" } });
    let last = (onChange.mock.calls.at(-1)![0] as AgentIdentifyRule[])[0];
    expect(last.name).toBe("myagent");
    expect(screen.getByTestId("agent-identify-icon")).toBeInTheDocument();

    fireEvent.change(screen.getByTestId("agent-identify-name"), { target: { value: "" } });
    last = (onChange.mock.calls.at(-1)![0] as AgentIdentifyRule[])[0];
    expect("name" in last).toBe(false);
    expect(last).toEqual({ source: "header", header: "User-Agent", pattern: "^(codex)" });
    expect(screen.queryByTestId("agent-identify-icon")).toBeNull();
    expect(screen.getByTestId("agent-identify-icon-placeholder")).toHaveTextContent(
      zhCN["agentIdentify.iconNameRequired"],
    );
  });

  it("renders icon picker only for named rules and updates icon without touching rules", async () => {
    const onChange = vi.fn();
    const initial: AgentIdentifyRule[] = [
      { source: "header", header: "User-Agent", pattern: "^openclaw", name: "openclaw" },
      catchAll,
    ];
    render(<Controlled initial={initial} onChange={onChange} />);

    expect(screen.getAllByTestId("agent-identify-icon")).toHaveLength(1);
    expect(screen.getByTestId("agent-identify-icon-placeholder")).toHaveTextContent(
      zhCN["agentIdentify.iconNameRequired"],
    );

    fireEvent.click(screen.getByTestId("agent-identify-icon"));
    fireEvent.click(screen.getByTestId("agent-identify-icon-option-codex"));
    await waitFor(() => expect(rowBrandIcon(0)).toBe("codex"));
    expect(onChange).not.toHaveBeenCalled();
  });

  it("shares icon across duplicate agent names and shows shared hint", async () => {
    const initial: AgentIdentifyRule[] = [
      { source: "header", header: "User-Agent", pattern: "^a", name: "codebuddy-code" },
      { source: "header", header: "User-Agent", pattern: "^b", name: "codebuddy-code" },
    ];
    render(
      <Controlled initial={initial} onChange={vi.fn()} initialIcons={{ "codebuddy-code": "builtin:pi" }} />,
    );

    expect(screen.getAllByTestId("agent-identify-shared-icon-hint")).toHaveLength(2);
    expect(rowBrandIcon(0)).toBe("pi");
    expect(rowBrandIcon(1)).toBe("pi");

    fireEvent.click(screen.getAllByTestId("agent-identify-icon")[0]);
    fireEvent.click(screen.getByTestId("agent-identify-icon-option-codex"));
    await waitFor(() => {
      expect(rowBrandIcon(0)).toBe("codex");
      expect(rowBrandIcon(1)).toBe("codex");
    });
  });

  it("removes the clicked rule and shows empty hint when no rules remain", () => {
    const onChange = vi.fn();
    render(<Controlled initial={[catchAll]} onChange={onChange} />);

    fireEvent.click(screen.getByTestId("agent-identify-remove"));
    expect(onChange).toHaveBeenLastCalledWith([]);
    expect(screen.getByText(zhCN["agentIdentify.emptyRules"])).toBeInTheDocument();
  });

  it("renders save button only when onSave is provided and disables it while saving", () => {
    const onChange = vi.fn();
    const onSave = vi.fn();
    const { rerender } = render(
      <AgentIdentifyRulesEditor
        value={[catchAll]}
        onChange={onChange}
        icons={{}}
        onIconChange={() => {}}
        onSave={onSave}
        saving={false}
      />,
    );

    const saveBtn = screen.getByTestId("agent-identify-save");
    expect(saveBtn).toHaveTextContent(zhCN["agentIdentify.saveRules"]);
    fireEvent.click(saveBtn);
    expect(onSave).toHaveBeenCalledTimes(1);

    rerender(
      <AgentIdentifyRulesEditor
        value={[catchAll]}
        onChange={onChange}
        icons={{}}
        onIconChange={() => {}}
        onSave={onSave}
        saving={true}
      />,
    );
    expect(screen.getByTestId("agent-identify-save")).toBeDisabled();

    rerender(
      <AgentIdentifyRulesEditor value={[catchAll]} onChange={onChange} icons={{}} onIconChange={() => {}} />,
    );
    expect(screen.queryByTestId("agent-identify-save")).toBeNull();
  });
});
