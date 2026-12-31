import { useEffect, useRef } from "react";

import { hasOpenTdOverlay } from "@/components/td/overlayStack";

// 模块级模态栈：嵌套弹窗只允许栈顶响应 Esc，避免一次按键把父子弹窗一起关掉。
const modalStack: symbol[] = [];
// 首个弹窗打开时的原始 overflow；整栈清空时统一恢复，避免嵌套关闭顺序把滚动锁写坏。
let originalOverflow: string | null = null;

/**
 * useModalA11y 统一模态层的键盘与焦点行为：Esc 关闭、打开时聚焦面板、
 * 关闭后把焦点还给触发元素、并锁住背景滚动。
 */
export function useModalA11y<T extends HTMLElement>(open: boolean, onClose: () => void) {
  const ref = useRef<T>(null);
  const close = useRef(onClose);
  close.current = onClose;

  useEffect(() => {
    if (!open) return;
    const token = Symbol("modal");
    modalStack.push(token);
    const previous = document.activeElement as HTMLElement | null;
    if (modalStack.length === 1) originalOverflow = document.body.style.overflow;
    document.body.style.overflow = "hidden";
    ref.current?.focus();

    const onKey = (e: KeyboardEvent) => {
      if (e.key !== "Escape") return;
      // 新 TDesign 弹层通过 Portal 挂在 body 且 z-index（1500+）高于旧弹层（z-40/50），
      // 存在打开态新弹层时 Esc 交给新弹层处理，避免一次按键同时关闭新旧两层。
      if (hasOpenTdOverlay()) return;
      if (modalStack[modalStack.length - 1] !== token) return;
      close.current();
    };
    window.addEventListener("keydown", onKey);
    return () => {
      window.removeEventListener("keydown", onKey);
      const index = modalStack.lastIndexOf(token);
      if (index !== -1) modalStack.splice(index, 1);
      // 仅栈清空时恢复一次原始滚动值，避免嵌套弹窗关闭顺序导致滚动被误锁/误解锁
      if (modalStack.length === 0 && originalOverflow !== null) {
        document.body.style.overflow = originalOverflow;
        originalOverflow = null;
      }
      if (previous?.isConnected) previous.focus();
    };
  }, [open]);

  return ref;
}
