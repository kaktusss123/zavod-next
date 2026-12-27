import type { SnoozePreset } from "../stores/snooze.svelte.js";

function isEditableTarget(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) return false;
  return (
    target instanceof HTMLInputElement ||
    target instanceof HTMLTextAreaElement ||
    target.isContentEditable
  );
}

const ENABLED_BUTTON = "button:not(:disabled)";

export function focusFirstSnoozeButton(menu: HTMLElement | null): void {
  menu?.querySelector<HTMLButtonElement>(ENABLED_BUTTON)?.focus();
}

export function handleSnoozeMenuKeydown(event: KeyboardEvent): void {
  if (!(event.currentTarget instanceof HTMLElement) || isEditableTarget(event.target)) return;
  const buttons = Array.from(event.currentTarget.querySelectorAll<HTMLButtonElement>(ENABLED_BUTTON));
  if (buttons.length === 0) return;
  const current = buttons.findIndex(
    (button) => button === document.activeElement || button === event.target,
  );
  let next: number;
  switch (event.key) {
    case "ArrowDown":
      next = (current + 1) % buttons.length;
      break;
    case "ArrowUp":
      next = current <= 0 ? buttons.length - 1 : current - 1;
      break;
    case "Home":
      next = 0;
      break;
    case "End":
      next = buttons.length - 1;
      break;
    default:
      return;
  }
  event.preventDefault();
  buttons[next].focus();
}

export function listenForSnoozeDigits(
  getPresets: () => readonly SnoozePreset[],
  applySnooze: (until: number | null) => void,
): () => void {
  const handleDigitShortcut = (event: KeyboardEvent) => {
    if (
      event.defaultPrevented ||
      event.metaKey ||
      event.ctrlKey ||
      event.altKey ||
      isEditableTarget(event.target)
    ) {
      return;
    }
    if (event.key >= "1" && event.key <= "9") {
      const idx = Number.parseInt(event.key, 10) - 1;
      const preset = getPresets()[idx];
      if (!preset) return;
      event.preventDefault();
      event.stopPropagation();
      applySnooze(preset.resolveUntilMs(Date.now()));
    }
  };
  window.addEventListener("keydown", handleDigitShortcut);
  return () => window.removeEventListener("keydown", handleDigitShortcut);
}
