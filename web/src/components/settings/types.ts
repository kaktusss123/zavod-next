import type { NodeInfo, Schemas, Session } from "../../gen/client.js";
import type { AgySharedApi, AtlassianApi, ZavodApi } from "../../lib/api.js";
import { isLocalNode } from "../../lib/nodeIcons.js";
import type { SettingsPageId, SettingsSectionId } from "../../lib/settingsCatalog.js";
import type {
  LocalFieldChange,
  PreferencesStore,
  ResettableSettingsSectionId,
  SectionResetBatch,
  SinglePreferenceUndoSpec,
} from "../../stores/preferences.svelte.js";
import type { UpdatesStore } from "../../stores/updates.svelte.js";

export type { SettingsPageId };

export type SettingsRoute =
  | { readonly page: "agents"; readonly nodeId: string | null }
  | { readonly page: "workspace"; readonly nodeId: string | null }
  | { readonly page: "integrations"; readonly nodeId: string | null }
  | { readonly page: "nodes"; readonly detailNodeId: string | null }
  | { readonly page: "devices"; readonly nodeId: string | null }
  | { readonly page: "display" }
  | { readonly page: "delivery" }
  | { readonly page: "notifications" };

export type ResolvedSettingsTarget =
  | {
      readonly kind: "route";
      readonly route: SettingsRoute;
      readonly scopeNodeId: string | null;
      readonly highlightField: string | null;
    }
  | {
      readonly kind: "open_updates";
    };

export type UndoToastState =
  | {
      readonly kind: "section_reset";
      readonly title: string;
      readonly detail: string;
      readonly batch: SectionResetBatch;
    }
  | {
      readonly kind: "single_change";
      readonly title: string;
      readonly detail: string;
      readonly spec: SinglePreferenceUndoSpec;
    }
  | {
      readonly kind: "harness_launch_save";
      readonly title: string;
      readonly detail: string;
      readonly nodeId: string;
      readonly harness: string;
      readonly previousHarnesses: Record<string, Schemas["HarnessLaunchSpec"]>;
    }
  | {
      readonly kind: "reverted";
      readonly title: string;
      readonly detail: string;
    };

export interface PendingResetPreview {
  readonly sectionId: ResettableSettingsSectionId;
  readonly target: "delivery" | "notifications" | "reading" | "feed" | "sidebar" | "session";
  readonly title: string;
  readonly changes: readonly LocalFieldChange[];
}

export interface NodeRemoteSettingsCacheEntry {
  readonly state: Schemas["NodeSettingsResponse"] | null;
  readonly loading: boolean;
  readonly error: string | null;
}

export interface ExternalLaunchSync {
  readonly nodeId: string;
  readonly seq: number;
  readonly response: Schemas["NodeHarnessLaunchConfigResponse"];
}

export interface SettingsModalProps {
  open?: boolean;
  api?: ZavodApi;
  preferences: PreferencesStore;
  isPhone?: boolean;
  initialSectionId?: SettingsSectionId | null;
  initialFieldId?: string | null;
  jiraLoginNodeId?: string | null;
  session?: Session | null;
  agySharedApi?: AgySharedApi;
  onRestartAgy?: (nodeId: string, sessionId: string) => void | Promise<void>;
  activeNode?: NodeInfo;
  localNodeId?: string | null;
  nodes?: readonly NodeInfo[];
  canReturnToSearch?: boolean;
  onReturnToSearch?: () => void;
  onOpenUpdates?: () => void;
  updates?: UpdatesStore;
  onRefreshNodes?: (options?: { readonly refresh?: boolean }) => Promise<void> | void;
  onLoadHarnessLaunchConfig?: (
    nodeId: string,
  ) => Promise<Schemas["NodeHarnessLaunchConfigResponse"]>;
  onSaveHarnessLaunchConfig?: (
    nodeId: string,
    body: Schemas["UpdateHarnessLaunchConfigRequest"],
  ) => Promise<Schemas["NodeHarnessLaunchConfigResponse"]>;
  atlassian?: AtlassianApi;
  onAtlassianChanged?: (
    nodeId: string,
    product: Schemas["AtlassianProduct"],
    connected: boolean,
  ) => void;
  onLoadForgeStatus?: (
    nodeId: string,
    force?: boolean,
  ) => Promise<Schemas["NodeForgeStatusResponse"]>;
  onSaveForgeConfig?: (
    nodeId: string,
    body: Schemas["UpdateForgeConfigRequest"],
  ) => Promise<Schemas["NodeForgeStatusResponse"]>;
  onLoginForgeHost?: (
    nodeId: string,
    body: Schemas["ForgeAuthLoginRequest"],
  ) => Promise<Schemas["NodeForgeStatusResponse"]>;
  onLogoutForgeHost?: (
    nodeId: string,
    body: Schemas["ForgeAuthLogoutRequest"],
  ) => Promise<Schemas["NodeForgeStatusResponse"]>;
  onLoadNodeSettings?: (nodeId: string) => Promise<Schemas["NodeSettingsResponse"]>;
  onSaveNodeSettings?: (
    nodeId: string,
    body: Schemas["UpdateNodeSettingsRequest"],
  ) => Promise<Schemas["NodeSettingsResponse"]>;
  onClose: () => void;
  onAfterClose?: () => void;
}

export function nodeIsLocal(
  node: Pick<NodeInfo, "nodeId" | "role"> | null | undefined,
  localNodeId: string | null | undefined,
): boolean {
  return isLocalNode(node, localNodeId);
}
