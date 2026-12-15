import { afterEach, describe, expect, it, vi } from "vitest";
import type { NodeInfo, NodeQuotasResponse } from "../../gen/client.js";
import { createMockApi } from "../../components/__tests__/shellFixtures.js";
import {
  QUOTA_COLOR_CRITICAL,
  QUOTA_COLOR_NORMAL,
  QUOTA_COLOR_WARNING,
  QUOTA_ICON_NORMAL,
  QUOTA_TRACK_DEPLETED,
  QUOTA_TRACK_NORMAL,
  SPLIT_LOWER_SPAN_DEG,
  SPLIT_LOWER_START_DEG,
  SPLIT_UPPER_SPAN_DEG,
  SPLIT_UPPER_START_DEG,
  buildQuotaRingModel,
  describeRingArc,
  formatQuotaResetCountdown,
  getQuotaBand,
  getQuotaColor,
  resolveQuotaContextNodeId,
} from "../../lib/quotas.js";
import { QuotasStore } from "../quotas.svelte.js";

function makeNode(overrides: Partial<NodeInfo> = {}): NodeInfo {
  return {
    nodeId: "node-local",
    name: "work-mac",
    role: "local",
    state: "online",
    nodeEpoch: "ep-1",
    supportsQuotas: true,
    capabilities: [],
    ...overrides,
  };
}

function makeQuotas(
  overrides: Partial<NodeQuotasResponse> = {},
): NodeQuotasResponse {
  return {
    fetchedAt: "2026-12-15T04:00:00Z",
    harnesses: [
      {
        harness: "codex",
        status: "ok",
        planType: "pro",
        fetchedAt: "2026-12-15T04:00:00Z",
        pools: [
          {
            id: "codex",
            name: "Codex",
            isPrimary: true,
            windows: [
              {
                kind: "weekly",
                remainingPercent: 76,
                usedPercent: 24,
                durationMinutes: 10080,
                resetAt: "2026-12-17T00:00:00Z",
              },
            ],
          },
        ],
      },
    ],
    ...overrides,
  };
}

