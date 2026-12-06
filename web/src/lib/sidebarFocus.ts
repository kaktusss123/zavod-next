import type { SessionSummary } from "../gen/client.js";
import {
  findSessionCardSelectButton,
  isDisabledControl,
  isUsableFocusTarget,
  restoreFocusWithoutTooltip,
} from "./focus.js";
import { sessionAddressKey } from "./sessionList.js";

export interface CardFocusRecovery {
  readonly source: "active" | "archive";
  readonly removedKey: string;
  readonly fallbackKeys: readonly string[];
}

export function hasUsableSidebarFocus(): boolean {
  return (
    isUsableFocusTarget(document.activeElement) &&
    !isDisabledControl(document.activeElement)
  );
}

export function captureNeighborCardKeys(
  item: SessionSummary,
  list: readonly SessionSummary[],
): string[] {
  const key = sessionAddressKey(item.nodeId, item.id);
  const idx = list.findIndex(
    (entry) => sessionAddressKey(entry.nodeId, entry.id) === key,
  );
  const fallbacks: string[] = [];
  if (idx >= 0) {
    if (idx + 1 < list.length) {
      fallbacks.push(sessionAddressKey(list[idx + 1].nodeId, list[idx + 1].id));
    }
    if (idx - 1 >= 0) {
      fallbacks.push(sessionAddressKey(list[idx - 1].nodeId, list[idx - 1].id));
    }
  }
  return fallbacks;
}

export function captureCardRemovalRecovery(
  source: "active" | "archive",
  item: SessionSummary,
  triggerEl: HTMLElement | null,
  list: readonly SessionSummary[],
): CardFocusRecovery | null {
  const wasFocused =
    triggerEl !== null &&
    (document.activeElement === triggerEl ||
      triggerEl.contains(document.activeElement));
  if (!wasFocused) return null;
  return {
    source,
    removedKey: sessionAddressKey(item.nodeId, item.id),
    fallbackKeys: captureNeighborCardKeys(item, list),
  };
}

export function restoreFocusAfterCardRemoval(
  root: ParentNode | null,
  recovery: CardFocusRecovery,
  archiveToggleWillSurvive: boolean,
  fallbackEl: HTMLElement | null,
): void {
  if (root) {
    for (const key of recovery.fallbackKeys) {
      const btn = findSessionCardSelectButton(root, key);
      if (btn) {
        restoreFocusWithoutTooltip(btn);
        return;
      }
    }
    if (archiveToggleWillSurvive) {
      const archiveToggle = root.querySelector<HTMLButtonElement>(
        '[data-testid="archive-group-toggle"]',
      );
      if (archiveToggle && isUsableFocusTarget(archiveToggle)) {
        restoreFocusWithoutTooltip(archiveToggle);
        return;
      }
    }
  }
  restoreFocusWithoutTooltip(fallbackEl);
}
