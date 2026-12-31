import { useEffect } from "react";

// 模块级计数：跟踪当前打开态的本重构 TDesign 弹层（Drawer/Dialog 适配器）。
// 旧 useModalA11y 的 Esc 处理据此让位给视觉层级更高的新弹层，避免一次 Esc 关两层。
let openCount = 0;

export function acquireTdOverlay(): () => void {
  openCount += 1;
  let released = false;
  return () => {
    if (!released) {
      released = true;
      openCount = Math.max(0, openCount - 1);
    }
  };
}

export function hasOpenTdOverlay(): boolean {
  return openCount > 0;
}

export function useTdOverlayRegistration(open: boolean): void {
  useEffect(() => {
    if (!open) return;
    return acquireTdOverlay();
  }, [open]);
}
