export type ClipboardCopyStatus = "idle" | "copied" | "error";

/**
 * Local per-key clipboard copy controller with monotonic attempt tokens.
 * Prevents out-of-order clipboard resolutions and stale reset timers from
 * overwriting a newer copy result or leaking across switched rows.
 */
export class ClipboardCopyController {
  private statuses = $state<Record<string, ClipboardCopyStatus>>({});
  private tokens: Record<string, number> = Object.create(null);
  private timers: Record<string, ReturnType<typeof setTimeout>> =
    Object.create(null);
  private nextToken = 0;
  private destroyed = false;
  private readonly resetDelayMs: number;

  constructor(resetDelayMs = 2000) {
    this.resetDelayMs = resetDelayMs;
  }

  getStatus(key = "default"): ClipboardCopyStatus {
    return this.statuses[key] ?? "idle";
  }

  async copy(text: string, key = "default"): Promise<boolean> {
    if (this.destroyed) return false;
    const token = ++this.nextToken;
    this.tokens[key] = token;
    this.clearTimer(key);

    let ok = false;
    try {
      if (
        typeof navigator === "undefined" ||
        !navigator.clipboard ||
        typeof navigator.clipboard.writeText !== "function"
      ) {
        throw new Error("Clipboard API unavailable");
      }
      await navigator.clipboard.writeText(text);
      ok = true;
    } catch {
      ok = false;
    }

    if (this.destroyed || this.tokens[key] !== token) {
      return false;
    }

    this.statuses = { ...this.statuses, [key]: ok ? "copied" : "error" };
    this.timers[key] = setTimeout(() => {
      if (this.destroyed || this.tokens[key] !== token) {
        return;
      }
      delete this.timers[key];
      const next = { ...this.statuses };
      delete next[key];
      this.statuses = next;
    }, this.resetDelayMs);
    return ok;
  }

  reset(key?: string): void {
    if (key === undefined) {
      this.nextToken += 1;
      for (const timer of Object.values(this.timers)) {
        clearTimeout(timer);
      }
      this.timers = Object.create(null);
      this.tokens = Object.create(null);
      if (Object.keys(this.statuses).length > 0) {
        this.statuses = {};
      }
      return;
    }
    this.tokens[key] = ++this.nextToken;
    this.clearTimer(key);
    if (key in this.statuses) {
      const next = { ...this.statuses };
      delete next[key];
      this.statuses = next;
    }
  }

  destroy(): void {
    this.destroyed = true;
    this.reset();
  }

  private clearTimer(key: string): void {
    const existing = this.timers[key];
    if (existing !== undefined) {
      clearTimeout(existing);
      delete this.timers[key];
    }
  }
}
