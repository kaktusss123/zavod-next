export type ImageOptimizePreset = "balanced" | "compact" | "original";

export const OPTIMIZE_SIZE_THRESHOLD_BYTES = 512 * 1024;
export const MAX_OPTIMIZE_DIMENSION = 2048;
export const OPTIMIZE_JPEG_QUALITY = 0.88;
export const COMPACT_SIZE_THRESHOLD_BYTES = 256 * 1024;
export const COMPACT_MAX_DIMENSION = 1280;
export const COMPACT_JPEG_QUALITY = 0.78;

const ELIGIBLE_IMAGE_MIMES = new Set([
  "image/png",
  "image/jpeg",
  "image/webp",
  "image/bmp",
]);

const WEBP_HEADER_PROBE_BYTES = 64;

export interface DecodedImageSource {
  readonly width: number;
  readonly height: number;
  readonly source?: CanvasImageSource;
  readonly close?: () => void;
}

export interface OptimizeImageOptions {
  readonly sizeThresholdBytes?: number;
  readonly maxDimension?: number;
  readonly quality?: number;
  readonly decode?: (file: File) => Promise<DecodedImageSource | null>;
  readonly encode?: (
    decoded: DecodedImageSource,
    targetWidth: number,
    targetHeight: number,
    quality: number,
  ) => Promise<Blob | null>;
}

function normalizeMime(raw: string): string {
  return raw.trim().toLowerCase().split(";", 1)[0]?.trim() ?? "";
}

export function isOptimizableImageFile(file: File): boolean {
  return ELIGIBLE_IMAGE_MIMES.has(normalizeMime(file.type));
}

async function readBlobHeader(blob: Blob, maxBytes: number): Promise<Uint8Array | null> {
  const slice = blob.slice(0, maxBytes);
  if (typeof slice.arrayBuffer === "function") {
    return new Uint8Array(await slice.arrayBuffer());
  }
  if (typeof FileReader !== "undefined") {
    return new Promise<Uint8Array | null>((resolve) => {
      const reader = new FileReader();
      reader.onload = () => {
        resolve(reader.result instanceof ArrayBuffer ? new Uint8Array(reader.result) : null);
      };
      reader.onerror = () => resolve(null);
      reader.readAsArrayBuffer(slice);
    });
  }
  return null;
}

function readAscii(bytes: Uint8Array, start: number, length: number): string {
  if (start < 0 || start + length > bytes.length) return "";
  let out = "";
  for (let i = 0; i < length; i++) {
    out += String.fromCharCode(bytes[start + i]);
  }
  return out;
}

function readUint32LE(bytes: Uint8Array, offset: number): number {
  return (
    (bytes[offset] |
      (bytes[offset + 1] << 8) |
      (bytes[offset + 2] << 16) |
      (bytes[offset + 3] << 24)) >>>
    0
  );
}

/**
 * Inspects the first 64 bytes of a WebP RIFF container for animation markers
 * (VP8X animation bit 0x02 or an ANIM chunk). Returns true on read failure so
 * unreadable WebP files are left untouched rather than flattened.
 */
export async function isAnimatedWebp(file: Blob): Promise<boolean> {
  try {
    const bytes = await readBlobHeader(file, WEBP_HEADER_PROBE_BYTES);
    if (!bytes) return true;
    if (bytes.length < 16) return false;
    if (readAscii(bytes, 0, 4) !== "RIFF" || readAscii(bytes, 8, 4) !== "WEBP") {
      return false;
    }

    let offset = 12;
    while (offset + 8 <= bytes.length) {
      const fourCC = readAscii(bytes, offset, 4);
      const chunkSize = readUint32LE(bytes, offset + 4);
      if (fourCC === "ANIM") return true;
      if (fourCC === "VP8X" && offset + 9 <= bytes.length) {
        if ((bytes[offset + 8] & 0x02) !== 0) return true;
      }
      const paddedSize = chunkSize + (chunkSize & 1);
      const nextOffset = offset + 8 + paddedSize;
      if (nextOffset <= offset || nextOffset > bytes.length) break;
      offset = nextOffset;
    }
    return false;
  } catch {
    return true;
  }
}

export function replaceExtensionWithJpg(filename: string): string {
  const trimmed = filename.trim();
  if (!trimmed) return "image.jpg";
  const dot = trimmed.lastIndexOf(".");
  if (dot > 0) {
    return `${trimmed.slice(0, dot)}.jpg`;
  }
  return `${trimmed}.jpg`;
}

