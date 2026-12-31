import { useEffect, useRef } from "react";

import { hasOpenTdOverlay } from "@/components/td/overlayStack";

export function useFullscreenEsc(active: boolean, onExit: () => void): void {
  const onExitRef = useRef(onExit);
  onExitRef.current = onExit;

  useEffect(() => {
    if (!active) return;
    const prevOverflow = document.body.style.overflow;
    const prevFocus = (document.activeElement as HTMLElement | null) ?? null;
    document.body.style.overflow = "hidden";

    const onKey = (e: KeyboardEvent) => {
      if (e.key !== "Escape") return;
      // 已有 TDesign 弹层打开时让位：避免全屏助手内打开 SettingsDrawer 时 Esc 同时退出全屏与关弹层。
      if (hasOpenTdOverlay()) return;
      e.stopPropagation();
      onExitRef.current();
    };
    window.addEventListener("keydown", onKey);
    return () => {
      window.removeEventListener("keydown", onKey);
      document.body.style.overflow = prevOverflow;
      if (prevFocus && prevFocus.isConnected) prevFocus.focus();
    };
  }, [active]);
}
