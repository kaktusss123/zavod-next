import type {
  AttachmentRef,
  Capabilities,
  NodeInfo,
  Schemas,
} from "../gen/client.js";
import { launchProblem } from "./harnessAvailability.js";
import type { ApiErrorCode } from "./api.js";
import type { NodeIntakeRoute } from "./commandIntakeModel.js";
import {
  canCarryOverPermissionMode,
  hasPermissionModeMetadataConflict,
  pickDefaultPermissionMode,
  type PermissionModeKind,
} from "./permissionModes.js";
import { reduceCoveredProjectPaths } from "./projectPaths.js";

export type FirstSendKeyConflict = "opaque" | "confirmed";

export interface TextSelection {
  readonly start: number;
  readonly end: number;
}

export type ConflictReason =
  | "session_busy"
  | "idempotency_key_conflict"
  | "worktree_branch_busy";

export interface FirstSendIssue {
  readonly code: ApiErrorCode | "validation" | "policy";
  readonly message: string;
  readonly conflictReason?: ConflictReason;
}

export type FirstSendFileStatus =
  | "pending"
  | "needs_node_confirmation"
  | "uploading"
  | "accepted"
  | "failed"
  | "uncertain"
  | "integrity_conflict"
  | "removed";

export interface FirstSendFile {
  readonly attachmentId: string;
  readonly file: File | null;
  readonly ref: AttachmentRef | null;
  readonly restoredName?: string | null;
  readonly status: FirstSendFileStatus;
  readonly issue: FirstSendIssue | null;
}

export interface FirstSendDraft {
  readonly text: string;
  readonly selection: TextSelection | null;
  readonly nodeId: string | null;
  readonly projectPaths: readonly string[];
  readonly worktreeBranch: string;
  readonly baseByProject: Readonly<Record<string, string>>;
  readonly harness: string | null;
  readonly modelId: string | null;
  readonly thinkingLevel: string | null;
  readonly serviceTier: string | null;
  readonly permissionMode: string | null;
  readonly permissionModeKind: PermissionModeKind | null;
  // Undefined for a manual choice. Null denotes the node's default.
  readonly inheritedPermissionPreference?: string | null;
  // True once the user picked harness, model, thinking level or service tier;
  // node new-session defaults then no longer replace the launch selection.
  readonly launchChoiceExplicit?: boolean;
  readonly title: string;
  readonly task: Schemas["SessionTask"] | null;
}

export interface FrozenPendingInput {
  readonly commandId: string;
  readonly request: Readonly<Schemas["SubmitInputRequest"]>;
}

export type FirstSendInputState =
  | { readonly kind: "idle" }
  | {
      readonly kind: "uncertain";
      readonly commandId: string;
      readonly pending: FrozenPendingInput | null;
      readonly conflict?: FirstSendKeyConflict;
    }
  | {
      readonly kind: "accepted";
      readonly commandId: string;
      readonly deliveryAttemptId: string | null;
      readonly deliveryState: Exclude<Schemas["DeliveryState"], "delivered"> | null;
      readonly sentText: string | null;
    }
  | { readonly kind: "rejected" };

export interface PersistedFirstSendAttemptLink {
  readonly nodeId: string;
  readonly nodeEpoch: string;
  readonly createCommandId: string;
  readonly sessionId: string | null;
  readonly attachmentIds: readonly string[];
  readonly inputCommandId: string | null;
}

export type FirstSendReconciliationState =
  | "pending"
  | "checking"
  | "ready"
  | "needs_choice";

export interface FirstSendAttempt {
  readonly nodeId: string;
  readonly nodeEpoch?: string | null;
  readonly createCommandId: string;
  readonly createRequest: Readonly<Schemas["CreateSessionRequest"]> | null;
  readonly sessionId: string | null;
  readonly createUncertain: boolean;
  readonly createConflict: FirstSendKeyConflict | null;
  readonly input: FirstSendInputState;
  readonly issue: FirstSendIssue | null;
  readonly restored?: boolean;
  readonly reconciliationState?: FirstSendReconciliationState;
}

export interface FirstSendHandoff {
  readonly text: string;
  readonly attachments: readonly AttachmentRef[];
  readonly harness: string | null;
  readonly projectPaths: readonly string[];
  readonly uploadedCount: number;
}

export type PendingLaunchPhase = "creating" | "dispatching" | "error";

export interface SidebarPendingLaunch {
  readonly key: string;
  readonly createCommandId: string;
  readonly nodeId: string;
  readonly sessionId: string | null;
  readonly title: string;
  readonly harness: string;
  readonly projectCount: number;
  readonly firstProjectName?: string;
  readonly createdAt: string;
  readonly phase: PendingLaunchPhase;
  readonly error: string | null;
  readonly canRetry: boolean;
  readonly source: "primary" | "background";
}

