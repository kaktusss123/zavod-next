import {
  findSessionCardSelectButton,
  isDisabledControl,
  isUsableFocusTarget,
  restoreFocusWithoutTooltip,
} from "./focus.js";

export interface SidebarFocusRecovery {
  readonly region: "main" | "archive";
  readonly cardKey: string | null;
  readonly neighborKeys: readonly string[];
  readonly preferNeighbor: boolean;
  readonly skipArchiveSectionFallback?: boolean;
}

export interface SidebarFocusFallbackTargets {
  readonly isGlobalFiltering: boolean;
  readonly isArchiveFiltering: boolean;
  readonly searchInputEl: HTMLElement | null;
  readonly searchButtonEl: HTMLElement | null;
  readonly headerFallbackEl: HTMLElement | null;
}

export function hasUsableSidebarFocus(): boolean {
  return (
    isUsableFocusTarget(document.activeElement) &&
    !isDisabledControl(document.activeElement)
  );
}

function isFocusableControl(el: Element | null): el is HTMLElement {
  return isUsableFocusTarget(el) && !isDisabledControl(el);
}

function isVisibleInRect(elRect: DOMRect, containerRect: DOMRect): boolean {
  if (containerRect.height <= 0 || elRect.height <= 0) {
    return true;
  }
  const visibleTop = Math.max(elRect.top, containerRect.top);
  const visibleBottom = Math.min(elRect.bottom, containerRect.bottom);
  const visibleHeight = visibleBottom - visibleTop;
  const minRequired = Math.min(elRect.height, containerRect.height) * 0.5;
  return visibleHeight >= minRequired;
}

function isVisibleInScrollContainers(
  el: HTMLElement,
  containers: readonly (HTMLElement | null)[],
): boolean {
  const elRect = el.getBoundingClientRect();
  if (elRect.height <= 0) {
    return true;
  }
  for (const container of containers) {
    if (!container || !container.contains(el)) continue;
    if (!isVisibleInRect(elRect, container.getBoundingClientRect())) {
      return false;
    }
  }
  return true;
}

function getSidebarBodyContainer(
  sidebarEl: ParentNode | null,
): HTMLElement | null {
  return (
    sidebarEl?.querySelector<HTMLElement>('[data-testid="sidebar-body"]') ??
    null
  );
}

function getListScrollContainers(
  regionRoot: HTMLElement,
  region: SidebarFocusRecovery["region"],
  sidebarBody: HTMLElement | null,
): HTMLElement[] {
  const containers: HTMLElement[] = [];
  const primaryScroller =
    region === "archive"
      ? regionRoot.querySelector<HTMLElement>(
          '[data-testid="archive-scroll-list"]',
        )
      : regionRoot;
  if (primaryScroller) {
    containers.push(primaryScroller);
  }
  if (sidebarBody && sidebarBody !== primaryScroller) {
    containers.push(sidebarBody);
  }
  return containers;
}

function captureAdjacentCardKeys(card: HTMLElement): string[] {
  const keys: string[] = [];
  const nextSiblingKey =
    card.nextElementSibling?.getAttribute("data-session-card-key") ?? null;
  const prevSiblingKey =
    card.previousElementSibling?.getAttribute("data-session-card-key") ?? null;

  let nextKey = nextSiblingKey;
  let prevKey = prevSiblingKey;
  if (!nextKey || !prevKey) {
    const dayGroup = card.closest<HTMLElement>(
      '[data-testid^="archive-day-group-"]',
    );
    if (dayGroup) {
      if (!nextKey) {
        nextKey =
          dayGroup.nextElementSibling?.querySelector<HTMLElement>(
            "[data-session-card-key]",
          )?.dataset.sessionCardKey ?? null;
      }
      if (!prevKey && dayGroup.previousElementSibling) {
        const prevCards =
          dayGroup.previousElementSibling.querySelectorAll<HTMLElement>(
            "[data-session-card-key]",
          );
        prevKey = prevCards[prevCards.length - 1]?.dataset.sessionCardKey ?? null;
      }
    }
  }

  if (nextKey) keys.push(nextKey);
  if (prevKey) keys.push(prevKey);
  return keys;
}

