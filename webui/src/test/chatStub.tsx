import { forwardRef, useImperativeHandle, useRef, type ReactNode } from "react";

export interface ChatMessageContent {
  type: string;
  data?: unknown;
}

/** ChatMessage 是 @tdesign-react/chat 的 Vitest 轻量替身：渲染 light DOM 供 Testing Library 查询。 */
export function ChatMessage({
  role = "assistant",
  placement = "left",
  variant = "text",
  content = [],
  children,
}: {
  id?: string;
  role?: "user" | "assistant" | "system";
  placement?: "left" | "right";
  variant?: string;
  content?: ChatMessageContent[];
  actions?: unknown;
  children?: ReactNode;
}) {
  return (
    <div data-chat-message={role} data-placement={placement} data-variant={variant}>
      {children ??
        content.map((item, index) => (
          <span key={index} data-content-type={item.type}>
            {typeof item.data === "string" ? item.data : null}
          </span>
        ))}
    </div>
  );
}

export interface ChatSenderHandle {
  focus: () => void;
  blur: () => void;
}

/** ChatSender 是 @tdesign-react/chat 的 Vitest 轻量替身：镜像受控 value 与 Enter 发送/停止行为。 */
export const ChatSender = forwardRef<
  ChatSenderHandle,
  {
    value?: string;
    placeholder?: string;
    disabled?: boolean;
    loading?: boolean;
    sendBtnDisabled?: boolean | ((value: string) => boolean);
    onChange?: (e: { detail: string }) => void;
    onSend?: (e: { detail: { value: string; attachments?: unknown[] } }) => void;
    onStop?: (e: { detail: string }) => void;
    children?: ReactNode;
  }
>(function ChatSender(
  { value = "", placeholder, disabled, loading, sendBtnDisabled, onChange, onSend, onStop, children },
  ref,
) {
  const textareaRef = useRef<HTMLTextAreaElement>(null);
  useImperativeHandle(ref, () => ({
    focus: () => textareaRef.current?.focus(),
    blur: () => textareaRef.current?.blur(),
  }), []);
  const blocked = typeof sendBtnDisabled === "function" ? sendBtnDisabled(value) : Boolean(sendBtnDisabled);
  return (
    <div data-chat-sender="" data-loading={loading ? "true" : "false"}>
      <textarea
        ref={textareaRef}
        placeholder={placeholder}
        disabled={disabled}
        value={value}
        onChange={(e) => onChange?.({ detail: e.target.value })}
        onKeyDown={(e) => {
          if (e.key !== "Enter" || e.shiftKey || e.nativeEvent.isComposing) return;
          e.preventDefault();
          if (loading) {
            onStop?.({ detail: value });
            return;
          }
          if (!disabled && !blocked && value.trim() !== "") onSend?.({ detail: { value } });
        }}
      />
      {children}
    </div>
  );
});

export function ChatList({ children }: { children?: ReactNode }) {
  return <div data-chat-list="">{children}</div>;
}