export type FirstSendActionResult =
  | {
      readonly kind: "completed";
      readonly target: { readonly nodeId: string; readonly sessionId: string };
      readonly shouldNavigate: boolean;
      readonly deliveryState: Schemas["DeliveryState"] | null;
    }
  | {
      readonly kind: "background_started";
      readonly createCommandId: string;
    }
  | {
      readonly kind: "accepted_not_delivered";
      readonly target: { readonly nodeId: string; readonly sessionId: string };
      readonly deliveryState: Exclude<Schemas["DeliveryState"], "delivered"> | null;
      readonly deliveryAttemptId: string | null;
    }
  | {
      readonly kind: "needs_action";
      readonly reason: string;
      readonly sessionId: string | null;
    }
  | { readonly kind: "busy" }
  | { readonly kind: "aborted" }
  | { readonly kind: "invalid"; readonly reason: string };

export type FirstSendErrorContext =
  | "create"
  | "upload"
  | "upload_reconcile"
  | "input"
  | "known_projects";

export interface ClassifiedFirstSendError {
  readonly issue: FirstSendIssue;
  readonly isUncertain: boolean;
  readonly isConflict: boolean;
  readonly conflictReason: ConflictReason | null;
  readonly isNotFound: boolean;
  readonly isIntegrityConflict: boolean;
}

export function requiresExplicitRemoval(item: FirstSendFile): boolean {
  return item.status === "integrity_conflict" || item.status === "uncertain";
}

export function hasUnverifiedActiveFiles(
  files: readonly FirstSendFile[],
): boolean {
  return files.some(
    (f) => f.status !== "removed" && (f.status !== "accepted" || f.ref === null),
  );
}

export function createEmptyFirstSendDraft(): FirstSendDraft {
  return {
    text: "",
    selection: null,
    nodeId: null,
    projectPaths: [],
    worktreeBranch: "",
    baseByProject: {},
    harness: null,
    modelId: null,
    thinkingLevel: null,
    serviceTier: null,
    permissionMode: null,
    permissionModeKind: null,
    title: "",
    task: null,
  };
}

export function createPendingFile(
  attachmentId: string,
  file: File,
): FirstSendFile {
  return { attachmentId, file, ref: null, status: "pending", issue: null };
}

const MAX_AUTO_TITLE_CHARS = 120;
const FIRST_SENTENCE_SPLIT_THRESHOLD = 58;

