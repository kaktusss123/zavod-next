import type { NodeInfo, Schemas } from "../../gen/client.js";
import type {
  LocalFieldChange,
  ResettableSettingsSectionId,
  SectionResetBatch,
  SinglePreferenceUndoSpec,
} from "../../stores/preferences.svelte.js";

export type NodeSubScreen = "access" | "integrations" | "launch" | "devices";

export type SettingsRoute =
  | { readonly kind: "delivery" }
  | { readonly kind: "display" }
  | { readonly kind: "node"; readonly nodeId: string; readonly sub: NodeSubScreen }
  | { readonly kind: "updates" }
  | { readonly kind: "peers" };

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
  readonly target: "delivery" | "reading" | "feed" | "session";
  readonly title: string;
  readonly changes: readonly LocalFieldChange[];
}

export interface NodeRemoteSettingsCacheEntry {
  readonly state: Schemas["NodeSettingsResponse"] | null;
  readonly loading: boolean;
  readonly error: string | null;
}

export function nodeIsLocal(
  node: Pick<NodeInfo, "nodeId" | "role"> | null | undefined,
  localNodeId: string | null | undefined,
): boolean {
  if (!node) return false;
  return node.role === "local" || (Boolean(localNodeId) && node.nodeId === localNodeId);
}
