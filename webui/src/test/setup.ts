import "@testing-library/jest-dom/vitest";

// jsdom 默认没有 ResizeObserver；只在缺失时补 no-op stub，不主动触发回调以免 act 警告。
if (typeof window !== "undefined" && !window.ResizeObserver) {
  class NoopResizeObserver {
    observe() {}
    unobserve() {}
    disconnect() {}
  }
  window.ResizeObserver = NoopResizeObserver as unknown as typeof ResizeObserver;
}
