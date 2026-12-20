import { getContext, setContext } from "svelte";
import type { ToolCallDetails } from "../gen/client.js";

export interface ToolDetailsRequest {
  readonly streamId: string;
  readonly turnId: string;
  readonly toolCallId: string;
}

export interface ToolDetailsLoader {
  getVersion?(): number;
  getCached(req: ToolDetailsRequest): ToolCallDetails | undefined;
  load(req: ToolDetailsRequest): Promise<ToolCallDetails | null>;
}

const TOOL_DETAILS_LOADER_KEY = Symbol("zavod.toolDetailsLoader");

export function setToolDetailsLoader(loader: ToolDetailsLoader): void {
  setContext(TOOL_DETAILS_LOADER_KEY, loader);
}

export function getToolDetailsLoader(): ToolDetailsLoader | undefined {
  return getContext<ToolDetailsLoader | undefined>(TOOL_DETAILS_LOADER_KEY);
}