async function defaultDecode(file: File): Promise<DecodedImageSource | null> {
  if (typeof createImageBitmap !== "function") return null;
  const bitmap = await createImageBitmap(file);
  return {
    width: bitmap.width,
    height: bitmap.height,
    source: bitmap,
    close: () => {
      try {
        bitmap.close();
      } catch {
        // Ignore close errors if bitmap was already released.
      }
    },
  };
}

async function defaultEncode(
  decoded: DecodedImageSource,
  targetWidth: number,
  targetHeight: number,
  quality: number,
): Promise<Blob | null> {
  if (!decoded.source) return null;

  if (typeof OffscreenCanvas !== "undefined") {
    try {
      const canvas = new OffscreenCanvas(targetWidth, targetHeight);
      const ctx = canvas.getContext("2d");
      if (ctx && typeof canvas.convertToBlob === "function") {
        ctx.fillStyle = "#ffffff";
        ctx.fillRect(0, 0, targetWidth, targetHeight);
        ctx.drawImage(decoded.source, 0, 0, targetWidth, targetHeight);
        const blob = await canvas.convertToBlob({ type: "image/jpeg", quality });
        if (blob) return blob;
      }
    } catch {
      // Fall through to HTMLCanvasElement fallback.
    }
  }

  if (typeof document !== "undefined") {
    const canvas = document.createElement("canvas");
    canvas.width = targetWidth;
    canvas.height = targetHeight;
    try {
      const ctx = canvas.getContext("2d");
      if (!ctx) return null;
      ctx.fillStyle = "#ffffff";
      ctx.fillRect(0, 0, targetWidth, targetHeight);
      ctx.drawImage(decoded.source, 0, 0, targetWidth, targetHeight);
      return await new Promise<Blob | null>((resolve) => {
        if (typeof canvas.toBlob !== "function") {
          resolve(null);
          return;
        }
        canvas.toBlob((blob) => resolve(blob), "image/jpeg", quality);
      });
    } finally {
      canvas.width = 0;
      canvas.height = 0;
    }
  }

  return null;
}

/**
 * Downscales oversized raster screenshots/photos and re-encodes them as JPEG
 * when that reduces byte size. Always falls back to the original file if the
 * format is ineligible, animated, unavailable in the runtime, errors, or does
 * not get smaller.
 */
export async function optimizeImageForUpload(
  file: File,
  options: OptimizeImageOptions = {},
): Promise<File> {
  const mime = normalizeMime(file.type);
  if (!ELIGIBLE_IMAGE_MIMES.has(mime)) return file;
  if (mime === "image/webp" && (await isAnimatedWebp(file))) return file;

  const sizeThresholdBytes = options.sizeThresholdBytes ?? OPTIMIZE_SIZE_THRESHOLD_BYTES;
  const maxDimension = options.maxDimension ?? MAX_OPTIMIZE_DIMENSION;
  const quality = options.quality ?? OPTIMIZE_JPEG_QUALITY;
  const decode = options.decode ?? defaultDecode;
  const encode = options.encode ?? defaultEncode;

  let decoded: DecodedImageSource | null = null;
  try {
    decoded = await decode(file);
    if (!decoded || decoded.width <= 0 || decoded.height <= 0) {
      return file;
    }

    const largestSide = Math.max(decoded.width, decoded.height);
    const needsResize = largestSide > maxDimension;
    if (file.size <= sizeThresholdBytes && !needsResize) {
      return file;
    }

    let targetWidth = decoded.width;
    let targetHeight = decoded.height;
    if (needsResize) {
      const scale = maxDimension / largestSide;
      targetWidth = Math.max(1, Math.round(decoded.width * scale));
      targetHeight = Math.max(1, Math.round(decoded.height * scale));
    }

    const blob = await encode(decoded, targetWidth, targetHeight, quality);
    if (!blob || blob.size <= 0 || blob.size >= file.size) {
      return file;
    }

    const outMime = normalizeMime(blob.type) || "image/jpeg";
    const nextName =
      outMime === "image/jpeg" ? replaceExtensionWithJpg(file.name) : file.name;
    return new File([blob], nextName, {
      type: outMime,
      lastModified: file.lastModified,
    });
  } catch {
    return file;
  } finally {
    decoded?.close?.();
  }
}

export async function optimizeImageWithPreset(
  file: File,
  preset: ImageOptimizePreset,
  extraOptions: OptimizeImageOptions = {},
): Promise<File> {
  if (preset === "original") return file;
  if (preset === "compact") {
    return optimizeImageForUpload(file, {
      sizeThresholdBytes: COMPACT_SIZE_THRESHOLD_BYTES,
      maxDimension: COMPACT_MAX_DIMENSION,
      quality: COMPACT_JPEG_QUALITY,
      ...extraOptions,
    });
  }
  return optimizeImageForUpload(file, extraOptions);
}