export function captureSidebarFocusRecovery(
  sidebarEl: ParentNode | null,
  preferNeighbor = false,
  skipArchiveSectionFallback = false,
): SidebarFocusRecovery | null {
  const activeEl = document.activeElement;
  if (
    !sidebarEl ||
    !isUsableFocusTarget(activeEl) ||
    !sidebarEl.contains(activeEl) ||
    activeEl.matches('[data-testid="archive-load-more-btn"]')
  ) {
    return null;
  }

  const archiveSection = sidebarEl.querySelector<HTMLElement>(
    '[data-testid="archive-section"]',
  );
  const mainList = sidebarEl.querySelector<HTMLElement>(
    '[data-testid="sidebar-main-list"]',
  );

  let region: "main" | "archive" | null = null;
  if (archiveSection?.contains(activeEl)) {
    region = "archive";
  } else if (mainList?.contains(activeEl)) {
    region = "main";
  }
  if (!region) return null;

  const card = activeEl.closest<HTMLElement>("[data-session-card-key]");
  return {
    region,
    cardKey: card?.dataset.sessionCardKey ?? null,
    neighborKeys: card ? captureAdjacentCardKeys(card) : [],
    preferNeighbor,
    skipArchiveSectionFallback,
  };
}

export function restoreSidebarFocus(
  sidebarEl: ParentNode | null,
  recovery: SidebarFocusRecovery,
  targets: SidebarFocusFallbackTargets,
): void {
  const sidebarBody = getSidebarBodyContainer(sidebarEl);
  const bodyContainers = sidebarBody ? [sidebarBody] : [];

  if (sidebarEl) {
    const regionRoot = sidebarEl.querySelector<HTMLElement>(
      recovery.region === "archive"
        ? '[data-testid="archive-section"]'
        : '[data-testid="sidebar-main-list"]',
    );
    if (regionRoot) {
      const listScrollContainers = getListScrollContainers(
        regionRoot,
        recovery.region,
        sidebarBody,
      );
      if (!recovery.preferNeighbor && recovery.cardKey) {
        const sameCard = findSessionCardSelectButton(regionRoot, recovery.cardKey);
        if (
          isFocusableControl(sameCard) &&
          isVisibleInScrollContainers(sameCard, listScrollContainers)
        ) {
          restoreFocusWithoutTooltip(sameCard);
          return;
        }
      }
      for (const key of recovery.neighborKeys) {
        const neighbor = findSessionCardSelectButton(regionRoot, key);
        if (
          isFocusableControl(neighbor) &&
          isVisibleInScrollContainers(neighbor, listScrollContainers)
        ) {
          restoreFocusWithoutTooltip(neighbor);
          return;
        }
      }
      if (recovery.region === "archive" && !recovery.skipArchiveSectionFallback) {
        const selectors = targets.isArchiveFiltering
          ? [
              '[data-testid="archive-filter-input"]',
              '[data-testid="archive-group-toggle"]',
            ]
          : [
              '[data-testid="archive-group-toggle"]',
              '[data-testid="archive-filter-input"]',
            ];
        for (const selector of selectors) {
          const el = regionRoot.querySelector<HTMLElement>(selector);
          if (
            isFocusableControl(el) &&
            isVisibleInScrollContainers(el, bodyContainers)
          ) {
            restoreFocusWithoutTooltip(el);
            return;
          }
        }
      }
    }
  }

  if (targets.isGlobalFiltering) {
    if (
      isFocusableControl(targets.searchInputEl) &&
      isVisibleInScrollContainers(targets.searchInputEl, bodyContainers)
    ) {
      restoreFocusWithoutTooltip(targets.searchInputEl);
      return;
    }
    if (isFocusableControl(targets.searchButtonEl)) {
      restoreFocusWithoutTooltip(targets.searchButtonEl);
      return;
    }
  }

  restoreFocusWithoutTooltip(targets.headerFallbackEl);
}
