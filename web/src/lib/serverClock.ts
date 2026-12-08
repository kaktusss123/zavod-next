/**
 * Computes the wall-clock offset (`serverMs - browserNowMs`) from an
 * authoritative `serverTime` field on a snapshot or history frame.
 */
export function computeServerClockOffsetMs(
  serverTime?: string | null,
  nowMs: number = Date.now(),
): number | null {
  if (!serverTime) return null;
  const serverMs = Date.parse(serverTime);
  if (!Number.isFinite(serverMs) || !Number.isFinite(nowMs)) return null;
  return serverMs - nowMs;
}

/**
 * Computes elapsed milliseconds from a confirmed `startedAt` timestamp adjusted
 * by the owning node's `serverTimeOffsetMs`. Returns `null` when `startedAt` is
 * missing/invalid or produces a negative duration.
 */
export function computeConfirmedElapsedMs(
  startedAt?: string | null,
  browserNowMs: number = Date.now(),
  serverTimeOffsetMs = 0,
): number | null {
  if (!startedAt) return null;
  const startMs = Date.parse(startedAt);
  if (!Number.isFinite(startMs) || !Number.isFinite(browserNowMs)) {
    return null;
  }
  const effectiveNow = browserNowMs + (Number.isFinite(serverTimeOffsetMs) ? serverTimeOffsetMs : 0);
  const elapsed = effectiveNow - startMs;
  if (!Number.isFinite(elapsed) || elapsed < 0) {
    return null;
  }
  return elapsed;
}

/**
 * Formats confirmed elapsed time as `M:SS` ONLY once it reaches 60 seconds.
 * Returns `null` under 60 seconds so short calls never show a ticking clock.
 */
export function formatElapsedClock(elapsedMs: number | null): string | null {
  if (elapsedMs === null || !Number.isFinite(elapsedMs) || elapsedMs < 60_000) {
    return null;
  }
  const totalSeconds = Math.floor(elapsedMs / 1000);
  const minutes = Math.floor(totalSeconds / 60);
  const seconds = totalSeconds % 60;
  return `${minutes}:${String(seconds).padStart(2, "0")}`;
}
