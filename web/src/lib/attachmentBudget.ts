export const MAX_INLINE_IMAGE_BYTES = 10 * 1024 * 1024;
export const MAX_TURN_INLINE_IMAGE_BYTES = 48 * 1024 * 1024;

export const PAYLOAD_TOO_LARGE_UPLOAD_MESSAGE =
  "Файл превышает допустимый размер на машине (лимит изображения — 10 МБ; более старая удалённая машина может ограничивать размер запроса сильнее).";

export const PAYLOAD_TOO_LARGE_INPUT_MESSAGE =
  "Сообщение или вложения превышают допустимый размер (до 10 МБ на изображение и до 48 МБ суммарно; более старая удалённая машина может ограничивать размер сообщения сильнее). Уберите часть вложений или сократите текст.";

export interface InlineImageBudgetItem {
  readonly name: string;
  readonly sizeBytes: number;
  readonly mimeType: string;
}

export type InlineImageBudgetResult =
  | { readonly ok: true }
  | {
      readonly ok: false;
      readonly message: string;
      readonly offendingIndices: readonly number[];
    };

export function isInlineImageMime(mimeType: string): boolean {
  return mimeType.trim().toLowerCase().startsWith("image/");
}

export function formatMegabytes(bytes: number): string {
  const safeBytes = Number.isFinite(bytes) && bytes > 0 ? bytes : 0;
  return `${(safeBytes / (1024 * 1024)).toFixed(1)} МБ`;
}

export function formatTurnImageLimitMessage(totalBytes: number): string {
  return `Суммарный размер изображений (${formatMegabytes(totalBytes)}) превышает лимит 48 МБ на одно сообщение. Уберите часть вложений.`;
}

export function validateInlineImageBudget(
  items: readonly InlineImageBudgetItem[],
): InlineImageBudgetResult {
  const oversizedIndices: number[] = [];
  for (let i = 0; i < items.length; i++) {
    const item = items[i];
    if (!isInlineImageMime(item.mimeType)) continue;
    if (item.sizeBytes > MAX_INLINE_IMAGE_BYTES) {
      oversizedIndices.push(i);
    }
  }

  if (oversizedIndices.length > 0) {
    const first = items[oversizedIndices[0]];
    const label = first.name.trim() || "Вложение";
    const sizeText = formatMegabytes(first.sizeBytes);
    const message =
      oversizedIndices.length === 1
        ? `Изображение «${label}» (${sizeText}) превышает лимит 10 МБ.`
        : `Изображение «${label}» (${sizeText}) и ещё ${oversizedIndices.length - 1} превышают лимит 10 МБ на файл.`;
    return {
      ok: false,
      message,
      offendingIndices: oversizedIndices,
    };
  }

  let totalBytes = 0;
  const overflowIndices: number[] = [];
  for (let i = 0; i < items.length; i++) {
    const item = items[i];
    if (!isInlineImageMime(item.mimeType)) continue;
    totalBytes += Math.max(0, item.sizeBytes);
    if (totalBytes > MAX_TURN_INLINE_IMAGE_BYTES) {
      overflowIndices.push(i);
    }
  }

  if (totalBytes > MAX_TURN_INLINE_IMAGE_BYTES) {
    return {
      ok: false,
      message: formatTurnImageLimitMessage(totalBytes),
      offendingIndices: overflowIndices,
    };
  }

  return { ok: true };
}
