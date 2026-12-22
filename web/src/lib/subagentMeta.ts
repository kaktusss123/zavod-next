import type { Capabilities, NodeInfo, Stream } from "../gen/client.js";
import { formatShortStreamId } from "./childVerdict.js";
import { formatTransitionModel } from "./executionSettings.js";

export interface SubagentMetaView {
  readonly isExternal: boolean;
  readonly harness: string;
  readonly modelLabel: string | null;
  readonly thinkingLevel: string | null;
  readonly remoteNodeLabel: string | null;
  readonly shortId: string;
}

export interface ResolveSubagentMetaOptions {
  readonly activeNodeId?: string | null;
  readonly capabilities?: readonly Capabilities[];
  readonly getNode?: (nodeId: string) => NodeInfo | undefined;
  readonly getNodeDisplayName?: (node: NodeInfo) => string;
}

export function resolveSubagentMeta(
  stream: Stream,
  options?: ResolveSubagentMetaOptions,
): SubagentMetaView {
  const isExternal = Boolean(stream.targetSessionId);
  const targetNodeId = stream.targetNodeId?.trim() || "";
  const activeNodeId = options?.activeNodeId?.trim() || "";
  const targetNode =
    targetNodeId && options?.getNode ? options.getNode(targetNodeId) : undefined;
  const caps = targetNode?.capabilities ?? options?.capabilities;

  const rawModelId = stream.modelId?.trim();
  const modelLabel = rawModelId
    ? formatTransitionModel(
        { harness: stream.harness, modelId: rawModelId },
        caps,
      )
    : null;

  const thinkingLevel = stream.thinkingLevel?.trim() || null;

  let remoteNodeLabel: string | null = null;
  if (isExternal && targetNodeId && activeNodeId && targetNodeId !== activeNodeId) {
    if (targetNode) {
      remoteNodeLabel =
        (options?.getNodeDisplayName
          ? options.getNodeDisplayName(targetNode).trim()
          : "") ||
        targetNode.displayName?.trim() ||
        targetNode.name?.trim() ||
        targetNodeId;
    } else {
      remoteNodeLabel = targetNodeId;
    }
  }

  return {
    isExternal,
    harness: stream.harness,
    modelLabel,
    thinkingLevel,
    remoteNodeLabel,
    shortId: formatShortStreamId(stream.id),
  };
}
