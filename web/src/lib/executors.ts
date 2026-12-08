/**
 * Static declarative brand icon URLs from local web assets
 * (`web/src/assets/executors/`): full-color marks for parameter controls,
 * model transition dividers, and settings, plus monochrome silhouettes for
 * status-tinted session list rows.
 *
 * Provenance, licenses, and adaptations are recorded in
 * `web/src/assets/executors/NOTICE` alongside `LICENSE-lobe` and `LICENSE-svgl`.
 * Brand marks belong to their respective owners.
 */

import agyColorIconUrl from "../assets/executors/agy-color.svg?url";
import agyIconUrl from "../assets/executors/agy.svg?url";
import claudeColorIconUrl from "../assets/executors/claude-color.svg?url";
import claudeIconUrl from "../assets/executors/claude.svg?url";
import codexColorIconUrl from "../assets/executors/codex-color.svg?url";
import codexIconUrl from "../assets/executors/codex.svg?url";
import piColorIconUrl from "../assets/executors/pi-color.svg?url";
import piIconUrl from "../assets/executors/pi.svg?url";

interface ExecutorVisualMeta {
  readonly iconUrl: string;
  readonly colorIconUrl: string;
  readonly accentClass: string;
}

const DEFAULT_EXECUTOR_ACCENT_CLASS = "text-text-secondary";

const EXECUTOR_VISUALS: Readonly<Record<string, ExecutorVisualMeta>> = {
  codex: {
    iconUrl: codexIconUrl,
    colorIconUrl: codexColorIconUrl,
    accentClass: "text-[#73b7ff]",
  },
  agy: {
    iconUrl: agyIconUrl,
    colorIconUrl: agyColorIconUrl,
    accentClass: "text-[#6ee7b7]",
  },
  pi: {
    iconUrl: piIconUrl,
    colorIconUrl: piColorIconUrl,
    accentClass: "text-[#c084fc]",
  },
  claude: {
    iconUrl: claudeIconUrl,
    colorIconUrl: claudeColorIconUrl,
    accentClass: "text-[#e08b5f]",
  },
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

export function getExecutorColorIconUrl(harness: string): string | null {
  return lookupExecutorVisual(harness)?.colorIconUrl ?? null;
}

/**
 * Purely visual brand tint for executor marks in the composer parameter row.
 */
export function getExecutorAccentClass(
  harness: string | null | undefined,
): string {
  return lookupExecutorVisual(harness)?.accentClass ?? DEFAULT_EXECUTOR_ACCENT_CLASS;
}
