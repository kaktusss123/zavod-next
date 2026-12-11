import { describe, expect, it } from "vitest";
import {
  formatChangeRequestNumber,
  orderChangeRequestsForSummary,
  safeExternalHttpUrl,
  summarizeChangeRequests,
  type ChangeRequest,
} from "../crq.js";

function makeCRQ(overrides: Partial<ChangeRequest> = {}): ChangeRequest {
  return {
    provider: "github",
    host: "github.com",
    repoPath: "org/repo",
    number: 47,
    url: "https://github.com/org/repo/pull/47",
    state: "open",
    ciState: "passed",
    source: "branch",
    updatedAt: "2026-12-11T12:00:00Z",
    ...overrides,
  };
}

describe("crq helpers", () => {
  it("applies exact 4Zh state and CI priority across mixed providers", () => {
    const summary = summarizeChangeRequests([
      makeCRQ({ provider: "github", state: "merged", ciState: "passed", number: 47 }),
      makeCRQ({ provider: "gitlab", state: "draft", ciState: "running", number: 223 }),
      makeCRQ({ provider: "gitlab", state: "open", ciState: "failed", number: 93 }),
    ]);

    expect(summary).not.toBeNull();
    expect(summary?.providers).toEqual(["github", "gitlab"]);
    expect(summary?.count).toBe(3);
    expect(summary?.state).toBe("open");
    expect(summary?.ciState).toBe("failed");
    expect(summary?.ariaLabel).toContain("GitHub и GitLab");
    expect(summary?.ariaLabel).toContain("запросов 3");
    expect(summary?.ariaLabel).toContain("Открыт");
    expect(summary?.ariaLabel).toContain("Ошибка");
  });

  it("marks CI as passed only when every change request passed", () => {
    const allPassed = summarizeChangeRequests([
      makeCRQ({ number: 1, ciState: "passed" }),
      makeCRQ({ number: 2, ciState: "passed" }),
    ]);
    expect(allPassed?.ciState).toBe("passed");

    const oneUnknown = summarizeChangeRequests([
      makeCRQ({ number: 1, ciState: "passed" }),
      makeCRQ({ number: 2, ciState: "unknown" }),
    ]);
    expect(oneUnknown?.ciState).toBeNull();
  });

  it("formats GitHub #N and GitLab !N and sanitizes external URLs", () => {
    expect(formatChangeRequestNumber({ provider: "github", number: 92 })).toBe("#92");
    expect(formatChangeRequestNumber({ provider: "gitlab", number: 93 })).toBe("!93");
    expect(safeExternalHttpUrl("https://github.com/org/repo/pull/1")).toBe(
      "https://github.com/org/repo/pull/1",
    );
    expect(safeExternalHttpUrl("javascript:alert(1)")).toBeNull();
  });

  it("sorts failed CI first only when there are more than 4 rows", () => {
    const five = [
      makeCRQ({ number: 1, ciState: "passed" }),
      makeCRQ({ number: 2, ciState: "running" }),
      makeCRQ({ number: 3, ciState: "passed" }),
      makeCRQ({ number: 4, ciState: "passed" }),
      makeCRQ({ number: 5, ciState: "failed" }),
    ];
    const ordered = orderChangeRequestsForSummary(five);
    expect(ordered[0]?.number).toBe(5);
  });
});
