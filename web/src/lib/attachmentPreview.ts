/**
 * Safe bounded local file preview loader.
 * - Renders only allowlisted raster image MIME types via object URLs (never SVG/HTML).
 * - Reads at most MAX_TEXT_PREVIEW_BYTES from text/code files and displays them as
 *   plain text only.
 * - Honestly reports unsupported binary formats, size limits, and missing sources.
 */

export const MAX_TEXT_PREVIEW_BYTES = 128 * 1024;
export const MAX_IMAGE_PREVIEW_BYTES = 20 * 1024 * 1024;

const SAFE_RASTER_IMAGE_MIMES: ReadonlySet<string> = new Set([
  "image/png",
  "image/jpeg",
  "image/webp",
  "image/gif",
  "image/bmp",
  "image/avif",
]);

const SAFE_RASTER_IMAGE_EXT_RE = /\.(?:png|jpe?g|webp|gif|bmp|avif)$/i;

const KNOWN_BINARY_MIMES: ReadonlySet<string> = new Set([
  "application/pdf",
  "application/zip",
  "application/gzip",
  "application/x-tar",
  "application/x-7z-compressed",
  "application/x-rar-compressed",
  "application/wasm",
  "application/msword",
  "application/vnd.ms-excel",
  "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
  "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
]);

const KNOWN_BINARY_EXT_RE =
  /\.(?:pdf|zip|gz|tar|tgz|7z|rar|wasm|exe|dll|so|dylib|bin|dmg|iso|mp3|wav|ogg|mp4|mov|webm|woff2?|ttf|otf|ico|doc|docx|xls|xlsx|ppt|pptx)$/i;

export interface AttachmentPreviewTarget {
  readonly name: string;
  readonly file: File | null;
  readonly loadFile?: () => Promise<File | null>;
  readonly mimeType?: string;
  readonly sizeBytes?: number;
  readonly unavailableReason?: string;
}

export function buildSentAttachmentPreviewTarget(
  att: {
    readonly id: string;
    readonly name: string;
    readonly mimeType: string;
    readonly sizeBytes: number;
  },
  loadBlob?: () => Promise<Blob>,
): AttachmentPreviewTarget {
  return {
    name: att.name,
    file: null,
    mimeType: att.mimeType,
    sizeBytes: att.sizeBytes,
    ...(loadBlob
      ? {
          loadFile: async () => {
            const blob = await loadBlob();
            const type = att.mimeType || blob.type || "application/octet-stream";
            return new File([blob], att.name, { type });
          },
        }
      : {}),
    unavailableReason: "Не удалось загрузить файл вложения с узла.",
  };
}

export function buildDraftFilePreviewTarget(
  item: {
    readonly file: File | null;
    readonly ref: { readonly name: string; readonly mimeType: string; readonly sizeBytes: number } | null;
    readonly status: string;
  },
  index: number,
): AttachmentPreviewTarget {
  return {
    name: item.ref?.name ?? item.file?.name ?? `Вложение ${index + 1}`,
    file: item.file,
    mimeType: item.ref?.mimeType ?? item.file?.type,
    sizeBytes: item.file?.size ?? item.ref?.sizeBytes,
    unavailableReason:
      item.status === "missing_after_reload" || item.file === null
        ? "Локальный файл не сохраняется после перезагрузки страницы."
        : undefined,
  };
}

export function buildSessionUploadPreviewTarget(item: {
  readonly name: string;
  readonly file: File | null;
  readonly mimeType: string;
  readonly sizeBytes: number;
}): AttachmentPreviewTarget {
  return {
    name: item.name,
    file: item.file,
    mimeType: item.mimeType,
    sizeBytes: item.sizeBytes,
    unavailableReason:
      "Исходный локальный файл недоступен в памяти страницы.",
  };
}

export type AttachmentPreviewContent =
  | {
      readonly kind: "image";
      readonly objectUrl: string;
      readonly mimeType: string;
      readonly sizeBytes: number;
    }
  | {
      readonly kind: "text";
      readonly text: string;
      readonly truncated: boolean;
      readonly previewBytes: number;
      readonly totalBytes: number;
    }
  | {
      readonly kind: "unsupported";
      readonly reason: string;
    }
  | {
      readonly kind: "unavailable";
      readonly reason: string;
    };