const FILLER_PREFIX_PATTERNS: readonly RegExp[] = [
  /^(?:привет|здравствуй(?:те)?|добрый\s+(?:день|вечер)|доброе\s+утро|хай|йоу|hi|hello|hey)(?:[\s,!.:;—]+|$)/i,
  /^(?:пожалуйста|плиз|please|pls)(?:[\s,!.:;—]+|$)/i,
  /^(?:можешь(?:\s+ли)?(?:\s+ты)?|сможешь(?:\s+ли)?|помоги(?:\s+мне)?|подскажи|давай(?:\s+сделаем)?|нужно(?:\s+чтобы\s+ты)?|надо(?:\s+чтобы\s+ты)?|хочу(?:\s+чтобы\s+ты)?|can\s+you|could\s+you|would\s+you|help\s+me(?:\s+to)?|i\s+need\s+you\s+to|i\s+want\s+you\s+to|let'?s)(?:\s+пожалуйста|\s+please)?(?:[\s,:;—]+|$)/i,
];

const PURE_GREETING_OR_COMMAND_RE =
  /^(?:\/[a-zA-Z0-9._:-]+|\$[a-zA-Z0-9._:-]+|(?:привет|здравствуй(?:те)?|добрый\s+(?:день|вечер)|доброе\s+утро|хай|йоу|hi|hello|hey)[!.,\s]*)$/i;

function isCompactablePathToken(value: string): boolean {
  if (!value || /\s/.test(value) || !value.includes("/")) return false;
  if (value.includes("://")) return false;
  const clean = value.replace(/\/+$/, "");
  if (!clean || clean.endsWith("...") || clean.endsWith("/*")) return false;
  const parts = clean.split("/").filter(Boolean);
  if (parts.length < 2) return false;
  const last = parts[parts.length - 1];
  // Avoid mangling short ratios like `A/B` or `I/O`.
  if (parts.length === 2 && parts[0].length <= 2 && last.length <= 2 && !last.includes(".")) {
    return false;
  }
  return Boolean(last && last !== "." && last !== "..");
}

function compactInlineReference(raw: string): string {
  const trimmed = raw.trim();
  if (!trimmed) return "";
  if (isCompactablePathToken(trimmed)) {
    const clean = trimmed.replace(/\/+$/, "");
    const idx = clean.lastIndexOf("/");
    const base = idx >= 0 ? clean.slice(idx + 1) : clean;
    if (base) return base;
  }
  return trimmed;
}

function compactUrlForTitle(rawUrl: string): string {
  const trailingMatch = /([.,;:!?]+)$/.exec(rawUrl);
  const trailing = trailingMatch ? trailingMatch[1] : "";
  const cleanUrl = trailing ? rawUrl.slice(0, -trailing.length) : rawUrl;

  const prMatch = /\/pull\/(\d+)(?:[/?#]|$)/i.exec(cleanUrl);
  if (prMatch) return `PR #${prMatch[1]}${trailing}`;
  const mrMatch = /\/merge_requests\/(\d+)(?:[/?#]|$)/i.exec(cleanUrl);
  if (mrMatch) return `MR !${mrMatch[1]}${trailing}`;
  const issueMatch = /\/issues\/(\d+)(?:[/?#]|$)/i.exec(cleanUrl);
  if (issueMatch) return `#${issueMatch[1]}${trailing}`;
  try {
    const parsed = new URL(cleanUrl);
    const segs = parsed.pathname.split("/").filter(Boolean);
    if (segs.length >= 2) {
      return `${parsed.host}/${segs[0]}/${segs[1]}${trailing}`;
    }
    return `${parsed.host}${trailing}`;
  } catch {
    return rawUrl;
  }
}

function cleanPromptLineForTitle(rawLine: string): { readonly text: string; readonly startsWithCode: boolean } {
  const strippedLead = rawLine
    .replace(/^\s*(?:#{1,6}\s+|[-*•]\s+(?:\[[ xX]\]\s+)?|\d+[.)]\s+|>\s+)+/, "")
    .trim();
  if (!strippedLead) return { text: "", startsWithCode: false };
  const startsWithCode = strippedLead.startsWith("`");
  let s = strippedLead;

  // Convert markdown links [label](url) -> label.
  s = s.replace(/\[([^\]]+)\]\(([^)]+)\)/g, "$1");
  // Simplify inline code spans `a/b/file.go` -> file.go (preserving URLs and multi-word commands).
  s = s.replace(/`([^`]+)`/g, (_m, code: string) => {
    const trimmedCode = code.trim();
    if (/^https?:\/\//i.test(trimmedCode)) {
      return compactUrlForTitle(trimmedCode);
    }
    return compactInlineReference(trimmedCode);
  });
  // Shorten bare http(s) URLs outside inline code.
  s = s.replace(/https?:\/\/[^\s)>`]+/gi, (m) => compactUrlForTitle(m));
  // Shorten @path/to/file mentions to basename when nested.
  s = s.replace(/(^|\s)@([^\s,;:!?()[\]{}`]+)/g, (_m, lead: string, ref: string) => {
    const compact = compactInlineReference(ref);
    return `${lead}${compact}`;
  });
  // Strip markdown **bold** markers without touching dunder identifiers like __init__.py.
  s = s.replace(/\*\*([^*]+)\*\*/g, "$1");
  s = s.replace(/\s+/g, " ").trim();
  if (!s) return { text: "", startsWithCode: false };

  // Strip leading slash command or $skill invocation ONLY if substantive task text follows.
  let effectiveStartsWithCode = startsWithCode;
  const cmdMatch = /^(?:\/[a-zA-Z0-9._:-]+|\$[a-zA-Z0-9._:-]+)\s+(.+)$/.exec(s);
  if (cmdMatch && cmdMatch[1].trim().length >= 4) {
    s = cmdMatch[1].trim();
    effectiveStartsWithCode = false;
  }

  // Peel conversational greetings / polite preambles when substantive text remains.
  for (let pass = 0; pass < 3; pass += 1) {
    let changed = false;
    for (const pattern of FILLER_PREFIX_PATTERNS) {
      const next = s.replace(pattern, "").trim();
      if (next !== s && next.length >= 8) {
        s = next;
        effectiveStartsWithCode = false;
        changed = true;
        break;
      }
    }
    if (!changed) break;
  }

  return {
    text: s.replace(/^[,:;—–-]+\s*/, "").trim(),
    startsWithCode: effectiveStartsWithCode,
  };
}

function capitalizeInitialTitleWord(text: string): string {
  if (!text) return text;
  const firstToken = text.split(/\s+/, 1)[0] ?? "";
  // Preserve commands, flags, paths, filenames with extensions, and camelCase identifiers.
  if (
    /^[/$@.-]/.test(firstToken) ||
    firstToken.includes("/") ||
    firstToken.includes(".") ||
    /[a-z][A-Z]/.test(firstToken)
  ) {
    return text;
  }
  const firstChar = text[0];
  if (!firstChar) return text;
  const upper = firstChar.toLocaleUpperCase("ru-RU");
  return upper === firstChar ? text : `${upper}${text.slice(1)}`;
}

function stripSingleTrailingPeriod(text: string): string {
  return text.endsWith("...") ? text : text.replace(/\.$/, "");
}

function pickMeaningfulFirstSentence(text: string): string {
  if (Array.from(text).length <= FIRST_SENTENCE_SPLIT_THRESHOLD) {
    return stripSingleTrailingPeriod(text);
  }
  // Split only when a real second sentence follows, and never break an ellipsis (`...`).
  const match = /^(.{14,}?)((?<!\.)\.(?!\.)|[!?])\s+\S/.exec(text);
  if (match && Array.from(match[1]).length + 1 <= MAX_AUTO_TITLE_CHARS) {
    return match[2] === "." ? match[1].trimEnd() : `${match[1].trimEnd()}${match[2]}`;
  }
  return stripSingleTrailingPeriod(text);
}

/**
 * Derives a short, meaningful one-line initial session title from the first user
 * prompt (or first attached filename when the prompt has no text), skipping
 * fenced code blocks, slash-command prefixes, markdown clutter, and filler greetings.
 */
export function deriveInitialSessionTitle(
  text: string,
  attachmentNames: readonly string[] = [],
): string {
  const rawLines = text.split(/\r?\n/);
  let inFence = false;
  let proseCandidate = "";
  let proseStartsWithCode = false;
  let weakFallback = "";
  let codeFallback = "";

  for (const rawLine of rawLines) {
    const trimmed = rawLine.trim();
    if (/^(?:```|~~~)/.test(trimmed)) {
      inFence = !inFence;
      continue;
    }
    if (!trimmed) continue;
    if (inFence) {
      if (!codeFallback) {
        codeFallback = trimmed.replace(/\s+/g, " ");
      }
      continue;
    }
    // Skip raw XML/HTML tag-only wrapper lines.
    if (/^<\/?[a-zA-Z0-9_-]+(?:\s[^>]*)?>$/.test(trimmed)) {
      continue;
    }
    const { text: cleaned, startsWithCode } = cleanPromptLineForTitle(trimmed);
    if (!cleaned) continue;
    if (PURE_GREETING_OR_COMMAND_RE.test(cleaned)) {
      if (!weakFallback) weakFallback = cleaned;
      continue;
    }
    proseCandidate = cleaned;
    proseStartsWithCode = startsWithCode;
    break;
  }

  const attachmentFallback =
    attachmentNames.map((n) => n.trim()).find((n) => n.length > 0) || "";
  const chosen = proseCandidate || weakFallback || codeFallback || attachmentFallback;
  if (!chosen) return "";

  const isProse = Boolean(proseCandidate || weakFallback);
  const sentence = isProse ? pickMeaningfulFirstSentence(chosen) : chosen;
  const formatted =
    isProse && !proseStartsWithCode ? capitalizeInitialTitleWord(sentence) : sentence;

  const chars = Array.from(formatted);
  if (chars.length <= MAX_AUTO_TITLE_CHARS) return formatted;
  const slice = chars.slice(0, MAX_AUTO_TITLE_CHARS - 1).join("");
  const lastSpace = slice.lastIndexOf(" ");
  const cut =
    lastSpace >= Math.floor(MAX_AUTO_TITLE_CHARS * 0.55)
      ? slice.slice(0, lastSpace)
      : slice;
  return `${cut.replace(/[,:;—–-]+$/, "").trimEnd()}…`;
}

export function deduplicatePaths(paths: readonly string[]): string[] {
  const seen = new Set<string>();
  const result: string[] = [];
  for (const raw of paths) {
    if (!raw || seen.has(raw)) continue;
    seen.add(raw);
    result.push(raw);
  }
  return result;
}

export function freezePendingInput(
  commandId: string,
  text: string,
  attachments: readonly AttachmentRef[],
): FrozenPendingInput {
  const frozenAttachments = Object.freeze(
    attachments.map((att) => Object.freeze({ ...att })),
  );
  const request: Schemas["SubmitInputRequest"] = Object.freeze({
    mode: "send",
    text,
    ...(frozenAttachments.length > 0
      ? { attachments: frozenAttachments as AttachmentRef[] }
      : {}),
  });
  return Object.freeze({ commandId, request });
}

export const STANDARD_SERVICE_TIER_ID = "default";

export interface ServiceTierChoice {
  readonly id: string;
  readonly name: string;
  readonly description?: string;
}

export function getAllowedThinkingLevels(
  cap: Capabilities | null | undefined,
  modelOrId: Capabilities["models"][number] | string | null | undefined,
): readonly string[] {
  if (!cap?.supportsThinking || !modelOrId) return [];
  const model =
    typeof modelOrId === "string"
      ? cap.models.find((entry) => entry.id === modelOrId)
      : modelOrId;
  return model?.thinkingLevels ?? [];
}

function resolveModelEntry(
  cap: Capabilities | null | undefined,
  modelOrId: Capabilities["models"][number] | string | null | undefined,
): Capabilities["models"][number] | undefined {
  if (!modelOrId) return undefined;
  return typeof modelOrId === "string"
    ? cap?.models.find((entry) => entry.id === modelOrId)
    : modelOrId;
}

export function getAllowedServiceTierOptions(
  cap: Capabilities | null | undefined,
  modelOrId: Capabilities["models"][number] | string | null | undefined,
): readonly ServiceTierChoice[] {
  const model = resolveModelEntry(cap, modelOrId);
  const raw = model?.serviceTiers ?? [];
  if (raw.length === 0) return [];
  const seen = new Set<string>([STANDARD_SERVICE_TIER_ID]);
  const options: ServiceTierChoice[] = [
    {
      id: STANDARD_SERVICE_TIER_ID,
      name: "Стандарт",
      description: "Обычная скорость",
    },
  ];
  for (const tier of raw) {
    if (!tier.id || seen.has(tier.id)) continue;
    seen.add(tier.id);
    options.push({
      id: tier.id,
      name: tier.name || tier.id,
      ...(tier.description ? { description: tier.description } : {}),
    });
  }
  return options;
}

export function getAllowedServiceTierIds(
  cap: Capabilities | null | undefined,
  modelOrId: Capabilities["models"][number] | string | null | undefined,
): readonly string[] {
  return getAllowedServiceTierOptions(cap, modelOrId).map((tier) => tier.id);
}

export function formatServiceTierLabel(
  tierId: string,
  model?: Capabilities["models"][number] | null,
  cap?: Capabilities | null,
): string {
  if (tierId === STANDARD_SERVICE_TIER_ID) return "Стандарт";
  const fromModel = model?.serviceTiers?.find((t) => t.id === tierId);
  if (fromModel?.name) return fromModel.name;
  if (cap) {
    for (const m of cap.models) {
      const found = m.serviceTiers?.find((t) => t.id === tierId);
      if (found?.name) return found.name;
    }
  }
  return tierId;
}

export function resolveServiceTierForModel(
  cap: Capabilities | null | undefined,
  model: Capabilities["models"][number] | null | undefined,
  currentTier: string | null,
): string | null {
  const allowed = getAllowedServiceTierIds(cap, model);
  if (allowed.length === 0) return null;
  if (currentTier && allowed.includes(currentTier)) return currentTier;
  if (cap?.defaultServiceTier && allowed.includes(cap.defaultServiceTier)) {
    return cap.defaultServiceTier;
  }
  if (model?.defaultServiceTier && allowed.includes(model.defaultServiceTier)) {
    return model.defaultServiceTier;
  }
  return allowed[0] ?? null;
}

export function pickDefaultModel(
  cap: Capabilities,
): Capabilities["models"][number] | null {
  if (cap.defaultModelId) {
    const nativeDefault = cap.models.find(
      (entry) => entry.id === cap.defaultModelId,
    );
    if (nativeDefault) return nativeDefault;
  }
  return cap.models[0] ?? null;
}

export function resolveThinkingLevelForModel(
  cap: Capabilities | null | undefined,
  model: Capabilities["models"][number] | null | undefined,
  currentLevel: string | null,
): string | null {
  const levels = getAllowedThinkingLevels(cap, model);
  if (currentLevel && levels.includes(currentLevel)) return currentLevel;
  if (cap?.defaultThinkingLevel && levels.includes(cap.defaultThinkingLevel)) {
    return cap.defaultThinkingLevel;
  }
  return levels[0] ?? null;
}

function defaultHarness(capabilities: readonly Capabilities[]): Capabilities {
  return capabilities.find((cap) => cap.availability === "ready") ??
    capabilities.find((cap) => !launchProblem(cap)) ?? capabilities[0];
}

export type NewSessionDefaults = Schemas["NewSessionDefaults"];

/** The node's preferred harness when it is advertised and launchable. */
function defaultsHarness(
  capabilities: readonly Capabilities[],
  defaults: NewSessionDefaults | undefined,
): Capabilities | undefined {
  if (!defaults?.harness) return undefined;
  return capabilities.find((cap) => cap.harness === defaults.harness && !launchProblem(cap));
}

/**
 * Model and thinking level for a draft without a valid model choice: the
 * node's new-session defaults apply only to their own harness and only when
 * valid for its advertised models; an explicit draft thinking level wins.
 */
function resolveDraftModel(
  cap: Capabilities,
  draft: Pick<FirstSendDraft, "modelId" | "thinkingLevel">,
  defaults: NewSessionDefaults | undefined,
): { model: Capabilities["models"][number] | null; thinkingLevel: string | null } {
  const chosen = cap.models.find((entry) => entry.id === draft.modelId);
  if (chosen) {
    return { model: chosen, thinkingLevel: resolveThinkingLevelForModel(cap, chosen, draft.thinkingLevel) };
  }
  const applyDefaults = defaults?.harness === cap.harness;
  const model =
    (applyDefaults && defaults?.modelId
      ? cap.models.find((entry) => entry.id === defaults.modelId)
      : undefined) ?? pickDefaultModel(cap);
  const level = draft.thinkingLevel ?? (applyDefaults ? (defaults?.thinkingLevel ?? null) : null);
  return { model, thinkingLevel: resolveThinkingLevelForModel(cap, model, level) };
}

/**
 * Reconciles launch parameters against advertised node capabilities using
 * metadata only (no harness-name branching) and never defaults to elevated or
 * unknown access unless explicitly saved as a per-harness preference.
 */
export function reconcileDraftWithCapabilities(
  draft: FirstSendDraft,
  capabilities: readonly Capabilities[],
  preferredPermissionModes?: Readonly<Record<string, string>>,
  newSessionDefaults?: NewSessionDefaults,
): FirstSendDraft {
  if (capabilities.length === 0) {
    return {
      ...draft,
      harness: null,
      modelId: null,
      thinkingLevel: null,
      serviceTier: null,
      permissionMode: null,
      permissionModeKind: null,
    };
  }
  const cap =
    capabilities.find((entry) => entry.harness === draft.harness) ??
    defaultsHarness(capabilities, newSessionDefaults) ??
    defaultHarness(capabilities);
  const { model, thinkingLevel } = resolveDraftModel(cap, draft, newSessionDefaults);
  const serviceTier = resolveServiceTierForModel(cap, model, draft.serviceTier);
  let permissionMode: string | null;
  let permissionModeKind: PermissionModeKind | null;
  const preference = preferredPermissionModes?.[cap.harness] ?? null;
  // Resolve inherited preferences on the target node. A fallback on an
  // older node is not a manual choice to override a supported preference.
  const carryChoice = (draft.inheritedPermissionPreference === undefined ||
    (draft.inheritedPermissionPreference === null && !preference && !cap.defaultPermissionMode)) &&
    canCarryOverPermissionMode(draft.permissionMode, draft.permissionModeKind, cap);
  if (carryChoice) {
    permissionMode = draft.permissionMode;
    permissionModeKind = draft.permissionModeKind;
  } else {
    const picked = pickDefaultPermissionMode(cap, preferredPermissionModes);
    permissionMode = picked?.mode ?? null;
    permissionModeKind = picked?.kind ?? null;
  }
  return {
    ...draft,
    harness: cap.harness,
    modelId: model?.id ?? null,
    thinkingLevel,
    serviceTier,
    permissionMode,
    permissionModeKind,
    inheritedPermissionPreference: carryChoice ? draft.inheritedPermissionPreference : preference,
  };
}

/**
 * Fill unset parameters and follow changes to an inherited access preference.
 * Capability refreshes alone must never silently replace an existing selection.
 */
export function populateMissingDraftCapabilities(
  draft: FirstSendDraft,
  capabilities: readonly Capabilities[],
  preferredPermissionModes?: Readonly<Record<string, string>>,
  newSessionDefaults?: NewSessionDefaults,
): FirstSendDraft {
  if (capabilities.length === 0) return draft;
  const harness =
    draft.harness ??
    (defaultsHarness(capabilities, newSessionDefaults) ?? defaultHarness(capabilities)).harness;
  const cap = capabilities.find((entry) => entry.harness === harness);
  if (!cap) return draft;

  const fromDefaults =
    draft.modelId === null && cap.models.length > 0
      ? resolveDraftModel(cap, draft, newSessionDefaults)
      : null;
  const modelId = fromDefaults ? (fromDefaults.model?.id ?? null) : draft.modelId;
  const selectedModel =
    modelId !== null ? (cap.models.find((entry) => entry.id === modelId) ?? null) : null;
  const thinkingLevel =
    draft.thinkingLevel === null
      ? (fromDefaults?.thinkingLevel ?? resolveThinkingLevelForModel(cap, selectedModel, null))
      : draft.thinkingLevel;
  const serviceTier =
    draft.serviceTier === null
      ? resolveServiceTierForModel(cap, selectedModel, null)
      : draft.serviceTier;
  const preference = preferredPermissionModes?.[harness] ?? null;
  const followDefault = draft.permissionMode === null ||
    (draft.inheritedPermissionPreference !== undefined && draft.inheritedPermissionPreference !== preference);
  const picked = followDefault ? pickDefaultPermissionMode(cap, preferredPermissionModes) : null;
  const permissionMode = followDefault ? picked?.mode ?? null : draft.permissionMode;
  const permissionModeKind = followDefault ? picked?.kind ?? null : draft.permissionModeKind;
  const inheritedPermissionPreference = followDefault ? preference : draft.inheritedPermissionPreference;

  if (
    harness === draft.harness &&
    modelId === draft.modelId &&
    thinkingLevel === draft.thinkingLevel &&
    serviceTier === draft.serviceTier &&
    permissionMode === draft.permissionMode &&
    permissionModeKind === draft.permissionModeKind &&
    inheritedPermissionPreference === draft.inheritedPermissionPreference
  ) {
    return draft;
  }
  return {
    ...draft,
    harness,
    modelId,
    thinkingLevel,
    serviceTier,
    permissionMode,
    permissionModeKind,
    inheritedPermissionPreference,
  };
}

function findPermissionModeConflict(
  draft: FirstSendDraft,
  cap: Capabilities,
): string | null {
  if (draft.permissionMode === null) return null;
  if (!cap.permissionModes.includes(draft.permissionMode)) {
    return cap.permissionModes.length === 0
      ? `Режим доступа «${draft.permissionMode}» больше не предлагается узлом. Снимите выбор в меню доступа.`
      : `Режим доступа «${draft.permissionMode}» больше недоступен. Выберите доступный вариант в меню доступа.`;
  }
  if (
    hasPermissionModeMetadataConflict(
      draft.permissionMode,
      draft.permissionModeKind,
      cap,
    )
  ) {
    return `Сведения о режиме доступа «${draft.permissionMode}» изменились. Подтвердите выбор в меню доступа.`;
  }
  return null;
}

/**
 * Lists human-readable Russian conflict explanations when previously chosen
 * draft parameters are no longer present in the target node's capabilities.
 */
export function findDraftCapabilityConflicts(
  draft: FirstSendDraft,
  capabilities: readonly Capabilities[],
): string[] {
  const conflicts: string[] = [];
  if (!draft.harness) return conflicts;

  const cap = capabilities.find((entry) => entry.harness === draft.harness);
  if (!cap) {
    conflicts.push(
      capabilities.length === 0
        ? `Среда «${draft.harness}» недоступна: на этой машине нет доступных сред. Дождитесь обновления каталога или выберите другую машину.`
        : `Среда «${draft.harness}» больше недоступна на этой машине. Выберите доступную среду.`,
    );
    return conflicts;
  }

  if (draft.modelId !== null) {
    const model = cap.models.find((entry) => entry.id === draft.modelId);
    if (!model) {
      conflicts.push(
        cap.models.length === 0
          ? `Модель «${draft.modelId}» больше не предлагается узлом. Сбросьте выбор в меню модели.`
          : `Модель «${draft.modelId}» больше недоступна на этой машине. Выберите доступную модель.`,
      );
    } else {
      if (
        draft.thinkingLevel !== null &&
        !getAllowedThinkingLevels(cap, model).includes(draft.thinkingLevel)
      ) {
        conflicts.push(
          `Глубина «${draft.thinkingLevel}» больше не поддерживается моделью «${model.displayName}».`,
        );
      }
      if (
        draft.serviceTier !== null &&
        !getAllowedServiceTierIds(cap, model).includes(draft.serviceTier)
      ) {
        conflicts.push(
          `Скорость «${formatServiceTierLabel(draft.serviceTier, model, cap)}» больше не поддерживается моделью «${model.displayName}».`,
        );
      }
    }
  } else {
    if (draft.thinkingLevel !== null) {
      conflicts.push(
        `Глубина «${draft.thinkingLevel}» недоступна без выбранной модели.`,
      );
    }
    if (draft.serviceTier !== null) {
      conflicts.push(
        `Скорость «${formatServiceTierLabel(draft.serviceTier, null, cap)}» недоступна без выбранной модели.`,
      );
    }
  }

  const permissionConflict = findPermissionModeConflict(draft, cap);
  if (permissionConflict) conflicts.push(permissionConflict);
  return conflicts;
}

/**
 * Validates draft launch parameters against the live target node right before
 * starting a new first-send attempt. Never invents unsupported parameters.
 */
export function validateLaunchDraft(
  draft: FirstSendDraft,
  node: NodeInfo | undefined,
  files: readonly FirstSendFile[],
  syncRepos = false,
  intakeRoute?: NodeIntakeRoute,
):
  | { readonly ok: true; readonly request: Readonly<Schemas["CreateSessionRequest"]> }
  | { readonly ok: false; readonly reason: string } {
  if (!draft.nodeId) return { ok: false, reason: "Выберите машину перед отправкой." };
  if (!node) return { ok: false, reason: "Выбранная машина недоступна." };
  if (node.state !== "online") {
    return { ok: false, reason: "Выбранная машина не в сети. Текст остался в этой вкладке." };
  }
  if (intakeRoute?.kind === "unsupported") {
    return {
      ok: false,
      reason: "Выбранная машина не поддерживает защищённый приём команд — доступен только просмотр.",
    };
  }
  if (!draft.harness) return { ok: false, reason: "Выберите среду запуска перед отправкой." };
  const cap = node.capabilities.find((entry) => entry.harness === draft.harness);
  if (!cap) {
    return { ok: false, reason: "Выбранная среда запуска больше недоступна на этой машине." };
  }

  const problem = launchProblem(cap);
  if (problem) return { ok: false, reason: cap.harness + " — " + problem };

  let selectedModel: Capabilities["models"][number] | null = null;
  if (draft.modelId !== null) {
    selectedModel = cap.models.find((m) => m.id === draft.modelId) ?? null;
    if (!selectedModel) {
      return { ok: false, reason: "Выбранная модель больше недоступна на этой машине." };
    }
  } else if (cap.models.length > 0) {
    return { ok: false, reason: "Выберите модель перед отправкой." };
  }

  if (
    draft.thinkingLevel !== null &&
    !getAllowedThinkingLevels(cap, selectedModel).includes(draft.thinkingLevel)
  ) {
    return { ok: false, reason: "Выбранный уровень рассуждения не поддерживается этой моделью." };
  }
  if (
    draft.serviceTier !== null &&
    !getAllowedServiceTierIds(cap, selectedModel).includes(draft.serviceTier)
  ) {
    return { ok: false, reason: "Выбранный режим скорости не поддерживается этой моделью." };
  }
  const permissionConflict = findPermissionModeConflict(draft, cap);
  if (permissionConflict) return { ok: false, reason: permissionConflict };
  if (draft.permissionMode === null && cap.permissionModes.length > 0) {
    return { ok: false, reason: "Выберите режим доступа перед отправкой." };
  }

  const activeFiles = files.filter((f) => f.status !== "removed");
  if (activeFiles.some((f) => f.status === "needs_node_confirmation")) {
    return {
      ok: false,
      reason: "Подтвердите отправку выбранных файлов для новой машины или выберите их заново.",
    };
  }
  if (!draft.text.trim() && activeFiles.length === 0) {
    return { ok: false, reason: "Введите сообщение или прикрепите файл перед отправкой." };
  }

  const manualTitle = draft.title.trim();
  const trimmedTitle =
    manualTitle ||
    deriveInitialSessionTitle(
      draft.text,
      activeFiles.map((f) => f.ref?.name ?? f.file?.name ?? ""),
    ) ||
    draft.task?.title?.trim() ||
    draft.task?.key?.trim() ||
    "";
  const projectPaths = reduceCoveredProjectPaths(draft.projectPaths).effective;
  const trimmedWorktreeBranch =
    projectPaths.length > 0 ? draft.worktreeBranch.trim() : "";
  const bases = Object.entries(draft.baseByProject).filter(
    ([path, ref]) => projectPaths.includes(path) &&
      (trimmedWorktreeBranch ? ref !== "skip" : syncRepos && ref === "skip"),
  );
  const req: Schemas["CreateSessionRequest"] = {
    harness: cap.harness,
    ...(trimmedTitle ? { title: trimmedTitle } : {}),
    ...(manualTitle ? { titleManual: true } : {}),
    ...(selectedModel ? { modelId: selectedModel.id } : {}),
    ...(draft.thinkingLevel ? { thinkingLevel: draft.thinkingLevel } : {}),
    ...(draft.serviceTier ? { serviceTier: draft.serviceTier } : {}),
    ...(draft.permissionMode ? { permissionMode: draft.permissionMode } : {}),
    ...(projectPaths.length > 0
      ? { projectPaths: Object.freeze(projectPaths) as string[] }
      : {}),
    ...(trimmedWorktreeBranch ? { worktreeBranch: trimmedWorktreeBranch } : {}),
    ...(syncRepos && projectPaths.length ? { syncRepos: true } : {}),
    ...(bases.length ? { baseByProject: Object.freeze(Object.fromEntries(bases)) } : {}),
    ...(draft.task ? { task: Object.freeze({ ...draft.task }) } : {}),
  };
  return { ok: true, request: Object.freeze(req) };
}
