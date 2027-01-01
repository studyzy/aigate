import { lazy, Suspense, useEffect, useRef, useState } from "react";
import { Button } from "tdesign-react";

import { NavIcon } from "@/components/NavIcon";
import { useFullscreenEsc } from "@/components/useFullscreenEsc";
import { useI18n } from "@/i18n";

import { FullscreenExitIcon, FullscreenIcon, MinusRectangleIcon as MinimizeIcon } from "tdesign-icons-react";

const AssistantPage = lazy(() =>
  import("./index").then((m) => ({ default: m.AssistantPage })),
);

/**
 * AssistantWidget 是管理员控制台的右下角悬浮助手入口。
 * 首次展开后助手工作区保持挂载，最小化只隐藏窗口，因此页面切换时对话、草稿与 SSE 状态不丢失；
 * 全屏为窗口内覆盖层，不会离开当前页面。独立整页入口 /assistant 仍然保留。
 */
export function AssistantWidget() {
  const { t } = useI18n();
  const [open, setOpen] = useState(false);
  const [fullscreen, setFullscreen] = useState(false);
  const [activated, setActivated] = useState(false);
  const launcherRef = useRef<HTMLButtonElement>(null);
  const wasOpenRef = useRef(false);
  const panelRef = useRef<HTMLDivElement>(null);
  useFullscreenEsc(fullscreen, () => setFullscreen(false));

  useEffect(() => {
    if (open) panelRef.current?.focus();
  }, [open, panelRef]);

  useEffect(() => {
    if (wasOpenRef.current && !open) launcherRef.current?.focus();
    wasOpenRef.current = open;
  }, [open]);

  function show() {
    setActivated(true);
    setOpen(true);
  }

  function minimize() {
    setFullscreen(false);
    setOpen(false);
  }

  return (
    <div className={fullscreen ? "fixed inset-0 z-30" : "fixed bottom-8 right-4 z-30"}>
      <div
        ref={panelRef}
        role="dialog"
        aria-label={t("nav.assistant")}
        aria-modal={fullscreen ? true : undefined}
        tabIndex={-1}
        hidden={!open}
        className={
          open
            ? fullscreen
              ? "flex h-full w-full flex-col overflow-hidden bg-surface outline-none"
              : "flex h-[calc(100dvh-3rem)] max-h-[760px] w-[calc(100vw-2rem)] max-w-[460px] flex-col overflow-hidden rounded-2xl border border-line bg-surface shadow-pop outline-none"
            : undefined
        }
      >
        <header className="flex h-12 shrink-0 items-center justify-between gap-2 border-b border-line bg-surface pl-3 pr-1.5">
          <div className="flex min-w-0 items-center gap-2">
            <span className="flex h-7 w-7 shrink-0 items-center justify-center rounded-lg bg-blue-50 text-blue-600 ring-1 ring-blue-100 dark:bg-blue-500/10 dark:text-blue-300 dark:ring-blue-500/20">
              <NavIcon name="assistant" sizeClass="h-4 w-4" />
            </span>
            <span className="truncate text-sm font-semibold text-slate-900">{t("nav.assistant")}</span>
          </div>
          <div className="flex shrink-0 items-center gap-1">
            <Button
              theme="default"
              variant="text"
              shape="square"
              aria-label={t("assistant.widget.minimize")}
              title={t("assistant.widget.minimize")}
              className="inline-flex h-9 w-9 items-center justify-center rounded-lg text-slate-500 hover:bg-surface-hover hover:text-slate-900"
              onClick={minimize}
            >
              <MinimizeIcon className="h-[18px] w-[18px] shrink-0" />
            </Button>
            <Button
              theme="default"
              variant="text"
              shape="square"
              aria-label={
                fullscreen
                  ? t("assistant.widget.exitFullscreen")
                  : t("assistant.widget.fullscreen")
              }
              title={
                fullscreen
                  ? t("assistant.widget.exitFullscreen")
                  : t("assistant.widget.fullscreen")
              }
              className="inline-flex h-9 w-9 items-center justify-center rounded-lg text-slate-500 hover:bg-surface-hover hover:text-slate-900"
              onClick={() => setFullscreen((value) => !value)}
            >
              {fullscreen ? (
                <FullscreenExitIcon className="h-[18px] w-[18px] shrink-0" />
              ) : (
                <FullscreenIcon className="h-[18px] w-[18px] shrink-0" />
              )}
            </Button>
          </div>
        </header>
        <div className="flex min-h-0 flex-1 flex-col">
          {activated ? (
            <Suspense
              fallback={
                <div className="flex flex-1 items-center justify-center p-4 text-sm text-slate-500">
                  {t("common.loading")}
                </div>
              }
            >
              <AssistantPage embedded compact={!fullscreen} />
            </Suspense>
          ) : null}
        </div>
      </div>
      {!open ? (
        <button
          ref={launcherRef}
          type="button"
          aria-label={t("assistant.widget.open")}
          title={t("assistant.widget.open")}
          className="inline-flex h-14 w-14 items-center justify-center rounded-full bg-blue-600 text-[rgb(var(--c-on-accent))] shadow-pop ring-1 ring-black/5 transition-colors hover:bg-blue-700 active:bg-blue-800 focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-blue-500"
          onClick={show}
        >
          <NavIcon name="assistant" sizeClass="h-7 w-7" />
        </button>
      ) : null}
    </div>
  );
}
