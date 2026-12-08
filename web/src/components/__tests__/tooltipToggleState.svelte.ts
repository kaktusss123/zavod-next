export function createTooltipToggleState(initialDisabled = false) {
  let disabled = $state(initialDisabled);
  return {
    get disabled() {
      return disabled;
    },
    set disabled(next: boolean) {
      disabled = next;
    },
  };
}
