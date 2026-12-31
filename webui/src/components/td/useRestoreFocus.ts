import { useEffect, useRef } from "react";

// useRestoreFocus 在 open 变 true 时记录触发元素并聚焦弹层面板，
// 在 open 变 false 或卸载时把焦点还给仍挂在 DOM 上的触发元素。
export function useRestoreFocus(open: boolean, getTarget: () => HTMLElement | null): void {
  const previousFocusRef = useRef<HTMLElement | null>(null);
  const getTargetRef = useRef(getTarget);
  getTargetRef.current = getTarget;

  useEffect(() => {
    if (!open) return;
    previousFocusRef.current = (document.activeElement as HTMLElement | null) ?? null;
    getTargetRef.current()?.focus();

    return () => {
      const prev = previousFocusRef.current;
      if (prev && prev.isConnected) prev.focus();
      previousFocusRef.current = null;
    };
  }, [open]);
}
