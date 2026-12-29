/** MAX_ICON_BASE64_CHARS 是后端接受的 PNG data URI 最大字符数（与 icon 配置校验一致）。 */
export const MAX_ICON_BASE64_CHARS = 43000;

const CANDIDATE_SIZES = [64, 48, 32];

/** drawToPngDataUri 把图片等比 contain 居中绘制到 size×size 画布并导出 PNG data URI。 */
export function drawToPngDataUri(img: HTMLImageElement, size: number): string {
  const canvas = document.createElement("canvas");
  canvas.width = size;
  canvas.height = size;
  const ctx = canvas.getContext("2d");
  if (!ctx) throw new Error("canvas 2d context unavailable");
  ctx.clearRect(0, 0, size, size);

  const naturalW = img.naturalWidth || img.width || size;
  const naturalH = img.naturalHeight || img.height || size;
  const scale = Math.min(size / naturalW, size / naturalH);
  const dw = naturalW * scale;
  const dh = naturalH * scale;
  const dx = (size - dw) / 2;
  const dy = (size - dh) / 2;
  ctx.drawImage(img, dx, dy, dw, dh);

  return canvas.toDataURL("image/png");
}

/** rasterizeImageFileToIcon 读取本地图片并光栅化为不超过大小上限的 PNG data URI。 */
export function rasterizeImageFileToIcon(file: File): Promise<string> {
  return new Promise<string>((resolve, reject) => {
    const url = URL.createObjectURL(file);
    const img = new Image();
    const cleanup = () => URL.revokeObjectURL(url);

    img.onload = () => {
      cleanup();
      try {
        for (const size of CANDIDATE_SIZES) {
          const dataUri = drawToPngDataUri(img, size);
          if (dataUri.length <= MAX_ICON_BASE64_CHARS) {
            resolve(dataUri);
            return;
          }
        }
        reject(new Error("icon too large"));
      } catch (err) {
        reject(err instanceof Error ? err : new Error(String(err)));
      }
    };

    img.onerror = () => {
      cleanup();
      reject(new Error("failed to load image"));
    };

    try {
      img.src = url;
    } catch (err) {
      cleanup();
      reject(err instanceof Error ? err : new Error(String(err)));
    }
  });
}
