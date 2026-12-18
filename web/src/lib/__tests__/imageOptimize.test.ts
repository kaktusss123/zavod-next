import { describe, expect, it, vi } from "vitest";
import {
  isAnimatedWebp,
  MAX_OPTIMIZE_DIMENSION,
  OPTIMIZE_JPEG_QUALITY,
  OPTIMIZE_SIZE_THRESHOLD_BYTES,
  optimizeImageForUpload,
  replaceExtensionWithJpg,
} from "../imageOptimize.js";

function makeSizedFile(
  sizeBytes: number,
  name: string,
  type: string,
  lastModified = 1_700_000_000_000,
): File {
  const buf = new Uint8Array(sizeBytes);
  return new File([buf], name, { type, lastModified });
}

function makeWebpFile(chunks: Array<{ fourCC: string; payload: Uint8Array }>, sizePad = 0): File {
  let payloadLen = 4; // "WEBP"
  for (const ch of chunks) {
    payloadLen += 8 + ch.payload.length + (ch.payload.length & 1);
  }
  const totalLen = Math.max(12 + payloadLen - 4, sizePad);
  const out = new Uint8Array(totalLen);
  const setAscii = (offset: number, text: string) => {
    for (let i = 0; i < text.length; i++) out[offset + i] = text.charCodeAt(i);
  };
  const setU32LE = (offset: number, val: number) => {
    out[offset] = val & 0xff;
    out[offset + 1] = (val >>> 8) & 0xff;
    out[offset + 2] = (val >>> 16) & 0xff;
    out[offset + 3] = (val >>> 24) & 0xff;
  };
  setAscii(0, "RIFF");
  setU32LE(4, totalLen - 8);
  setAscii(8, "WEBP");
  let offset = 12;
  for (const ch of chunks) {
    setAscii(offset, ch.fourCC);
    setU32LE(offset + 4, ch.payload.length);
    out.set(ch.payload, offset + 8);
    offset += 8 + ch.payload.length + (ch.payload.length & 1);
  }
  return new File([out], "sample.webp", { type: "image/webp" });
}