export function formatFileSize(bytes: number | undefined): string {
  if (bytes === undefined || !Number.isFinite(bytes) || bytes < 0) return "";
  if (bytes < 1024) return `${bytes} Б`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} КБ`;
  return `${(bytes / (1024 * 1024)).toFixed(1)} МБ`;
}

export function isSafeRasterImage(file: Pick<File, "type" | "name">): boolean {
  const mime = file.type.trim().toLowerCase();
  if (mime) return SAFE_RASTER_IMAGE_MIMES.has(mime);
  return SAFE_RASTER_IMAGE_EXT_RE.test(file.name);
}

function isKnownBinaryFile(file: Pick<File, "type" | "name">): boolean {
  const mime = file.type.trim().toLowerCase();
  if (mime === "image/svg+xml" || mime === "text/html" || mime === "application/xhtml+xml") {
    return false;
  }
  if (
    mime.startsWith("audio/") ||
    mime.startsWith("video/") ||
    mime.startsWith("font/") ||
    KNOWN_BINARY_MIMES.has(mime)
  ) {
    return true;
  }
  return KNOWN_BINARY_EXT_RE.test(file.name);
}

async function readBlobSliceBytes(
  file: Blob,
  maxBytes: number,
): Promise<Uint8Array> {
  const slice = file.slice(0, maxBytes);
  if (typeof slice.arrayBuffer === "function") {
    return new Uint8Array(await slice.arrayBuffer());
  }
  return new Promise<Uint8Array>((resolve, reject) => {
    const reader = new FileReader();
    reader.onerror = () => reject(reader.error ?? new Error("Failed to read file slice"));
    reader.onload = () => {
      if (reader.result instanceof ArrayBuffer) {
        resolve(new Uint8Array(reader.result));
      } else {
        reject(new Error("Unexpected FileReader result"));
      }
    };
    reader.readAsArrayBuffer(slice);
  });
}

function looksLikeBinaryBytes(bytes: Uint8Array): boolean {
  if (bytes.length === 0) return false;
  let suspicious = 0;
  for (let i = 0; i < bytes.length; i += 1) {
    const b = bytes[i];
    if (b === 0) return true;
    if (b < 0x09 || (b >= 0x0e && b <= 0x1f)) {
      suspicious += 1;
    }
  }
  return suspicious / bytes.length > 0.1;
}

export function revokePreviewContent(
  content: AttachmentPreviewContent | null,
): void {
  if (content?.kind === "image" && typeof URL.revokeObjectURL === "function") {
    URL.revokeObjectURL(content.objectUrl);
  }
}

export async function loadAttachmentPreview(
  target: AttachmentPreviewTarget,
): Promise<AttachmentPreviewContent> {
  let file = target.file;
  if (!file && target.loadFile) {
    try {
      file = await target.loadFile();
    } catch {
      return {
        kind: "unavailable",
        reason:
          target.unavailableReason ??
          "Не удалось загрузить файл вложения с узла.",
      };
    }
  }
  if (!file) {
    return {
      kind: "unavailable",
      reason:
        target.unavailableReason ??
        "Исходный локальный файл недоступен в памяти страницы.",
    };
  }

  if (isSafeRasterImage(file)) {
    if (file.size > MAX_IMAGE_PREVIEW_BYTES) {
      return {
        kind: "unsupported",
        reason: `Изображение (${formatFileSize(file.size)}) превышает предел предпросмотра (${formatFileSize(MAX_IMAGE_PREVIEW_BYTES)}).`,
      };
    }
    if (typeof URL.createObjectURL !== "function") {
      return {
        kind: "unsupported",
        reason: "Предпросмотр изображений не поддерживается в этой среде.",
      };
    }
    return {
      kind: "image",
      objectUrl: URL.createObjectURL(file),
      mimeType: file.type || "image/*",
      sizeBytes: file.size,
    };
  }

  if (isKnownBinaryFile(file)) {
    return {
      kind: "unsupported",
      reason: `Предпросмотр двоичного формата (${file.type || target.name}) не поддерживается.`,
    };
  }

  try {
    const bytes = await readBlobSliceBytes(file, MAX_TEXT_PREVIEW_BYTES);
    if (looksLikeBinaryBytes(bytes)) {
      return {
        kind: "unsupported",
        reason: "Двоичный файл нельзя показать как текст.",
      };
    }
    const text = new TextDecoder("utf-8", { fatal: false }).decode(bytes);
    return {
      kind: "text",
      text,
      truncated: file.size > MAX_TEXT_PREVIEW_BYTES,
      previewBytes: bytes.byteLength,
      totalBytes: file.size,
    };
  } catch {
    return {
      kind: "unavailable",
      reason: "Не удалось прочитать локальный файл.",
    };
  }
}
