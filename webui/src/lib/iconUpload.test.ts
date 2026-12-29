import { afterEach, describe, expect, it, vi } from "vitest";

import { MAX_ICON_BASE64_CHARS, drawToPngDataUri, rasterizeImageFileToIcon } from "./iconUpload";

const ORIGINAL_IMAGE = globalThis.Image;
const ORIGINAL_CREATE_OBJECT_URL = Object.getOwnPropertyDescriptor(URL, "createObjectURL");
const ORIGINAL_REVOKE_OBJECT_URL = Object.getOwnPropertyDescriptor(URL, "revokeObjectURL");

interface MockSetupOptions {
  loadError?: boolean;
  naturalWidth?: number;
  naturalHeight?: number;
  width?: number;
  height?: number;
  dataUrls?: string[];
  toDataUrlError?: Error;
}

function setupMocks(options: MockSetupOptions = {}) {
  const ctx = {
    clearRect: vi.fn(),
    drawImage: vi.fn(),
  };
  vi.spyOn(HTMLCanvasElement.prototype, "getContext").mockImplementation(
    () => ctx as unknown as RenderingContext,
  );
  const toDataURL = vi
    .spyOn(HTMLCanvasElement.prototype, "toDataURL")
    .mockImplementation(() => {
      if (options.toDataUrlError) throw options.toDataUrlError;
      const queue = options.dataUrls;
      if (queue && queue.length > 1) return queue.shift() as string;
      return queue?.[0] ?? "data:image/png;base64,AAAA";
    });

  const createObjectURL = vi.fn(() => "blob:mock-icon");
  const revokeObjectURL = vi.fn();
  Object.defineProperty(URL, "createObjectURL", { configurable: true, value: createObjectURL });
  Object.defineProperty(URL, "revokeObjectURL", { configurable: true, value: revokeObjectURL });

  const images: MockImage[] = [];
  class MockImage {
    onload: (() => void) | null = null;
    onerror: (() => void) | null = null;
    naturalWidth = options.naturalWidth ?? 200;
    naturalHeight = options.naturalHeight ?? 100;
    width = options.width ?? 200;
    height = options.height ?? 100;
    private currentSrc = "";

    constructor() {
      images.push(this);
    }

    set src(value: string) {
      this.currentSrc = value;
      queueMicrotask(() => {
        if (options.loadError) this.onerror?.();
        else this.onload?.();
      });
    }

    get src(): string {
      return this.currentSrc;
    }
  }
  globalThis.Image = MockImage as unknown as typeof Image;

  return { ctx, toDataURL, createObjectURL, revokeObjectURL, images };
}

afterEach(() => {
  vi.restoreAllMocks();
  globalThis.Image = ORIGINAL_IMAGE;
  if (ORIGINAL_CREATE_OBJECT_URL) {
    Object.defineProperty(URL, "createObjectURL", ORIGINAL_CREATE_OBJECT_URL);
  } else {
    Reflect.deleteProperty(URL, "createObjectURL");
  }
  if (ORIGINAL_REVOKE_OBJECT_URL) {
    Object.defineProperty(URL, "revokeObjectURL", ORIGINAL_REVOKE_OBJECT_URL);
  } else {
    Reflect.deleteProperty(URL, "revokeObjectURL");
  }
});

