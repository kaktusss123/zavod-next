import { flushSync, mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import UserMessageBubble from "../../components/feed/UserMessageBubble.svelte";
import { formatMessageTime } from "../deliveryPresentation.js";
import type { XRayMessage } from "../xray.js";

describe("formatMessageTime", () => {
  const now = new Date(2026, 11, 22, 18, 22, 0).getTime(); // 22 Dec 2026 18:22 local

  it("formats today as HH:MM only", () => {
    const today = new Date(2026, 11, 22, 9, 5, 0).toISOString();
    expect(formatMessageTime(today, now)).toBe("09:05");
  });

  it("formats yesterday as 'вчера, HH:MM'", () => {
    const yesterday = new Date(2026, 11, 21, 23, 45, 0).toISOString();
    expect(formatMessageTime(yesterday, now)).toBe("вчера, 23:45");
  });

  it("formats earlier dates in the same year as 'D mon, HH:MM'", () => {
    const sameYear = new Date(2026, 4, 5, 14, 7, 0).toISOString(); // 5 May 2026
    expect(formatMessageTime(sameYear, now)).toBe("5 мая, 14:07");

    const earlierDec = new Date(2026, 11, 18, 18, 22, 0).toISOString();
    expect(formatMessageTime(earlierDec, now)).toBe("18 дек, 18:22");
  });

  it("formats dates from another year with the year included", () => {
    const prevYear = new Date(2025, 11, 28, 8, 30, 0).toISOString();
    expect(formatMessageTime(prevYear, now)).toBe("28 дек 2025, 08:30");
  });

  it("handles year boundary for yesterday cleanly (Jan 1 -> Dec 31)", () => {
    const jan1 = new Date(2026, 0, 1, 10, 0, 0).getTime();
    const dec31 = new Date(2025, 11, 31, 23, 59, 0).toISOString();
    expect(formatMessageTime(dec31, jan1)).toBe("вчера, 23:59");
  });

  it("returns null for empty or invalid timestamps", () => {
    expect(formatMessageTime(undefined, now)).toBeNull();
    expect(formatMessageTime("", now)).toBeNull();
    expect(formatMessageTime("not-a-date", now)).toBeNull();
  });
});

describe("UserMessageBubble date updates across local midnight", () => {
  let target: HTMLDivElement;

  beforeEach(() => {
    target = document.createElement("div");
    document.body.appendChild(target);
  });

  afterEach(() => {
    target.remove();
    vi.useRealTimers();
  });

  it("transitions a today timestamp to 'вчера, HH:MM' when local midnight passes", () => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date(2026, 11, 22, 23, 59, 30));

    const msgTime = new Date(2026, 11, 22, 23, 55, 0).toISOString();
    const message: XRayMessage = {
      id: "m1",
      seq: 1,
      role: "user",
      text: "Late night check",
      createdAt: msgTime,
      attachments: [],
      streaming: false,
    };

    const comp = mount(UserMessageBubble, {
      target,
      props: {
        segmentId: "seg-1",
        message,
      },
    });
    flushSync();

    const timeEl = target.querySelector<HTMLTimeElement>("time")!;
    expect(timeEl.getAttribute("datetime")).toBe(msgTime);
    expect(timeEl.textContent?.trim()).toBe("23:55");

    vi.advanceTimersByTime(60_000);
    flushSync();

    expect(timeEl.textContent?.trim()).toBe("вчера, 23:55");
    unmount(comp);
  });
});
