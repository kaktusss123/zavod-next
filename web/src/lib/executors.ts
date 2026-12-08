/**
 * Static declarative monochrome brand icon URLs from local web assets
 * (`web/src/assets/executors/`), rendered via CSS `mask-image`.
 *
 * Provenance, licenses, and adaptations are recorded in
 * `web/src/assets/executors/NOTICE` alongside `LICENSE-lobe` and `LICENSE-svgl`.
 * Brand marks belong to their respective owners.
 */

import agyIconUrl from "../assets/executors/agy.svg?url";
import claudeIconUrl from "../assets/executors/claude.svg?url";
import codexIconUrl from "../assets/executors/codex.svg?url";
import piIconUrl from "../assets/executors/pi.svg?url";

interface ExecutorVisualMeta {
  readonly iconUrl: string;
  readonly accentClass: string;
}

const DEFAULT_EXECUTOR_ACCENT_CLASS = "text-text-secondary";

const EXECUTOR_VISUALS: Readonly<Record<string, ExecutorVisualMeta>> = {
  codex: { iconUrl: codexIconUrl, accentClass: "text-[#73b7ff]" },
  agy: { iconUrl: agyIconUrl, accentClass: "text-[#6ee7b7]" },
  pi: { iconUrl: piIconUrl, accentClass: "text-[#c084fc]" },
  claude: { iconUrl: claudeIconUrl, accentClass: "text-[#e08b5f]" },
};

function lookupExecutorVisual(
  harness: string | null | undefined,
): ExecutorVisualMeta | null {
  if (!harness) return null;
  const key = harness.trim().toLowerCase();
  return Object.prototype.hasOwnProperty.call(EXECUTOR_VISUALS, key)
    ? EXECUTOR_VISUALS[key]
    : null;
}

export function getExecutorIconUrl(harness: string): string | null {
  return lookupExecutorVisual(harness)?.iconUrl ?? null;
}

/**
 * Purely visual brand tint for executor marks in the composer parameter row.
 */
export function getExecutorAccentClass(
  harness: string | null | undefined,
): string {
  return lookupExecutorVisual(harness)?.accentClass ?? DEFAULT_EXECUTOR_ACCENT_CLASS;
}