describe("drawToPngDataUri", () => {
  it("draws a landscape image contain-centered on a square canvas", () => {
    const { ctx, toDataURL } = setupMocks({ naturalWidth: 200, naturalHeight: 100 });
    const img = new Image();

    const uri = drawToPngDataUri(img, 64);

    expect(uri).toBe("data:image/png;base64,AAAA");
    expect(ctx.clearRect).toHaveBeenCalledWith(0, 0, 64, 64);
    expect(ctx.drawImage).toHaveBeenCalledWith(img, 0, 16, 64, 32);
    expect(toDataURL).toHaveBeenCalledWith("image/png");
  });

  it("falls back to width/height or size when natural dimensions are zero", () => {
    const { ctx } = setupMocks({ naturalWidth: 0, naturalHeight: 0, width: 50, height: 100 });
    const img = new Image();

    drawToPngDataUri(img, 50);
    expect(ctx.drawImage).toHaveBeenLastCalledWith(img, 12.5, 0, 25, 50);

    const fallback = setupMocks({ naturalWidth: 0, naturalHeight: 0, width: 0, height: 0 });
    drawToPngDataUri(new Image(), 32);
    expect(fallback.ctx.drawImage).toHaveBeenLastCalledWith(expect.anything(), 0, 0, 32, 32);
  });

  it("throws when a 2d context is unavailable", () => {
    setupMocks();
    vi.spyOn(HTMLCanvasElement.prototype, "getContext").mockReturnValue(null);
    expect(() => drawToPngDataUri(new Image(), 64)).toThrow(Error);
  });
});

describe("rasterizeImageFileToIcon", () => {
  it("retries smaller sizes until base64 fits and revokes the object URL", async () => {
    const oversized = "data:image/png;base64," + "A".repeat(MAX_ICON_BASE64_CHARS);
    const shortUri = "data:image/png;base64,BBBB";
    const { toDataURL, createObjectURL, revokeObjectURL, ctx } = setupMocks({
      dataUrls: [oversized, shortUri],
    });
    const file = new File(["png"], "icon.png", { type: "image/png" });

    const result = await rasterizeImageFileToIcon(file);

    expect(result).toBe(shortUri);
    expect(result.length).toBeLessThanOrEqual(MAX_ICON_BASE64_CHARS);
    expect(toDataURL).toHaveBeenCalledTimes(2);
    expect(ctx.drawImage).toHaveBeenCalledTimes(2);
    expect(createObjectURL).toHaveBeenCalledWith(file);
    expect(revokeObjectURL).toHaveBeenCalledWith("blob:mock-icon");
  });

  it("resolves the first size on the first try when it already fits", async () => {
    const { toDataURL, revokeObjectURL } = setupMocks();
    const result = await rasterizeImageFileToIcon(new File(["png"], "icon.png", { type: "image/png" }));
    expect(result.length).toBeLessThanOrEqual(MAX_ICON_BASE64_CHARS);
    expect(toDataURL).toHaveBeenCalledTimes(1);
    expect(revokeObjectURL).toHaveBeenCalledWith("blob:mock-icon");
  });

  it("rejects with icon too large when all candidate sizes exceed the limit", async () => {
    const oversized = "data:image/png;base64," + "A".repeat(MAX_ICON_BASE64_CHARS);
    const { toDataURL, revokeObjectURL } = setupMocks({ dataUrls: [oversized] });

    await expect(
      rasterizeImageFileToIcon(new File(["png"], "icon.png", { type: "image/png" })),
    ).rejects.toThrow("icon too large");
    expect(toDataURL).toHaveBeenCalledTimes(3);
    expect(revokeObjectURL).toHaveBeenCalledWith("blob:mock-icon");
  });

  it("rejects when image loading fails and revokes the object URL", async () => {
    const { toDataURL, revokeObjectURL } = setupMocks({ loadError: true });

    await expect(
      rasterizeImageFileToIcon(new File(["png"], "broken.png", { type: "image/png" })),
    ).rejects.toBeInstanceOf(Error);
    expect(toDataURL).not.toHaveBeenCalled();
    expect(revokeObjectURL).toHaveBeenCalledWith("blob:mock-icon");
  });

  it("rejects when canvas export throws SecurityError", async () => {
    const { revokeObjectURL } = setupMocks({
      toDataUrlError: new DOMException("tainted canvas", "SecurityError"),
    });

    await expect(
      rasterizeImageFileToIcon(new File(["png"], "icon.png", { type: "image/png" })),
    ).rejects.toThrow();
    expect(revokeObjectURL).toHaveBeenCalledWith("blob:mock-icon");
  });
});
