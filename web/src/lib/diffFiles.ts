import type { Schemas } from "../gen/client.js";

export type DiffFile = Schemas["DiffFile"];

export function diffFileKey(
  file: Pick<DiffFile, "projectName" | "path" | "staged">,
): string {
  return JSON.stringify([file.projectName, file.path, file.staged ? 1 : 0]);
}

export function createDiffKeySet(files: readonly DiffFile[] = []): Set<string> {
  const seen = new Set<string>();
  for (const file of files) {
    seen.add(diffFileKey(file));
  }
  return seen;
}

export function appendUniqueDiffFiles(
  target: DiffFile[],
  seen: Set<string>,
  incoming: readonly DiffFile[],
): boolean {
  for (const file of incoming) {
    const key = diffFileKey(file);
    if (seen.has(key)) return false;
    seen.add(key);
    target.push(file);
  }
  return true;
}

export function diffStatusTone(
  status: DiffFile["status"],
): "online" | "warning" | "danger" | "accent" | "neutral" {
  switch (status) {
    case "added":
      return "online";
    case "modified":
      return "warning";
    case "deleted":
      return "danger";
    case "renamed":
      return "accent";
    case "untracked":
      return "neutral";
  }
}

export function diffLineClass(line: string): string {
  if (line.startsWith("+") && !line.startsWith("+++")) {
    return "bg-diff-add-bg text-diff-add-text";
  }
  if (line.startsWith("-") && !line.startsWith("---")) {
    return "bg-diff-del-bg text-diff-del-text";
  }
  if (line.startsWith("@@")) {
    return "bg-diff-hunk-bg text-diff-hunk-text";
  }
  return "text-text-secondary";
}
