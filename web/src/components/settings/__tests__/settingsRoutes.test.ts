import { describe, expect, it } from "vitest";
import type { NodeInfo } from "../../../gen/client.js";
import {
  expandSettingsSearchMatches,
  findSettingsMatches,
} from "../../../lib/settingsCatalog.js";
import {
  countElevatedHarnesses,
  findDuplicateNodeIdentities,
  getDenyOnlyModeInfo,
  resolveSettingsEntry,
  switchScopeNode,
  switchSettingsPage,
} from "../routes.js";

function makeNode(overrides: Partial<NodeInfo> = {}): NodeInfo {
  return {
    nodeId: "node-local",
    name: "sc-mac",
    role: "local",
    state: "online",
    platform: "darwin/arm64",
    capabilities: [
      {
        harness: "codex",
        availability: "ready",
        models: [],
        supportsThinking: true,
        supportsSteer: true,
        supportsNativeResume: true,
        supportsSubagents: true,
        dialogAnswerMode: "protocol_acked",
        permissionModes: ["workspace-write", "danger-full-access"],
        permissionModeKinds: {
          "workspace-write": "workspace_on_request",
          "danger-full-access": "unrestricted",
        },
        defaultPermissionMode: "workspace-write",
      },
      {
        harness: "agy",
        availability: "ready",
        models: [],
        supportsThinking: true,
        supportsSteer: true,
        supportsNativeResume: true,
        supportsSubagents: true,
        dialogAnswerMode: "written_to_stdin",
        permissionModes: ["default", "zavod-auto-approve"],
        permissionModeKinds: {
          default: "manual",
          "zavod-auto-approve": "zavod_auto_approve",
        },
        defaultPermissionMode: "default",
      },
      {
        harness: "pi",
        availability: "ready",
        models: [],
        supportsThinking: true,
        supportsSteer: true,
        supportsNativeResume: true,
        supportsSubagents: true,
        dialogAnswerMode: "protocol_acked",
        permissionModes: [],
      },
    ],
    ...overrides,
  };
}

