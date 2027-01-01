// 检测弹层内当前是否有打开的 TDesign 浮层（Select 下拉 / DatePicker 面板 / TimePicker 面板）。
// 这些浮层的可见性由外层 .t-popup 的 display/visibility 控制（隐藏时面板节点仍可能在 DOM 中），
// 因此需要沿祖先链检查，不能只看节点自身样式。
const POPUP_SELECTOR = [
  ".t-popup.t-select__dropdown",
  ".t-date-picker__panel",
  ".t-time-picker__panel",
].join(", ");

function isVisibleInTree(node: HTMLElement): boolean {
  let current: HTMLElement | null = node;
  while (current) {
    const style = window.getComputedStyle(current);
    if (style.display === "none" || style.visibility === "hidden") return false;
    current = current.parentElement;
  }
  return true;
}

export function hasOpenOverlayPopup(): boolean {
  return Array.from(document.querySelectorAll<HTMLElement>(POPUP_SELECTOR)).some(isVisibleInTree);
}
