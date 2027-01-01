// 本环境 NODE_ENV=production 会加载 React 生产构建，@testing-library/react 的 act 不可用。
// vi.hoisted 先把 React 切到 development 构建；用例结束后还原。
const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});

import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterAll, afterEach, describe, expect, it, vi } from "vitest";
import { ChatMessage, ChatSender } from "@tdesign-react/chat";

describe("chatStub", () => {
  afterAll(() => {
    process.env.NODE_ENV = ORIGINAL_NODE_ENV;
  });
  afterEach(cleanup);
  it("ChatMessage 渲染 content 文本或 children", () => {
    render(<ChatMessage role="user" content={[{ type: "text", data: "hi" }]} />);
    expect(screen.getByText("hi")).toBeTruthy();
    expect(document.querySelector('[data-chat-message="user"]')).toBeTruthy();
  });
  it("ChatSender 受控 value/onChange/Enter 发送/loading 停止/禁用", () => {
    const onChange = vi.fn();
    const onSend = vi.fn();
    const onStop = vi.fn();
    const { rerender } = render(<ChatSender value="hello" placeholder="p" onChange={onChange} onSend={onSend} onStop={onStop} />);
    const ta = screen.getByPlaceholderText("p") as HTMLTextAreaElement;
    fireEvent.change(ta, { target: { value: "hey" } });
    expect(onChange).toHaveBeenCalledWith({ detail: "hey" });
    fireEvent.keyDown(ta, { key: "Enter", code: "Enter" });
    expect(onSend).toHaveBeenCalledWith({ detail: { value: "hello" } });
    rerender(<ChatSender value="hello" placeholder="p" loading onChange={onChange} onSend={onSend} onStop={onStop} />);
    fireEvent.keyDown(ta, { key: "Enter", code: "Enter" });
    expect(onStop).toHaveBeenCalledWith({ detail: "hello" });
    rerender(<ChatSender value="hello" placeholder="p" sendBtnDisabled onChange={onChange} onSend={onSend} onStop={onStop} />);
    fireEvent.keyDown(ta, { key: "Enter", code: "Enter" });
    expect(onSend).toHaveBeenCalledTimes(1);
  });
  it("ChatSender ref focus() 聚焦 textarea", () => {
    const ref = { current: null as { focus: () => void } | null };
    render(<ChatSender ref={ref as never} placeholder="p" />);
    ref.current?.focus();
    expect(document.activeElement).toBe(screen.getByPlaceholderText("p"));
  });
});