describe("settings routes & search catalog", () => {
  const mac = makeNode({ nodeId: "mac", name: "sc-mac", role: "local", icon: "apple", color: "" });
  const dev = makeNode({
    nodeId: "agent-dev",
    name: "agent-dev",
    role: "node",
    platform: "linux/amd64",
    icon: "server",
    color: "blue",
  });

  it("defaults to Агенты on active session node, falling back to local node", () => {
    const onActive = resolveSettingsEntry({
      nodes: [mac, dev],
      activeNodeId: "agent-dev",
      localNodeId: "mac",
    });
    expect(onActive).toEqual({
      kind: "route",
      route: { page: "agents", nodeId: "agent-dev" },
      scopeNodeId: "agent-dev",
      highlightField: null,
    });

    const fallbackLocal = resolveSettingsEntry({
      nodes: [dev, mac],
      activeNodeId: null,
      localNodeId: "mac",
    });
    expect(fallbackLocal).toEqual({
      kind: "route",
      route: { page: "agents", nodeId: "mac" },
      scopeNodeId: "mac",
      highlightField: null,
    });
  });

  it("resolves all legacy and new deep links cleanly", () => {
    expect(
      resolveSettingsEntry({
        sectionId: "session",
        nodes: [mac, dev],
        activeNodeId: "agent-dev",
        localNodeId: "mac",
      }),
    ).toEqual({
      kind: "route",
      route: { page: "agents", nodeId: "agent-dev" },
      scopeNodeId: "agent-dev",
      highlightField: null,
    });

    expect(
      resolveSettingsEntry({
        sectionId: "nodes",
        fieldId: "nodes.atlassian",
        jiraLoginNodeId: "agent-dev",
        nodes: [mac, dev],
        activeNodeId: "mac",
        localNodeId: "mac",
      }),
    ).toEqual({
      kind: "route",
      route: { page: "integrations", nodeId: "agent-dev" },
      scopeNodeId: "agent-dev",
      highlightField: "nodes.atlassian",
    });

    expect(
      resolveSettingsEntry({
        sectionId: "nodes",
        fieldId: "nodes.forgeIntegrations",
        nodes: [mac, dev],
        activeNodeId: "agent-dev",
        localNodeId: "mac",
      }),
    ).toEqual({
      kind: "route",
      route: { page: "integrations", nodeId: "agent-dev" },
      scopeNodeId: "agent-dev",
      highlightField: "nodes.forgeIntegrations",
    });

    expect(
      resolveSettingsEntry({
        sectionId: "nodes",
        fieldId: "node:agent-dev",
        nodes: [mac, dev],
        activeNodeId: "mac",
        localNodeId: "mac",
      }),
    ).toEqual({
      kind: "route",
      route: { page: "nodes", detailNodeId: "agent-dev" },
      scopeNodeId: "agent-dev",
      highlightField: null,
    });

    expect(
      resolveSettingsEntry({
        sectionId: "updates",
        nodes: [mac, dev],
        hasOpenUpdatesHandler: true,
      }),
    ).toEqual({ kind: "open_updates" });

    expect(
      resolveSettingsEntry({
        sectionId: "peers",
        nodes: [mac, dev],
        localNodeId: "mac",
      }),
    ).toEqual({
      kind: "route",
      route: { page: "nodes", detailNodeId: null },
      scopeNodeId: "mac",
      highlightField: null,
    });

    expect(
      resolveSettingsEntry({
        sectionId: "nodes",
        fieldId: "nodes.devices",
        nodes: [mac, dev],
        activeNodeId: "agent-dev",
        localNodeId: "mac",
      }),
    ).toEqual({
      kind: "route",
      route: { page: "devices", nodeId: "agent-dev" },
      scopeNodeId: "agent-dev",
      highlightField: "nodes.devices",
    });
  });

  it("opens single-node detail directly without list view and preserves scope across pages", () => {
    const singleNodes = resolveSettingsEntry({
      sectionId: "nodes",
      nodes: [mac],
      localNodeId: "mac",
    });
    expect(singleNodes).toEqual({
      kind: "route",
      route: { page: "nodes", detailNodeId: "mac" },
      scopeNodeId: "mac",
      highlightField: null,
    });

    const multiNodes = resolveSettingsEntry({
      sectionId: "nodes",
      nodes: [mac, dev],
      localNodeId: "mac",
    });
    expect(multiNodes).toEqual({
      kind: "route",
      route: { page: "nodes", detailNodeId: null },
      scopeNodeId: "mac",
      highlightField: null,
    });

    const switched = switchScopeNode({ page: "agents", nodeId: "mac" }, "agent-dev");
    expect(switched).toEqual({ page: "agents", nodeId: "agent-dev" });
    expect(switchSettingsPage("integrations", "agent-dev", [mac, dev])).toEqual({
      page: "integrations",
      nodeId: "agent-dev",
    });
    expect(switchSettingsPage("devices", "agent-dev", [mac, dev])).toEqual({
      page: "devices",
      nodeId: "agent-dev",
    });
    expect(switchSettingsPage("nodes", "agent-dev", [mac])).toEqual({
      page: "nodes",
      detailNodeId: "mac",
    });
  });

  it("detects deny-only permission modes, elevated harness count, and duplicate node identities", () => {
    const kinds = mac.capabilities[0]!.permissionModeKinds;
    expect(getDenyOnlyModeInfo("danger-full-access", kinds)).toEqual({
      denyOnly: true,
      kind: "unrestricted",
      note: "Режим без подтверждений: используются только запреты.",
    });
    expect(
      getDenyOnlyModeInfo("zavod-auto-approve", mac.capabilities[1]!.permissionModeKinds),
    ).toEqual({
      denyOnly: true,
      kind: "zavod_auto_approve",
      note: "Завод сам разрешает всё, что агент спрашивает: используются только запреты.",
    });
    expect(getDenyOnlyModeInfo("workspace-write", kinds).denyOnly).toBe(false);

    expect(
      countElevatedHarnesses(
        [mac, dev],
        "mac",
        { codex: "danger-full-access", agy: "default" },
        {
          "agent-dev": {
            state: {
              version: 1,
              updatedAt: "2026-01-01T00:00:00Z",
              settings: { harnessDefaultModes: { agy: "zavod-auto-approve" } },
            },
            loading: false,
            error: null,
          },
        },
      ),
    ).toBe(2);

    const devClone = makeNode({
      nodeId: "dev-2",
      name: "dev-2",
      role: "node",
      platform: "linux/amd64",
      icon: "server",
      color: "blue",
    });
    expect(
      findDuplicateNodeIdentities("agent-dev", "server", "blue", [mac, dev, devClone], "mac").map(
        (n) => n.nodeId,
      ),
    ).toEqual(["dev-2"]);
    expect(
      findDuplicateNodeIdentities("agent-dev", "server", "green", [mac, dev, devClone], "mac"),
    ).toEqual([]);
  });

  it("expands node-scoped search hits per node when >1 node and keeps interface hits unexpanded", () => {
    expect(findSettingsMatches("ход завершён").some((f) => f.id === "notificationEvents")).toBe(
      true,
    );
    expect(
      findSettingsMatches("модель по умолчанию").some((f) => f.id === "nodes.newSessionDefaults"),
    ).toBe(true);
    expect(
      findSettingsMatches("модель для триггеров").some((f) => f.id === "nodes.triggerModel"),
    ).toBe(true);

    const multiProxy = expandSettingsSearchMatches("прокси", [mac, dev], (n) => n.name);
    expect(
      multiProxy.filter((h) => h.field.id === "nodes.harnessLaunch").map((h) => ({
        nodeId: h.nodeId,
        label: h.displayLabel,
      })),
    ).toEqual([
      { nodeId: "mac", label: "Запуск сред и прокси · sc-mac" },
      { nodeId: "agent-dev", label: "Запуск сред и прокси · agent-dev" },
    ]);

    const nodeFiltered = expandSettingsSearchMatches("jira agent-dev", [mac, dev], (n) => n.name);
    expect(nodeFiltered.map((h) => `${h.field.id}@${h.nodeId}`)).toEqual([
      "nodes.atlassian@agent-dev",
    ]);

    const interfaceHits = expandSettingsSearchMatches("шрифт", [mac, dev], (n) => n.name);
    expect(interfaceHits.every((h) => h.nodeId === null)).toBe(true);

    const singleHits = expandSettingsSearchMatches("прокси", [mac], (n) => n.name);
    expect(singleHits.every((h) => h.nodeId === null)).toBe(true);
  });

  it("routes workspace, notifications, legacy notification fields, and new runtime/MCP/project catalog fields", () => {
    expect(
      resolveSettingsEntry({
        sectionId: "delivery",
        fieldId: "notificationsEnabled",
        nodes: [mac, dev],
        activeNodeId: "mac",
        localNodeId: "mac",
      }),
    ).toEqual({
      kind: "route",
      route: { page: "notifications" },
      scopeNodeId: "mac",
      highlightField: "notificationsEnabled",
    });

    expect(
      resolveSettingsEntry({
        sectionId: "workspace",
        nodes: [mac, dev],
        activeNodeId: "agent-dev",
        localNodeId: "mac",
      }),
    ).toEqual({
      kind: "route",
      route: { page: "workspace", nodeId: "agent-dev" },
      scopeNodeId: "agent-dev",
      highlightField: null,
    });

    expect(
      resolveSettingsEntry({
        fieldId: "nodes.projectRoots",
        nodes: [mac, dev],
        activeNodeId: "agent-dev",
        localNodeId: "mac",
      }),
    ).toEqual({
      kind: "route",
      route: { page: "workspace", nodeId: "agent-dev" },
      scopeNodeId: "agent-dev",
      highlightField: "nodes.projectRoots",
    });

    expect(
      resolveSettingsEntry({
        fieldId: "nodes.runtime",
        nodes: [mac, dev],
        activeNodeId: "agent-dev",
        localNodeId: "mac",
      }),
    ).toEqual({
      kind: "route",
      route: { page: "nodes", detailNodeId: "agent-dev" },
      scopeNodeId: "agent-dev",
      highlightField: "nodes.runtime",
    });

    expect(findSettingsMatches("snooze").some((f) => f.id === "snoozeMorningHour")).toBe(true);
    expect(findSettingsMatches("zavod mcp").some((f) => f.id === "nodes.mcp")).toBe(true);
    expect(findSettingsMatches("worktree").some((f) => f.id === "nodes.gitDefaults")).toBe(true);
    expect(findSettingsMatches("sqlite").some((f) => f.id === "nodes.runtime")).toBe(true);
    expect(findSettingsMatches("codex app-server").some((f) => f.id === "nodes.shareCodexAppServer")).toBe(true);
    expect(switchScopeNode({ page: "workspace", nodeId: "mac" }, "agent-dev")).toEqual({
      page: "workspace",
      nodeId: "agent-dev",
    });
    expect(switchSettingsPage("notifications", "mac", [mac, dev])).toEqual({
      page: "notifications",
    });
  });
});
