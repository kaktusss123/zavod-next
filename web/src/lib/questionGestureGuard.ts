import {
  shouldGuardQuestionClick,
  type QuestionAdvanceGuard,
} from "./dialogAnswers.js";

export interface ClickCoords {
  readonly x: number | null;
  readonly y: number | null;
}

export interface ClickGuardResult {
  readonly allowed: boolean;
  readonly coords: ClickCoords;
}

interface PointerGesture {
  readonly addressKey: string;
  cancelled: boolean;
}

interface KeyGesture {
  readonly key: "Enter" | " ";
  readonly addressKey: string;
  used: boolean;
  released: boolean;
  releasedAt: number | null;
  cancelled: boolean;
}

const NO_COORDS: ClickCoords = Object.freeze({ x: null, y: null });
const SPACE_RELEASE_CLICK_WINDOW_MS = 50;

export function extractClickCoords(event: MouseEvent): ClickCoords {
  if (
    event.detail > 0 ||
    (typeof event.clientX === "number" && event.clientX !== 0) ||
    (typeof event.clientY === "number" && event.clientY !== 0)
  ) {
    return {
      x: typeof event.clientX === "number" ? event.clientX : null,
      y: typeof event.clientY === "number" ? event.clientY : null,
    };
  }
  return NO_COORDS;
}

/**
 * Tracks in-flight pointer and keyboard gestures locally on QuestionDock so
 * switching the active question/mode invalidates stale gestures (dblclick,
 * double-tap, held Enter, Space-before-keyup, pointerdown-before-release)
 * without global listeners or cooldown delays on deliberate new input.
 */
export class QuestionGestureGuard {
  private currentAddressKey: string | null = null;
  private lastAdvance:
    | (QuestionAdvanceGuard & { readonly sessionKey: string })
    | null = null;
  private pointerGesture: PointerGesture | null = null;
  private keyGesture: KeyGesture | null = null;
  private spaceReleaseTimer: ReturnType<typeof setTimeout> | null = null;

  private clearKeyGesture(): void {
    if (this.spaceReleaseTimer !== null) {
      clearTimeout(this.spaceReleaseTimer);
      this.spaceReleaseTimer = null;
    }
    this.keyGesture = null;
  }

  onWindowBlur(): void {
    this.pointerGesture = null;
    this.clearKeyGesture();
  }

  dispose(): void {
    this.onWindowBlur();
  }

  syncAddress(addressKey: string | null): void {
    if (addressKey === this.currentAddressKey) return;
    const hadPrevious = this.currentAddressKey !== null;
    this.currentAddressKey = addressKey;
    if (hadPrevious) {
      this.invalidateActiveGestures();
    }
  }

  invalidateActiveGestures(): void {
    if (this.pointerGesture) this.pointerGesture.cancelled = true;
    if (this.keyGesture) this.keyGesture.cancelled = true;
  }

  onPointerDown(event: PointerEvent): void {
    if (event.pointerType !== "touch" && event.button !== 0) return;
    this.clearKeyGesture();
    if (!this.currentAddressKey) {
      this.pointerGesture = null;
      return;
    }
    this.pointerGesture = {
      addressKey: this.currentAddressKey,
      cancelled: false,
    };
  }

  onKeyDown(event: KeyboardEvent): void {
    if (event.key !== "Enter" && event.key !== " ") return;
    if (event.isComposing || event.keyCode === 229) return;
    if (event.target instanceof HTMLTextAreaElement) {
      if (
        event.key === " " ||
        this.currentAddressKey?.endsWith(":json") ||
        event.shiftKey ||
        event.altKey ||
        event.ctrlKey ||
        event.metaKey
      ) {
        return;
      }
    }
    if (
      event.key === " " &&
      event.target instanceof HTMLInputElement &&
      event.target.type === "radio"
    ) {
      return;
    }
    if (event.repeat) {
      event.preventDefault();
      event.stopPropagation();
      return;
    }
    this.pointerGesture = null;
    this.clearKeyGesture();
    if (!this.currentAddressKey) {
      return;
    }
    this.keyGesture = {
      key: event.key,
      addressKey: this.currentAddressKey,
      used: false,
      released: false,
      releasedAt: null,
      cancelled: false,
    };
  }

  onKeyUp(event: KeyboardEvent): void {
    if (!this.keyGesture || event.key !== this.keyGesture.key) return;
    if (this.keyGesture.key === " ") {
      const kg = this.keyGesture;
      kg.released = true;
      kg.releasedAt = Date.now();
      if (this.spaceReleaseTimer !== null) {
        clearTimeout(this.spaceReleaseTimer);
      }
      this.spaceReleaseTimer = setTimeout(() => {
        if (this.keyGesture === kg) {
          this.clearKeyGesture();
        }
      }, 0);
    } else {
      this.clearKeyGesture();
    }
  }

  authorizeSubmit(
    addressKey: string,
    requestId: string,
    sessionKey: string,
    event?: MouseEvent,
  ): ClickGuardResult {
    const coords = event ? extractClickCoords(event) : NO_COORDS;
    if (addressKey !== this.currentAddressKey) {
      return { allowed: false, coords };
    }

    if (!event || event.detail === 0) {
      if (this.keyGesture) {
        const kg = this.keyGesture;
        if (kg.released) {
          this.clearKeyGesture();
          const expired =
            kg.releasedAt !== null &&
            Date.now() - kg.releasedAt > SPACE_RELEASE_CLICK_WINDOW_MS;
          if (
            !expired &&
            (kg.cancelled || kg.used || kg.addressKey !== addressKey)
          ) {
            return { allowed: false, coords };
          }
        } else {
          if (kg.cancelled || kg.used || kg.addressKey !== addressKey) {
            return { allowed: false, coords };
          }
          kg.used = true;
        }
      }
    } else {
      this.clearKeyGesture();
      if (this.pointerGesture) {
        const pg = this.pointerGesture;
        this.pointerGesture = null;
        if (pg.cancelled || pg.addressKey !== addressKey) {
          return { allowed: false, coords };
        }
      }
    }

    if (event) {
      const scopedAdvance =
        this.lastAdvance && this.lastAdvance.sessionKey === sessionKey
          ? this.lastAdvance
          : null;
      if (
        shouldGuardQuestionClick(
          scopedAdvance,
          requestId,
          coords,
          Date.now(),
          event.detail,
        )
      ) {
        return { allowed: false, coords };
      }
    }

    return { allowed: true, coords };
  }

  recordAdvance(
    sessionKey: string,
    fromRequestId: string,
    coords: ClickCoords,
  ): void {
    this.lastAdvance = {
      sessionKey,
      at: Date.now(),
      fromRequestId,
      x: coords.x,
      y: coords.y,
    };
  }
}