describe("quotas pure helpers", () => {
  it("classifies spent thresholds unrounded (<=70 normal, 70..90 amber, >90 red)", () => {
    expect(getQuotaBand(0)).toBe("normal");
    expect(getQuotaBand(70)).toBe("normal");
    expect(getQuotaColor(70)).toBe(QUOTA_COLOR_NORMAL);

    expect(getQuotaBand(70.01)).toBe("warning");
    expect(getQuotaColor(70.01)).toBe(QUOTA_COLOR_WARNING);
    expect(getQuotaBand(90)).toBe("warning");
    expect(getQuotaColor(90)).toBe(QUOTA_COLOR_WARNING);

    expect(getQuotaBand(90.01)).toBe("critical");
    expect(getQuotaColor(90.01)).toBe(QUOTA_COLOR_CRITICAL);
    expect(getQuotaBand(100)).toBe("critical");
  });

  it("builds 1:2 split ring for 5h+weekly and continuous single ring for weekly-only", () => {
    const agySplit = buildQuotaRingModel({
      harness: "agy",
      status: "ok",
      fetchedAt: "2026-12-15T04:00:00Z",
      pools: [
        {
          id: "gemini",
          name: "Gemini Models",
          isPrimary: true,
          windows: [
            { kind: "5h", remainingPercent: 25, usedPercent: 75, durationMinutes: 300 },
            { kind: "weekly", remainingPercent: 80, usedPercent: 20, durationMinutes: 10080 },
          ],
        },
        {
          id: "3p",
          name: "Claude and GPT models",
          isPrimary: false,
          windows: [
            { kind: "5h", remainingPercent: 40, usedPercent: 60, disabled: true },
            { kind: "weekly", remainingPercent: 0, usedPercent: 100 },
          ],
        },
      ],
    });
    expect(agySplit?.kind).toBe("split");
    if (agySplit?.kind !== "split") throw new Error("expected split");
    expect(agySplit.pool.id).toBe("gemini");
    // Independent arc colors: 5h spent 75% -> amber, weekly spent 20% -> calm chalk.
    expect(agySplit.upper.fillColor).toBe(QUOTA_COLOR_WARNING);
    expect(agySplit.lower.fillColor).toBe(QUOTA_COLOR_NORMAL);
    expect(agySplit.upper.trackColor).toBe(QUOTA_TRACK_NORMAL);
    expect(agySplit.lower.trackColor).toBe(QUOTA_TRACK_NORMAL);
    // Secondary pool depletion (Claude 0%) MUST NOT tint the Gemini ring center icon red.
    expect(agySplit.iconColor).toBe(QUOTA_ICON_NORMAL);

    // Exact 1:2 arc geometry: 104° upper (-142 -> -38, sweep=1), 208° lower (194 -> -14, sweep=0, largeArc=1).
    expect(agySplit.upper.trackPath).toBe(
      describeRingArc(18, 18, 14, SPLIT_UPPER_START_DEG, SPLIT_UPPER_START_DEG + SPLIT_UPPER_SPAN_DEG, 1),
    );
    expect(agySplit.lower.trackPath).toBe(
      describeRingArc(18, 18, 14, SPLIT_LOWER_START_DEG, SPLIT_LOWER_START_DEG - SPLIT_LOWER_SPAN_DEG, 0),
    );
    expect(agySplit.upper.trackPath).toContain("A 14 14 0 0 1 ");
    expect(agySplit.lower.trackPath).toContain("A 14 14 0 1 0 ");

    const proSingle = buildQuotaRingModel({
      harness: "codex",
      status: "ok",
      planType: "pro",
      fetchedAt: "2026-12-15T04:00:00Z",
      pools: [
        {
          id: "codex",
          name: "Codex",
          isPrimary: true,
          windows: [{ kind: "weekly", remainingPercent: 0, usedPercent: 100, durationMinutes: 10080 }],
        },
      ],
    });
    expect(proSingle?.kind).toBe("single");
    if (proSingle?.kind !== "single") throw new Error("expected single");
    expect(proSingle.depleted).toBe(true);
    expect(proSingle.trackColor).toBe(QUOTA_TRACK_DEPLETED);
    expect(proSingle.iconColor).toBe(QUOTA_COLOR_CRITICAL);
  });

  it("resolves sidebar footer context node with exact priority", () => {
    const nodes: Record<string, NodeInfo> = {
      "node-local": makeNode({ nodeId: "node-local" }),
      "node-peer": makeNode({ nodeId: "node-peer", role: "node" }),
      "node-draft": makeNode({ nodeId: "node-draft", role: "node" }),
    };

    expect(
      resolveQuotaContextNodeId({
        selectedNodeFilter: "node-peer",
        activeSessionNodeId: "node-draft",
        draftNodeId: "node-local",
        localNodeId: "node-local",
        nodes,
      }),
    ).toBe("node-peer");

    expect(
      resolveQuotaContextNodeId({
        selectedNodeFilter: "all",
        activeSessionNodeId: "node-peer",
        draftNodeId: "node-draft",
        localNodeId: "node-local",
        nodes,
      }),
    ).toBe("node-peer");

    expect(
      resolveQuotaContextNodeId({
        selectedNodeFilter: "all",
        activeSessionNodeId: null,
        draftNodeId: "node-draft",
        localNodeId: "node-local",
        nodes,
      }),
    ).toBe("node-draft");

    expect(
      resolveQuotaContextNodeId({
        selectedNodeFilter: "all",
        activeSessionNodeId: null,
        draftNodeId: null,
        localNodeId: "node-local",
        nodes,
      }),
    ).toBe("node-local");
  });

  it("formats relative reset countdowns in Russian", () => {
    const base = Date.parse("2026-12-15T10:00:00Z");
    expect(formatQuotaResetCountdown("2026-12-15T12:11:30Z", base)).toBe("через 2ч 11м");
    expect(formatQuotaResetCountdown("2026-12-17T06:00:00Z", base)).toBe("через 1д 20ч");
    expect(formatQuotaResetCountdown("2026-12-15T10:00:30Z", base)).toBe("через <1м");
    expect(formatQuotaResetCountdown("2026-12-15T09:59:00Z", base)).toBe("скоро");
    expect(formatQuotaResetCountdown(undefined, base)).toBeNull();
  });
});

