/** copyText 优先用异步 Clipboard API；非安全上下文或权限被拒时回退到选中元素 + execCommand，
 * 并以 execCommand 的真实结果作为成功与否，绝不谎报复制成功。 */
export async function copyText(value: string, fallbackElement?: HTMLElement | null): Promise<boolean> {
  if (typeof navigator !== "undefined" && navigator.clipboard?.writeText) {
    try {
      await navigator.clipboard.writeText(value);
      return true;
    } catch {
      // 权限被拒或无安全上下文时走兼容路径。
    }
  }
  if (!fallbackElement) return false;
  const range = document.createRange();
  range.selectNodeContents(fallbackElement);
  const selection = window.getSelection();
  selection?.removeAllRanges();
  selection?.addRange(range);
  try {
    return typeof document.execCommand === "function" && document.execCommand("copy");
  } catch {
    return false;
  }
}
