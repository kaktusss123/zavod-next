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

export function resolvePrimaryTaskRef(
  sessionTask: { readonly key?: string | null } | null | undefined,
  projects: readonly { readonly agentKitTaskRef?: string | null }[] | null | undefined,
  fallbackRef?: string | null,
): string | null {
  const explicit = sessionTask?.key?.trim();
  if (explicit) return explicit;
  return extractPrimaryTaskRef(projects) ?? (fallbackRef?.trim() || null);
}
