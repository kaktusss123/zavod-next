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

const EXECUTOR_ICON_URLS: Readonly<Record<string, string>> = {
  codex: codexIconUrl,
  agy: agyIconUrl,
  pi: piIconUrl,
  claude: claudeIconUrl,
};

export function getExecutorIconUrl(harness: string): string | null {
  const key = harness.trim().toLowerCase();
  return Object.prototype.hasOwnProperty.call(EXECUTOR_ICON_URLS, key)
    ? EXECUTOR_ICON_URLS[key]
    : null;
}
