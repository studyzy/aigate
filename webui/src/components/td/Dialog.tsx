import { useRef, type KeyboardEvent, type ReactNode } from "react";
import { Button, Dialog as TdDialog } from "tdesign-react";
import { CloseIcon } from "tdesign-icons-react";

import { useI18n } from "@/i18n";
import { useRestoreFocus } from "./useRestoreFocus";
import { useTdOverlayRegistration } from "./overlayStack";
import { useOverlayEscFallback } from "./useOverlayEscFallback";

export interface DialogProps {
  open: boolean;
  onClose: () => void;
  title?: ReactNode;
  ariaLabel: string;
  role?: "dialog" | "alertdialog";
  children?: ReactNode;
  footer?: ReactNode | null;
  width?: string | number;
  closeOnOverlayClick?: boolean;
  closeBtn?: boolean;
  closeTestId?: string;
  testId?: string;
}

export function Dialog({
  open,
  onClose,
  title,
  ariaLabel,
  role = "dialog",
  children,
  footer = null,
  width = 512,
  closeOnOverlayClick = false,
  closeBtn = false,
  closeTestId,
  testId,
}: DialogProps) {
  const { t } = useI18n();
  const innerRef = useRef<HTMLDivElement>(null);
  // 不能等冒泡到 guardEscape 时再判断 Select 面板是否打开：TDesign Select 在目标事件里已把面板设为关闭，
  // 冒泡到祖先时再查会误判为「面板未打开」而放行给弹层根。必须在捕获阶段记录按键前的打开态。
  const selectPopupOpenAtKeyDown = useRef(false);

  useRestoreFocus(open, () =>
    innerRef.current?.closest<HTMLElement>('[role="dialog"], [role="alertdialog"]') ?? null,
  );
  const overlayToken = useTdOverlayRegistration(open);
  useOverlayEscFallback(open, overlayToken, onClose);

  function captureEscape(e: KeyboardEvent<HTMLDivElement>): void {
    if (e.key !== "Escape") return;
    selectPopupOpenAtKeyDown.current = Array.from(
      document.querySelectorAll<HTMLElement>(".t-popup.t-select__dropdown"),
    ).some((node) => {
      const style = window.getComputedStyle(node);
      return style.display !== "none" && style.visibility !== "hidden";
    });
  }

  function guardEscape(e: KeyboardEvent<HTMLDivElement>): void {
    if (e.key !== "Escape") return;
    const wasOpen = selectPopupOpenAtKeyDown.current;
    selectPopupOpenAtKeyDown.current = false;
    if (wasOpen) e.stopPropagation(); // 让 TDesign Select 先关自己的面板，不把 Esc 冒泡到弹层根
  }

  const hasHeader = (title !== undefined && title !== null && title !== "") || closeBtn;
  const headerNode = hasHeader ? (
    <div className="flex items-center justify-between gap-3">
      <h2 className="text-base font-semibold text-slate-900">{title}</h2>
      {closeBtn ? (
        <Button
          theme="default"
          variant="text"
          shape="square"
          aria-label={t("common.close")}
          data-testid={closeTestId}
          onClick={() => onClose()}
        >
          <CloseIcon />
        </Button>
      ) : null}
    </div>
  ) : null;

  // role/tabIndex/aria-* 在 TDesign 类型声明中未列出，但运行时经 rest -> DialogCard otherProps
  // 透传到 .t-dialog 卡片 div（已核实源码），用 spread 传入避免 TS 多余属性检查。
  const forwardedA11y = {
    role,
    "aria-modal": true,
    "aria-label": ariaLabel,
    tabIndex: -1,
    ...(testId ? { "data-testid": testId } : {}),
  } as any;

  return (
    <TdDialog
      visible={open}
      lazy
      destroyOnClose
      placement="center"
      header={headerNode}
      footer={footer ?? null}
      closeBtn={false}
      width={width}
      closeOnOverlayClick={closeOnOverlayClick}
      closeOnEscKeydown={true}
      confirmOnEnter={false}
      onClose={() => onClose()}
      {...forwardedA11y}
    >
      <div ref={innerRef} className="contents" onKeyDownCapture={captureEscape} onKeyDown={guardEscape}>
        {children}
      </div>
    </TdDialog>
  );
}
