export interface DrawerSwipeState {
  id: number;
  x: number;
  y: number;
  baseOffset: number;
  closingSign: -1 | 1;
  captured: boolean;
}

export interface DrawerSwipeUpdate {
  swipe: DrawerSwipeState | null;
  isSwiping: boolean;
  offset: number;
  shouldClose: boolean;
}

function hasHorizontalScrollAncestor(
  target: EventTarget | null,
  boundary: HTMLElement | null,
): boolean {
  let node: HTMLElement | null =
    target instanceof HTMLElement
      ? target
      : target instanceof Node
        ? target.parentElement
        : null;
  while (node && node !== boundary) {
    if (node.scrollWidth > node.clientWidth + 1) {
      const overflowX =
        typeof window !== "undefined"
          ? window.getComputedStyle(node).overflowX
          : "";
      if (
        node.hasAttribute("data-horizontal-scroll") ||
        overflowX === "auto" ||
        overflowX === "scroll"
      ) {
        return true;
      }
    }
    node = node.parentElement;
  }
  return false;
}

function readCurrentTranslateOffset(
  el: HTMLElement | null,
  left: boolean,
  sheet: boolean,
): number {
  if (!el || typeof window === "undefined") return 0;
  const rect = el.getBoundingClientRect();
  if (sheet) {
    if (rect.height > 0 && window.innerHeight > 0) {
      return Math.min(rect.height, Math.max(0, rect.bottom - window.innerHeight));
    }
  } else if (rect.width > 0) {
    if (left) {
      return Math.max(-rect.width, Math.min(0, rect.left));
    }
    if (window.innerWidth > 0) {
      return Math.min(rect.width, Math.max(0, rect.right - window.innerWidth));
    }
  }
  const raw = window.getComputedStyle(el).translate;
  if (!raw || raw === "none") return 0;
  const parts = raw.trim().split(/\s+/);
  const token = sheet ? parts[1] : parts[0];
  if (!token || !token.endsWith("px")) return 0;
  const value = Number.parseFloat(token);
  return Number.isFinite(value) ? value : 0;
}

export function startDrawerSwipe(
  event: PointerEvent,
  opts: {
    left: boolean;
    sheet: boolean;
    drawerEl: HTMLElement | null;
    sheetHandleEl: HTMLElement | null;
  },
): DrawerSwipeUpdate | null {
  const baseOffset = readCurrentTranslateOffset(
    opts.drawerEl,
    opts.left,
    opts.sheet,
  );
  const closingSign: -1 | 1 = !opts.sheet && opts.left ? -1 : 1;
  if (opts.sheet) {
    if (!opts.sheetHandleEl?.contains(event.target as Node | null)) return null;
    try {
      (event.currentTarget as HTMLElement).setPointerCapture?.(event.pointerId);
    } catch {
      // Ignore pointer capture errors in synthetic test environments.
    }
    return {
      swipe: {
        id: event.pointerId,
        x: event.clientX,
        y: event.clientY,
        baseOffset,
        closingSign,
        captured: true,
      },
      isSwiping: true,
      offset: baseOffset,
      shouldClose: false,
    };
  }

  if (event.pointerType === "mouse") return null;
  if (
    hasHorizontalScrollAncestor(
      event.target,
      event.currentTarget as HTMLElement | null,
    )
  ) {
    return null;
  }
  return {
    swipe: {
      id: event.pointerId,
      x: event.clientX,
      y: event.clientY,
      baseOffset,
      closingSign,
      captured: false,
    },
    isSwiping: baseOffset !== 0,
    offset: baseOffset,
    shouldClose: false,
  };
}

export function moveDrawerSwipe(
  event: PointerEvent,
  swipe: DrawerSwipeState | null,
  opts: {
    left: boolean;
    sheet: boolean;
    drawerEl: HTMLElement | null;
  },
): DrawerSwipeUpdate | null {
  if (!swipe || swipe.id !== event.pointerId) return null;
  const dx = event.clientX - swipe.x;
  const dy = event.clientY - swipe.y;

  if (opts.sheet) {
    const maxExtent = opts.drawerEl?.offsetHeight ?? 0;
    const raw = Math.max(0, swipe.baseOffset + dy);
    return {
      swipe,
      isSwiping: true,
      offset: maxExtent > 0 ? Math.min(maxExtent, raw) : raw,
      shouldClose: false,
    };
  }

  if (!swipe.captured && Math.abs(dx) <= Math.abs(dy)) {
    return {
      swipe,
      isSwiping: swipe.baseOffset !== 0,
      offset: swipe.baseOffset,
      shouldClose: false,
    };
  }

  const maxExtent = opts.drawerEl?.offsetWidth ?? 0;
  const raw = opts.left
    ? Math.min(0, swipe.baseOffset + dx)
    : Math.max(0, swipe.baseOffset + dx);
  const nextOffset =
    maxExtent > 0
      ? opts.left
        ? Math.max(-maxExtent, raw)
        : Math.min(maxExtent, raw)
      : raw;

  if (!swipe.captured && Math.abs(nextOffset - swipe.baseOffset) > 10) {
    swipe.captured = true;
    try {
      (event.currentTarget as HTMLElement).setPointerCapture?.(event.pointerId);
    } catch {
      // Ignore pointer capture errors.
    }
  }

  return {
    swipe,
    isSwiping: true,
    offset: nextOffset,
    shouldClose: false,
  };
}

export function endDrawerSwipe(
  event: PointerEvent,
  swipe: DrawerSwipeState | null,
  offset: number,
  sheet: boolean,
): DrawerSwipeUpdate | null {
  if (!swipe || swipe.id !== event.pointerId) return null;
  if (
    event.type === "lostpointercapture" &&
    event.target !== event.currentTarget
  ) {
    return null;
  }
  const closingDelta = (offset - swipe.baseOffset) * swipe.closingSign;
  const shouldClose =
    event.type === "pointerup" && closingDelta >= (sheet ? 80 : 60);
  return {
    swipe: null,
    isSwiping: false,
    offset: shouldClose ? offset : 0,
    shouldClose,
  };
}
