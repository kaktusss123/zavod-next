/**
 * Appends an explicit `z-index` declaration onto a `bits-ui` floating wrapper or
 * content inline style string so transformed popovers layer cleanly above modals.
 */
export function mergeFloatingStyle(
  style: unknown,
  zIndex = "var(--zavod-z-popover-top, 65)",
): string {
  const base = typeof style === "string" ? style.trim() : "";
  if (!base) return `z-index: ${zIndex};`;
  return base.endsWith(";")
    ? `${base} z-index: ${zIndex};`
    : `${base}; z-index: ${zIndex};`;
}
