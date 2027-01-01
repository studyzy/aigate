import { useEffect, useRef } from "react";

import { isTopTdOverlay } from "./overlayStack";

// TDesign 的 Esc 监听挂在弹层根（.t-dialog__ctx / .t-drawer）的 onKeyDown 上；
// 当焦点落到 document.body（或弹层根之外）时按键到不了根，需要在 window 上兜底。
// 仅在栈顶且事件目标与当前焦点都不在任何弹层根内时触发，避免与 TDesign 根处理重复关闭。
export function useOverlayEscFallback(open: boolean, overlayToken: symbol | null, onClose: () => void): void {
  const onCloseRef = useRef(onClose);
  onCloseRef.current = onClose;

  useEffect(() => {
    if (!open || !overlayToken) return;
    const insideOverlay = (el: EventTarget | null): boolean =>
      Boolean((el as HTMLElement | null)?.closest?.(".t-drawer, .t-dialog__ctx"));
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== "Escape" || e.defaultPrevented) return;
      if (!isTopTdOverlay(overlayToken)) return;
      if (insideOverlay(e.target) || insideOverlay(document.activeElement)) return;
      onCloseRef.current();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [open, overlayToken]);
}
