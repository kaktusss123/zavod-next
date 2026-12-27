import { flushSync, tick } from "svelte";

export function createMicrotaskFlusher(steps: number) {
  return async () => {
    flushSync();
    await tick();
    for (let i = 0; i < steps; i += 1) {
      await Promise.resolve();
    }
    flushSync();
  };
}
