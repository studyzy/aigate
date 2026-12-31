import { useRef, type KeyboardEvent, type ReactNode } from "react";
import { Button, Drawer as TdDrawer } from "tdesign-react";
import { CloseIcon } from "tdesign-icons-react";

import { useI18n } from "@/i18n";
import { useRestoreFocus } from "./useRestoreFocus";
import { useTdOverlayRegistration } from "./overlayStack";

export interface DrawerProps {
  open: boolean;
  title: string;
  onClose: () => void;
  children: ReactNode;
  footer?: ReactNode;
  placement?: "left" | "right";
  size?: string;
  headerVisible?: boolean;
  padded?: boolean;
  closeOnOverlayClick?: boolean;
  ariaLabel?: string;
}

export function Drawer({
  open,
  title,
  onClose,
  children,
  footer,
  placement = "right",
  size = "512px",
  headerVisible = true,
  padded = true,
  closeOnOverlayClick = false,
  ariaLabel,
}: DrawerProps) {
  const { t } = useI18n();
  const panelRef = useRef<HTMLElement>(null);
  // 同 Dialog：必须在捕获阶段记录按键前 Select 面板是否打开，否则 Select 关闭面板后冒泡阶段会误判。
  const selectPopupOpenAtKeyDown = useRef(false);

  function captureEscape(e: KeyboardEvent<HTMLElement>): void {
    if (e.key !== "Escape") return;
    selectPopupOpenAtKeyDown.current = Array.from(
      document.querySelectorAll<HTMLElement>(".t-popup.t-select__dropdown"),
    ).some((node) => {
      const style = window.getComputedStyle(node);
      return style.display !== "none" && style.visibility !== "hidden";
    });
  }

  function guardEscape(e: KeyboardEvent<HTMLElement>): void {
    if (e.key !== "Escape") return;
    const wasOpen = selectPopupOpenAtKeyDown.current;
    selectPopupOpenAtKeyDown.current = false;
    if (wasOpen) e.stopPropagation(); // 让 Select 先关面板，不把 Esc 冒泡到 Drawer 根
  }

  useRestoreFocus(open, () => panelRef.current);
  useTdOverlayRegistration(open);

  return (
    <TdDrawer
      visible={open}
      lazy
      destroyOnClose
      preventScrollThrough
      zIndex={1500}
      header={null}
      footer={null}
      closeBtn={false}
      placement={placement}
      size={size}
      closeOnOverlayClick={closeOnOverlayClick}
      closeOnEscKeydown={true}
      onClose={() => onClose()}
      className="aigate-drawer"
    >
      <section
        ref={panelRef}
        role="dialog"
        aria-modal="true"
        aria-label={ariaLabel ?? title}
        tabIndex={-1}
        onKeyDownCapture={captureEscape}
        onKeyDown={guardEscape}
        className="flex h-full w-full flex-col bg-surface text-slate-900 outline-none"
      >
        {headerVisible ? (
          <header className="flex h-16 shrink-0 items-center justify-between border-b border-line px-5">
            <h2 className="text-base font-semibold tracking-tight text-slate-900">{title}</h2>
            <Button
              theme="default"
              variant="text"
              shape="square"
              aria-label={t("common.close")}
              onClick={() => onClose()}
            >
              <CloseIcon />
            </Button>
          </header>
        ) : null}
        <div className={padded ? "flex-1 overflow-y-auto p-5" : "flex-1 overflow-y-auto"}>{children}</div>
        {footer ? (
          <footer className="flex shrink-0 justify-end gap-2 border-t border-line bg-surface-muted/40 px-5 py-4">
            {footer}
          </footer>
        ) : null}
      </section>
    </TdDrawer>
  );
}
