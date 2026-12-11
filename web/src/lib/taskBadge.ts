import { cubicOut } from "svelte/easing";
import { crossfade } from "svelte/transition";

function prefersReducedMotion(): boolean {
  if (typeof window === "undefined" || typeof window.matchMedia !== "function") {
    return false;
  }
  return window.matchMedia("(prefers-reduced-motion: reduce)").matches;
}

export const [sendTaskBadge, receiveTaskBadge] = crossfade({
  duration: () => (prefersReducedMotion() ? 0 : 220),
  easing: cubicOut,
  fallback() {
    return {
      duration: prefersReducedMotion() ? 0 : 120,
      easing: cubicOut,
      css: (t) => `opacity: ${t};`,
    };
  },
});

export function extractPrimaryTaskRef(
  projects: readonly { readonly agentKitTaskRef?: string | null }[] | null | undefined,
): string | null {
  if (!projects || projects.length === 0) return null;
  for (const project of projects) {
    const ref = project.agentKitTaskRef?.trim();
    if (ref) return ref;
  }
  return null;
}
