import { useEffect, useMemo } from "react";

// 模块级栈：跟踪当前打开态的本重构 TDesign 弹层（Drawer/Dialog 适配器）。
// hasOpenTdOverlay 供 useFullscreenEsc 让位；isTopTdOverlay 供焦点落出弹层时的 Esc 兜底只关最上层。
const overlayStack: symbol[] = [];

export function acquireTdOverlay(token: symbol = Symbol("td-overlay")): () => void {
  overlayStack.push(token);
  let released = false;
  return () => {
    if (!released) {
      released = true;
      const index = overlayStack.indexOf(token);
      if (index !== -1) overlayStack.splice(index, 1);
    }
  };
}

export function hasOpenTdOverlay(): boolean {
  return overlayStack.length > 0;
}

export function isTopTdOverlay(token: symbol): boolean {
  return overlayStack[overlayStack.length - 1] === token;
}

export function useTdOverlayRegistration(open: boolean): symbol | null {
  const token = useMemo(() => Symbol("td-overlay"), []);
  useEffect(() => {
    if (!open) return;
    return acquireTdOverlay(token);
  }, [open, token]);
  return open ? token : null;
}