describe("imageOptimize", () => {
  it("replaces extensions cleanly when re-encoding to JPEG", () => {
    expect(replaceExtensionWithJpg("2026-12-18.png")).toBe("2026-12-18.jpg");
    expect(replaceExtensionWithJpg("photo.v2.WEBP")).toBe("photo.v2.jpg");
    expect(replaceExtensionWithJpg("clipboard-shot")).toBe("clipboard-shot.jpg");
    expect(replaceExtensionWithJpg("   ")).toBe("image.jpg");
  });

  it("skips ineligible MIME types without decoding", async () => {
    const decode = vi.fn();
    for (const [name, type] of [
      ["anim.gif", "image/gif"],
      ["icon.svg", "image/svg+xml"],
      ["notes.txt", "text/plain"],
      ["unknown.bin", ""],
    ] as const) {
      const file = makeSizedFile(OPTIMIZE_SIZE_THRESHOLD_BYTES + 1024, name, type);
      const result = await optimizeImageForUpload(file, { decode });
      expect(result).toBe(file);
    }
    expect(decode).not.toHaveBeenCalled();
  });

  it("detects animated WebP via VP8X flag or ANIM chunk and leaves static WebP eligible", async () => {
    const vp8xAnimPayload = new Uint8Array(10);
    vp8xAnimPayload[0] = 0x02; // animation flag
    const animVp8x = makeWebpFile([{ fourCC: "VP8X", payload: vp8xAnimPayload }], 600_000);
    expect(await isAnimatedWebp(animVp8x)).toBe(true);

    const animChunk = makeWebpFile([{ fourCC: "ANIM", payload: new Uint8Array(6) }], 600_000);
    expect(await isAnimatedWebp(animChunk)).toBe(true);

    const vp8xStaticPayload = new Uint8Array(10);
    vp8xStaticPayload[0] = 0x10; // alpha only, not animated
    const staticWebp = makeWebpFile(
      [
        { fourCC: "VP8X", payload: vp8xStaticPayload },
        { fourCC: "VP8L", payload: new Uint8Array(12) },
      ],
      600_000,
    );
    expect(await isAnimatedWebp(staticWebp)).toBe(false);

    const decode = vi.fn();
    expect(await optimizeImageForUpload(animVp8x, { decode })).toBe(animVp8x);
    expect(await optimizeImageForUpload(animChunk, { decode })).toBe(animChunk);
    expect(decode).not.toHaveBeenCalled();
  });

  it("returns small images within threshold and dimension cap unchanged", async () => {
    const close = vi.fn();
    const decode = vi.fn(async () => ({ width: 1280, height: 720, close }));
    const encode = vi.fn();
    const file = makeSizedFile(200 * 1024, "small.png", "image/png");

    const result = await optimizeImageForUpload(file, { decode, encode });
    expect(result).toBe(file);
    expect(decode).toHaveBeenCalledTimes(1);
    expect(encode).not.toHaveBeenCalled();
    expect(close).toHaveBeenCalledTimes(1);
  });

  it("downscales proportionally and re-encodes large screenshots as smaller JPEG with .jpg name", async () => {
    const close = vi.fn();
    const decode = vi.fn(async () => ({ width: 3840, height: 2160, close }));
    const encode = vi.fn(async (_decoded, w: number, h: number, q: number) => {
      expect(w).toBe(MAX_OPTIMIZE_DIMENSION);
      expect(h).toBe(1152);
      expect(q).toBe(OPTIMIZE_JPEG_QUALITY);
      return new Blob([new Uint8Array(180 * 1024)], { type: "image/jpeg" });
    });

    const original = makeSizedFile(1_800_000, "2026-12-18.png", "image/png", 1_710_000_000_000);
    const optimized = await optimizeImageForUpload(original, { decode, encode });

    expect(optimized).not.toBe(original);
    expect(optimized.name).toBe("2026-12-18.jpg");
    expect(optimized.type).toBe("image/jpeg");
    expect(optimized.size).toBe(180 * 1024);
    expect(optimized.lastModified).toBe(1_710_000_000_000);
    expect(close).toHaveBeenCalledTimes(1);
  });

  it("optimizes small-byte images whose dimensions exceed 2048px", async () => {
    const decode = vi.fn(async () => ({ width: 1500, height: 3000 }));
    const encode = vi.fn(async (_decoded, w: number, h: number) => {
      expect(w).toBe(1024);
      expect(h).toBe(2048);
      return new Blob([new Uint8Array(64 * 1024)], { type: "image/jpeg" });
    });

    const original = makeSizedFile(200 * 1024, "tall.bmp", "image/bmp");
    const optimized = await optimizeImageForUpload(original, { decode, encode });
    expect(optimized.name).toBe("tall.jpg");
    expect(optimized.size).toBe(64 * 1024);
  });

  it("never returns a file larger than or equal to the original", async () => {
    const original = makeSizedFile(700 * 1024, "dense.jpg", "image/jpeg");
    const decode = vi.fn(async () => ({ width: 1600, height: 1200 }));
    const encode = vi.fn(async () => new Blob([new Uint8Array(700 * 1024)], { type: "image/jpeg" }));

    const result = await optimizeImageForUpload(original, { decode, encode });
    expect(result).toBe(original);
  });

  it("falls back safely to the original file when runtime decode/encode is unavailable or throws", async () => {
    const file = makeSizedFile(900 * 1024, "screen.png", "image/png");

    // Default jsdom environment has no createImageBitmap.
    expect(await optimizeImageForUpload(file)).toBe(file);

    // Decode throws.
    expect(
      await optimizeImageForUpload(file, {
        decode: async () => {
          throw new Error("corrupt image");
        },
      }),
    ).toBe(file);

    // Encode throws, still closes decoded source.
    const close = vi.fn();
    expect(
      await optimizeImageForUpload(file, {
        decode: async () => ({ width: 2560, height: 1440, close }),
        encode: async () => {
          throw new Error("canvas failure");
        },
      }),
    ).toBe(file);
    expect(close).toHaveBeenCalledTimes(1);
  });

  it("falls back to HTML canvas when OffscreenCanvas fails and releases canvas backing store", async () => {
    const file = makeSizedFile(900 * 1024, "fallback.png", "image/png");
    const fakeBitmap = {} as CanvasImageSource;
    const origOffscreen = (globalThis as { OffscreenCanvas?: unknown }).OffscreenCanvas;
    const drawImage = vi.fn();
    const fillRect = vi.fn();
    let createdCanvas: HTMLCanvasElement | null = null;
    const origCreateElement = document.createElement.bind(document);
    const createElementSpy = vi.spyOn(document, "createElement").mockImplementation(((tagName: string) => {
      const el = origCreateElement(tagName);
      if (tagName === "canvas") {
        createdCanvas = el as HTMLCanvasElement;
        vi.spyOn(createdCanvas, "getContext").mockReturnValue({
          fillStyle: "",
          fillRect,
          drawImage,
        } as unknown as CanvasRenderingContext2D);
        createdCanvas.toBlob = (cb) => {
          cb(new Blob([new Uint8Array(120 * 1024)], { type: "image/jpeg" }));
        };
      }
      return el;
    }) as typeof document.createElement);

    try {
      // Case 1: OffscreenCanvas.getContext returns null -> falls back to HTML canvas.
      class NullCtxOffscreen {
        getContext() {
          return null;
        }
      }
      (globalThis as { OffscreenCanvas?: unknown }).OffscreenCanvas = NullCtxOffscreen;
      const res1 = await optimizeImageForUpload(file, {
        decode: async () => ({ width: 2560, height: 1440, source: fakeBitmap }),
      });
      expect(res1.name).toBe("fallback.jpg");
      expect(res1.size).toBe(120 * 1024);
      expect(createdCanvas!.width).toBe(0);
      expect(createdCanvas!.height).toBe(0);

      // Case 2: OffscreenCanvas.convertToBlob throws -> falls back to HTML canvas.
      class ThrowingOffscreen {
        getContext() {
          return { fillStyle: "", fillRect: vi.fn(), drawImage: vi.fn() };
        }
        async convertToBlob() {
          throw new Error("offscreen unsupported");
        }
      }
      (globalThis as { OffscreenCanvas?: unknown }).OffscreenCanvas = ThrowingOffscreen;
      const res2 = await optimizeImageForUpload(file, {
        decode: async () => ({ width: 2560, height: 1440, source: fakeBitmap }),
      });
      expect(res2.name).toBe("fallback.jpg");
      expect(res2.size).toBe(120 * 1024);
      expect(createdCanvas!.width).toBe(0);
      expect(createdCanvas!.height).toBe(0);
    } finally {
      createElementSpy.mockRestore();
      if (origOffscreen === undefined) {
        delete (globalThis as { OffscreenCanvas?: unknown }).OffscreenCanvas;
      } else {
        (globalThis as { OffscreenCanvas?: unknown }).OffscreenCanvas = origOffscreen;
      }
    }
  });
});
