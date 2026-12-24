import { describe, expect, it } from "vitest";
import {
  crqCIColorClass,
  crqStateColorClass,
  formatChangeRequestKind,
  formatChangeRequestNumber,
  formatRefreshChangeRequestsLabel,
  formatRelatedChangeRequestsHeading,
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
  it("keeps manual waits distinct from queued checks without masking failures", () => {
    const clean = makeCRQ({ ciState: "pending", ciManualState: "manual_clean" });
    const warning = makeCRQ({ ciState: "pending", ciManualState: "manual_warning" });
    expect(summarizeChangeRequests([clean, makeCRQ({ ciState: "pending" })])?.ciState).toBe("pending");
    expect(summarizeChangeRequests([clean, warning])?.ciState).toBe("manual_warning");
    expect(summarizeChangeRequests([warning, makeCRQ({ ciState: "failed" })])?.ciState).toBe("failed");
  });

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

  it("marks CI as passed when every CRQ with CI passed, ignoring none/skipped but not unknown", () => {
    const allPassed = summarizeChangeRequests([
      makeCRQ({ number: 1, ciState: "passed" }),
      makeCRQ({ number: 2, ciState: "passed" }),
    ]);
    expect(allPassed?.ciState).toBe("passed");

    const passedAndNone = summarizeChangeRequests([
      makeCRQ({ number: 1, ciState: "passed" }),
      makeCRQ({ number: 2, ciState: "none" }),
    ]);
    expect(passedAndNone?.ciState).toBe("passed");

    const passedAndSkipped = summarizeChangeRequests([
      makeCRQ({ number: 1, ciState: "passed" }),
      makeCRQ({ number: 2, ciState: "skipped" }),
    ]);
    expect(passedAndSkipped?.ciState).toBe("passed");

    const onlyNone = summarizeChangeRequests([
      makeCRQ({ number: 1, ciState: "none" }),
      makeCRQ({ number: 2, ciState: "none" }),
    ]);
    expect(onlyNone?.ciState).toBeNull();

    const failedAndNone = summarizeChangeRequests([
      makeCRQ({ number: 1, ciState: "failed" }),
      makeCRQ({ number: 2, ciState: "none" }),
    ]);
    expect(failedAndNone?.ciState).toBe("failed");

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

  it("picks provider-specific PR/MR labels and falls back to CRQ when empty or mixed", () => {
    const gh1 = makeCRQ({ provider: "github", number: 1 });
    const gh2 = makeCRQ({ provider: "github", number: 2 });
    const gl1 = makeCRQ({ provider: "gitlab", number: 10 });
    const gl2 = makeCRQ({ provider: "gitlab", number: 11 });

    expect(formatChangeRequestKind([])).toBe("CRQ");
    expect(formatChangeRequestKind([gh1])).toBe("PR");
    expect(formatChangeRequestKind([gl1])).toBe("MR");
    expect(formatChangeRequestKind([gh1, gl1])).toBe("CRQ");

    expect(formatRelatedChangeRequestsHeading([gh1])).toBe("Связанный PR");
    expect(formatRelatedChangeRequestsHeading([gh1, gh2])).toBe("Связанные PR");
    expect(formatRelatedChangeRequestsHeading([gl1])).toBe("Связанный MR");
    expect(formatRelatedChangeRequestsHeading([gl1, gl2])).toBe("Связанные MR");
    expect(formatRelatedChangeRequestsHeading([gh1, gl1])).toBe("Связанные CRQ");

    expect(formatRefreshChangeRequestsLabel([])).toBe("Обновить CRQ и CI");
    expect(formatRefreshChangeRequestsLabel([gh1])).toBe("Обновить PR и CI");
    expect(formatRefreshChangeRequestsLabel([gl1])).toBe("Обновить MR и CI");
    expect(formatRefreshChangeRequestsLabel([gh1, gl1])).toBe("Обновить CRQ и CI");
  });

  it("maps CRQ and CI states to saturated lamp tokens with distinct merged color", () => {
    expect(crqStateColorClass("open")).toBe("text-status-running");
    expect(crqStateColorClass("merged")).toBe("text-status-merged");
    expect(crqStateColorClass("draft")).toBe("text-status-warning");
    expect(crqStateColorClass("closed")).toBe("text-status-danger");
    expect(crqStateColorClass("unknown")).toBe("text-text-secondary");

    expect(crqCIColorClass("passed")).toBe("text-status-running");
    expect(crqCIColorClass("failed")).toBe("text-status-danger");
    expect(crqCIColorClass("running")).toBe("text-status-warning");
    expect(crqCIColorClass("pending")).toBe("text-status-warning");
    expect(crqCIColorClass("cancelled")).toBe("text-text-secondary");
    expect(crqCIColorClass("skipped")).toBe("text-text-secondary");
    expect(crqCIColorClass("none")).toBe("text-text-secondary");
    expect(crqCIColorClass("unknown")).toBe("text-text-secondary");
  });
});