describe("QuotasStore", () => {
  afterEach(() => {
    vi.useRealTimers();
  });

  it("loads only online supportsQuotas nodes in ensureLoaded and skips offline/legacy nodes", async () => {
    const getNodeQuotas = vi.fn(async (_nodeId: string, _force?: boolean) => makeQuotas());
    const api = createMockApi({ getNodeQuotas });
    const store = new QuotasStore(api);

    await store.ensureLoaded([
      makeNode({ nodeId: "node-local", state: "online", supportsQuotas: true }),
      makeNode({ nodeId: "node-peer", role: "node", state: "online", supportsQuotas: true }),
      makeNode({ nodeId: "node-offline", role: "node", state: "offline", supportsQuotas: true }),
      makeNode({ nodeId: "node-legacy", role: "node", state: "online", supportsQuotas: undefined }),
    ]);

    expect(getNodeQuotas).toHaveBeenCalledTimes(2);
    expect(getNodeQuotas).toHaveBeenCalledWith("node-local", false);
    expect(getNodeQuotas).toHaveBeenCalledWith("node-peer", false);
    expect(store.byNode["node-local"]).toBeDefined();
    expect(store.byNode["node-peer"]).toBeDefined();
    expect(store.byNode["node-offline"]).toBeUndefined();
    expect(store.byNode["node-legacy"]).toBeUndefined();
    store.destroy();
  });

  it("preserves cached snapshot during stale-while-revalidate refresh and guards out-of-order responses", async () => {
    let resolveSlow!: (v: NodeQuotasResponse) => void;
    let resolveForce!: (v: NodeQuotasResponse) => void;
    const getNodeQuotas = vi.fn((_nodeId: string, force?: boolean) => {
      if (force) {
        return new Promise<NodeQuotasResponse>((r) => {
          resolveForce = r;
        });
      }
      return new Promise<NodeQuotasResponse>((r) => {
        resolveSlow = r;
      });
    });
    const api = createMockApi({ getNodeQuotas });
    const store = new QuotasStore(api);

    // Seed initial cached snapshot.
    const initial = makeQuotas({ fetchedAt: "2026-12-15T01:00:00Z" });
    store.byNode["node-local"] = initial;

    // Start non-forced refresh, then supersede it with force=true click refresh.
    const pSlow = store.refresh("node-local", false);
    const pForce = store.refresh("node-local", true);
    expect(store.refreshingByNode["node-local"]).toBe(true);
    expect(store.loadingByNode["node-local"]).toBeFalsy();
    // Cached snapshot stays visible while refreshing!
    expect(store.byNode["node-local"]).toEqual(initial);

    // Force resolves first, then older slow resolves later -> older response must not overwrite!
    const fresh = makeQuotas({ fetchedAt: "2026-12-15T05:00:00Z" });
    resolveForce(fresh);
    await pForce;
    expect(store.byNode["node-local"]).toEqual(fresh);
    expect(store.refreshingByNode["node-local"]).toBe(false);

    resolveSlow(makeQuotas({ fetchedAt: "2026-12-15T02:00:00Z" }));
    await pSlow;
    expect(store.byNode["node-local"]).toEqual(fresh);
    store.destroy();
  });

  it("throttles post-turn background refresh for agy/codex and ignores non-quota harnesses", async () => {
    vi.useFakeTimers();
    let nowMs = 100_000;
    const getNodeQuotas = vi.fn(async () => makeQuotas());
    const api = createMockApi({ getNodeQuotas });
    const store = new QuotasStore(api, {
      turnRefreshCooldownMs: 30_000,
      turnRefreshDelayMs: 200,
      now: () => nowMs,
    });
    const onlineNode = makeNode();

    store.notifyTurnSettled("node-local", "pi", onlineNode);
    await vi.advanceTimersByTimeAsync(500);
    expect(getNodeQuotas).not.toHaveBeenCalled();

    store.notifyTurnSettled("node-local", "agy", onlineNode);
    await vi.advanceTimersByTimeAsync(250);
    expect(getNodeQuotas).toHaveBeenCalledTimes(1);
    expect(getNodeQuotas).toHaveBeenLastCalledWith("node-local", false);

    // Second turn within cooldown is throttled.
    nowMs += 10_000;
    store.notifyTurnSettled("node-local", "codex", onlineNode);
    await vi.advanceTimersByTimeAsync(250);
    expect(getNodeQuotas).toHaveBeenCalledTimes(1);

    // After cooldown expires, next turn triggers refresh.
    nowMs += 25_000;
    store.notifyTurnSettled("node-local", "codex", onlineNode);
    await vi.advanceTimersByTimeAsync(250);
    expect(getNodeQuotas).toHaveBeenCalledTimes(2);
    store.destroy();
  });
});
