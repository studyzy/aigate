import { createContext, useCallback, useContext, useMemo, useState, type ReactNode } from "react";
import { Message } from "tdesign-react";

type ToastItem = { id: number; message: string; kind: "error" | "success" };

const ToastContext = createContext<(message: string, kind?: ToastItem["kind"]) => void>(() => {});

export function useToast() {
  return useContext(ToastContext);
}

export function ToastProvider({ children }: { children: ReactNode }) {
  const [items, setItems] = useState<ToastItem[]>([]);

  const push = useCallback((message: string, kind: ToastItem["kind"] = "error") => {
    const id = Date.now() + Math.random();
    setItems((prev) => [...prev, { id, message, kind }]);
    setTimeout(() => setItems((prev) => prev.filter((t) => t.id !== id)), 4000);
  }, []);

  const value = useMemo(() => push, [push]);

  return (
    <ToastContext.Provider value={value}>
      {children}
      <div aria-live="polite" className="pointer-events-none fixed bottom-4 right-4 z-[6000] flex flex-col gap-2">
        {items.map((t) => (
          <div key={t.id} role={t.kind === "error" ? "alert" : "status"} className="pointer-events-auto">
            {/* TDesign Message 默认 duration=3000 会在 3 秒触发内部 onClose（不传即 noop、不卸载自身）；
                这里显式 duration={0} 关闭内部计时，4 秒自动消失完全由外层 Toast 状态负责。 */}
            <Message theme={t.kind === "error" ? "error" : "success"} content={t.message} duration={0} />
          </div>
        ))}
      </div>
    </ToastContext.Provider>
  );
}
