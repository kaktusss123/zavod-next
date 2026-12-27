import type { Dialog } from "../gen/client.js";
import { isAddressedQuestionDialog } from "./dialogAnswers.js";
import {
  buildPermissionsAnswer,
  classifyDialog,
  extractPermissionsRequest,
  getOwnRecordValue,
} from "./dialogs.js";
import { isMCPElicitation } from "./mcp-elicitation.js";
import {
  extractRawActionTitle,
  projectActionDetails,
} from "./permissionActionDetails.js";
import {
  canonicalJson,
  computeDialogProposalFingerprint,
  extractDeniedRejection,
  extractPayloadUnavailableOptions,
  hasPermissionSchemaExtension,
  isLegacyAcpConfirm,
  isPermissionSecretBlocked,
  isUnverifiedPersistentNativeOption,
  nonEmptyString,
  parsePermissionSchema,
  permissionJsonProjection,
  reconcileActionContext,
  reconcileVerifiedDecisions,
  schemaAllowsEditableDeniedRejection,
  UNAVAILABLE_RULE_REASON,
  type PermissionMetadata,
  type PermissionOperationKind,
  type PermissionOptionKind,
  type PermissionOptionMetadata,
  type PermissionSchema,
  type UnavailablePermissionOption,
} from "./permissionProtocol.js";
import { isRecord } from "./record.js";

export {
  canonicalJson,
  computeDialogProposalFingerprint,
  isPermissionSecretBlocked,
  parsePermissionSchema,
  type PermissionOptionMetadata,
  type UnavailablePermissionOption,
};

type StructuredPermissionKind =
  | "permissions_turn"
  | "permissions_session"
  | "permissions_deny";

export type PermissionActionKind = PermissionOptionKind | StructuredPermissionKind;

export type PermissionDialogMode =
  | "verified_confirm"
  | "legacy_confirm"
  | "structured_permissions"
  | "raw_fallback"
  | "blocked";

export interface PermissionOptionDisclosure {
  readonly duration: string;
  readonly scope: string;
  readonly matchCondition: string;
  readonly unknownParts: string | null;
}

export interface PermissionActionOption {
  readonly key: string;
  readonly kind: PermissionActionKind;
  readonly verified: boolean;
  readonly requiresConfirmation: boolean;
  readonly editableRejection?: boolean;
  readonly label: string;
  readonly tone: "primary" | "secondary" | "danger" | "ghost";
  readonly answer: Readonly<Record<string, unknown>>;
  readonly exactAnswerJson?: string;
  readonly meta?: PermissionOptionMetadata;
  readonly disclosure: PermissionOptionDisclosure;
}

export interface PermissionDialogSpec {
  readonly mode: PermissionDialogMode;
  readonly secretBlocked: boolean;
  readonly canUseRawJson: boolean;
  readonly fingerprint: string | null;
  readonly title: string;
  readonly description: string | null;
  readonly actionKind: PermissionOperationKind | null;
  readonly target: string | null;
  readonly command: string | null;
  readonly cwd: string | null;
  readonly actionDetails: Readonly<Record<string, unknown>> | null;
  readonly mcpArguments: Readonly<Record<string, unknown>> | null;
  readonly workflowScript: string | null;
  readonly workflowArgs: Readonly<Record<string, unknown>> | null;
  readonly permissionsPayload: Record<string, unknown> | null;
  readonly permissionMeta: PermissionMetadata | null;
  readonly options: readonly PermissionActionOption[];
  readonly unavailableOptions: readonly UnavailablePermissionOption[];
  readonly emptyDecisionList: boolean;
  readonly hasDiscrepancy: boolean;
  readonly discrepancyNote: string | null;
  readonly actionNote: string | null;
}

interface OptionCopy {
  readonly label: string;
  readonly tone: PermissionActionOption["tone"];
  readonly requiresConfirmation: boolean;
  readonly disclosure: PermissionOptionDisclosure;
}

function optionCopy(
  label: string,
  tone: PermissionActionOption["tone"],
  requiresConfirmation: boolean,
  duration: string,
  scope: string,
  matchCondition: string,
  unknownParts: string | null = null,
): OptionCopy {
  return {
    label,
    tone,
    requiresConfirmation,
    disclosure: { duration, scope, matchCondition, unknownParts },
  };
}

const PROVEN_OPTION_COPY: Readonly<Record<PermissionOptionKind, OptionCopy>> = {
  allow_once: optionCopy(
    "Разрешить",
    "primary",
    false,
    "Только это действие",
    "Текущий запрос",
    "Точное действие из этого запроса",
  ),
  deny_once: optionCopy(
    "Отклонить",
    "secondary",
    false,
    "Только это действие",
    "Текущий запрос",
    "Отказ в выполнении этого запроса",
  ),
  allow_always: optionCopy(
    "Всегда разрешать",
    "secondary",
    false,
    "Постоянное правило среды",
    "Сохраняемое разрешение среды",
    "Повторные схожие запросы по правилам среды",
  ),
  deny_always: optionCopy(
    "Всегда отклонять",
    "secondary",
    false,
    "Постоянное правило среды",
    "Сохраняемый отказ среды",
    "Повторные схожие запросы отклоняются по правилам среды",
  ),
  cancel: optionCopy(
    "Отменить запрос",
    "ghost",
    false,
    "Текущий запрос",
    "Отмена запроса у исполнителя",
    "Завершение ожидания этого запроса",
  ),
  allow_session: optionCopy(
    "Разрешить на сессию",
    "secondary",
    true,
    "До конца текущей сессии",
    "Текущая сессия",
    "Повторные схожие запросы этой сессии по правилам среды",
    "Точные границы совпадения внутри сессии определяются средой",
  ),
  allow_rule: optionCopy(
    "Разрешить по правилу",
    "secondary",
    true,
    "Может сохраниться между сессиями и каталогами",
    "Сохраняемое правило политики среды",
    "Условие совпадения задаётся объектом решения ниже",
    "Точный срок хранения и список каталогов, если среда не указала их отдельно",
  ),
  unknown: optionCopy(
    "Неизвестный вариант",
    "secondary",
    true,
    "Неизвестно",
    "Неизвестно",
    "Точный смысл варианта не доказан схемой",
    "Срок действия, область и побочные эффекты не определены",
  ),
};

const STRUCTURED_OPTIONS = [
  {
    key: "perm-turn",
    kind: "permissions_turn" as const,
    action: "allow_turn" as const,
    copy: optionCopy(
      "Разрешить на ход",
      "secondary",
      true,
      "Текущий ход",
      "Запрошенные права из объекта ниже",
      "Передаётся полный объект permissions со scope turn",
      "Точное применение зависит от песочницы исполнителя",
    ),
  },
  {
    key: "perm-session",
    kind: "permissions_session" as const,
    action: "allow_session" as const,
    copy: optionCopy(
      "Разрешить на сессию",
      "secondary",
      true,
      "До конца текущей сессии",
      "Запрошенные права на всю сессию",
      "Передаётся полный объект permissions со scope session",
      "Точное применение зависит от песочницы исполнителя",
    ),
  },
  {
    key: "perm-deny",
    kind: "permissions_deny" as const,
    action: "deny" as const,
    copy: optionCopy(
      "Отклонить",
      "secondary",
      true,
      "Текущий запрос",
      "Пустой набор прав",
      "Передаётся пустой объект permissions",
    ),
  },
] as const;

const LEGACY_DISCLOSURE: PermissionOptionDisclosure = {
  duration: "Неизвестно",
  scope: "Неизвестно",
  matchCondition:
    "Узел не передал проверенную схему разрешения, проверьте исходное значение перед отправкой",
  unknownParts: "Нельзя считать разовым без проверки исходного значения",
};

export function isPermissionDialog(dialog: Dialog): boolean {
  return !isAddressedQuestionDialog(dialog) && !isMCPElicitation(dialog);
}

/**
 * Formats raw ACP option metadata (`name`, `optionId`, `nativeKind`) so users
 * can distinguish every actual option before choosing. Returns null when no
 * metadata is present (keeping the simple path clean).
 */
export function formatOptionMeta(
  meta?: Pick<PermissionOptionMetadata, "name" | "optionId" | "nativeKind">,
): string | null {
  if (!meta) return null;
  const parts = [
    meta.name ? meta.name : null,
    meta.optionId ? `id: ${meta.optionId}` : null,
    meta.nativeKind ? meta.nativeKind : null,
  ].filter(Boolean);
  return parts.length > 0 ? parts.join(" · ") : null;
}

function compactTextSnippet(text: string): string {
  return text.length > 64 ? `${text.slice(0, 61)}…` : text;
}

function compactValueSnippet(value: unknown): string {
  if (typeof value === "string") return value;
  const serialized = canonicalJson(value);
  if (!serialized) return "объект";
  return compactTextSnippet(serialized);
}

function makeVerifiedOption(
  decision: unknown,
  meta: PermissionOptionMetadata,
  index: number,
  forceConfirmAllow: boolean,
  exactDecisionJson?: string,
): PermissionActionOption {
  const copy = PROVEN_OPTION_COPY[meta.kind];
  const name = meta.name?.trim();
  const label =
    exactDecisionJson !== undefined
      ? `${name || copy.label} · ${exactDecisionJson}`
      : meta.kind === "allow_rule"
        ? name || copy.label
        : meta.kind === "unknown"
          ? name || `Вариант ${compactValueSnippet(decision)}`
          : copy.label;
  const exactAnswerJson =
    exactDecisionJson !== undefined ? `{"decision":${exactDecisionJson}}` : undefined;
  const disclosure =
    meta.kind === "allow_rule" && meta.prefix && meta.prefix.length > 0
      ? {
          ...copy.disclosure,
          matchCondition: `Точный префикс аргументов ${JSON.stringify(meta.prefix)}`,
        }
      : forceConfirmAllow && (meta.kind === "allow_once" || meta.kind === "allow_always")
        ? {
            duration: meta.kind === "allow_always" ? copy.disclosure.duration : "Только этот запрос",
            scope: meta.kind === "allow_always" ? copy.disclosure.scope : "Текущий запрос",
            matchCondition: "Действие определяется исходными данными запроса",
            unknownParts:
              "Не удалось однозначно определить действие. Проверьте исходные данные в разделе «Детали»",
          }
        : copy.disclosure;

  return {
    key: `opt-${index}`,
    kind: meta.kind,
    verified: true,
    requiresConfirmation:
      copy.requiresConfirmation ||
      (forceConfirmAllow && (meta.kind === "allow_once" || meta.kind === "allow_always")),
    label,
    tone: copy.tone,
    answer: Object.freeze({ decision }),
    ...(exactAnswerJson !== undefined ? { exactAnswerJson } : {}),
    meta,
    disclosure,
  };
}

function disambiguateOptionLabels(
  options: readonly PermissionActionOption[],
): PermissionActionOption[] {
  const counts = new Map<string, number>();
  for (const opt of options) counts.set(opt.label, (counts.get(opt.label) ?? 0) + 1);
  const seen = new Map<string, number>();
  return options.map((opt) => {
    if ((counts.get(opt.label) ?? 0) <= 1) return opt;
    const hint =
      opt.meta?.optionId ??
      opt.meta?.nativeKind ??
      (opt.meta?.prefix ? JSON.stringify(opt.meta.prefix) : undefined) ??
      (opt.exactAnswerJson !== undefined
        ? compactTextSnippet(opt.exactAnswerJson)
        : compactValueSnippet(opt.answer["decision"]));
    let candidate = hint && hint !== opt.label ? `${opt.label} (${hint})` : opt.label;
    const dupIdx = (seen.get(candidate) ?? 0) + 1;
    seen.set(candidate, dupIdx);
    if (dupIdx > 1 || candidate === opt.label) candidate = `${candidate} #${dupIdx}`;
    return { ...opt, label: candidate };
  });
}

function extractLegacySchemaDecisions(schemaJson: Record<string, unknown>): unknown[] {
  const props = getOwnRecordValue(schemaJson, "properties");
  const decision = isRecord(props) ? getOwnRecordValue(props, "decision") : undefined;
  if (!isRecord(decision)) return [];
  const enumVal = getOwnRecordValue(decision, "enum");
  if (Array.isArray(enumVal)) return enumVal;
  const oneOf = getOwnRecordValue(decision, "oneOf");
  const anyOf = getOwnRecordValue(decision, "anyOf");
  const variants = Array.isArray(oneOf) ? oneOf : Array.isArray(anyOf) ? anyOf : null;
  if (!variants) return [];
  const out: unknown[] = [];
  for (const branch of variants) {
    if (!isRecord(branch)) continue;
    if (Object.hasOwn(branch, "const") && branch["const"] !== undefined) out.push(branch["const"]);
    else if (Array.isArray(getOwnRecordValue(branch, "enum"))) {
      out.push(...(branch["enum"] as unknown[]));
    }
  }
  return out;
}

function buildSpec(
  mode: PermissionDialogMode,
  title: string,
  overrides: Partial<PermissionDialogSpec> = {},
): PermissionDialogSpec {
  return {
    mode,
    secretBlocked: false,
    canUseRawJson: false,
    fingerprint: null,
    title,
    description: null,
    actionKind: null,
    target: null,
    command: null,
    cwd: null,
    actionDetails: null,
    mcpArguments: null,
    workflowScript: null,
    workflowArgs: null,
    permissionsPayload: null,
    permissionMeta: null,
    options: [],
    unavailableOptions: [],
    emptyDecisionList: false,
    hasDiscrepancy: false,
    discrepancyNote: null,
    actionNote: null,
    ...overrides,
  };
}

function resolveHeading(
  reason: string | null,
  summary: string | null,
  fallback: string,
): { readonly title: string; readonly description: string | null } {
  const title = reason ?? summary ?? fallback;
  const description =
    reason !== null && summary !== null && summary.trim() !== reason.trim()
      ? summary
      : null;
  return { title, description };
}

function mergeUnavailableOptions(
  lists: readonly (readonly UnavailablePermissionOption[])[],
): UnavailablePermissionOption[] {
  const seen = new Set<string>();
  const out: UnavailablePermissionOption[] = [];
  for (const list of lists) {
    for (const item of list) {
      const key = `${item.optionId ?? ""}\0${item.name ?? ""}\0${item.nativeKind ?? ""}`;
      if (seen.has(key)) continue;
      seen.add(key);
      out.push(item);
    }
  }
  return out;
}

// Display only. The driver reconciles the two copies before supplying a target.
function extractMcpArguments(payload: Record<string, unknown>): Record<string, unknown> | null {
  const call = getOwnRecordValue(payload, "toolCall");
  if (!isRecord(call)) return null;
  const input = getOwnRecordValue(call, "rawInput") ?? getOwnRecordValue(call, "args");
  const args = isRecord(input) ? getOwnRecordValue(input, "Arguments") : null;
  return isRecord(args) ? args : null;
}

function isWorkflowToolName(value: unknown): boolean {
  return typeof value === "string" && value.trim().toLowerCase() === "run_workflow";
}

// Display only. The driver reconciles the two copies before supplying a target.
function extractWorkflowInput(
  payload: Record<string, unknown>,
): { readonly script: string | null; readonly args: Record<string, unknown> | null } {
  const call = getOwnRecordValue(payload, "toolCall");
  if (!isRecord(call)) return { script: null, args: null };
  const meta = getOwnRecordValue(call, "_meta");
  const metaName = isRecord(meta) ? getOwnRecordValue(meta, "toolName") : undefined;
  if (!isWorkflowToolName(getOwnRecordValue(call, "name")) && !isWorkflowToolName(metaName)) {
    return { script: null, args: null };
  }
  const input = getOwnRecordValue(call, "rawInput") ?? getOwnRecordValue(call, "args");
  if (!isRecord(input)) return { script: null, args: null };
  const script = nonEmptyString(getOwnRecordValue(input, "Script"));
  const rawArgs = getOwnRecordValue(input, "Args");
  const args = isRecord(rawArgs) && Object.keys(rawArgs).length > 0 ? rawArgs : null;
  return { script, args };
}

function inspectVerifiedConfirm(
  verifiedSchema: PermissionSchema,
  payload: Record<string, unknown>,
  fingerprint: string,
  exactSidecar?: unknown,
): PermissionDialogSpec {
  const meta = verifiedSchema["x-zavod-permission"];
  const ctx = reconcileActionContext(meta, payload);
  const reconciled = reconcileVerifiedDecisions(verifiedSchema, payload, exactSidecar);
  const summary = nonEmptyString(meta.summary);
  const heading = resolveHeading(
    ctx.agentReason,
    summary ?? extractRawActionTitle(payload),
    ctx.command ? "Разрешить выполнение команды?" : "Разрешить действие?",
  );
  const actionDetails = projectActionDetails(payload, {
    command: ctx.command,
    cwd: ctx.cwd,
    title: heading.title,
    description: heading.description,
    hasPermissionsPayload: false,
    conflicts: ctx.conflicts,
  });
  const hasVerifiedAction = ctx.command !== null || summary !== null;
  const forceConfirmAllow = ctx.conflictNote !== null || !hasVerifiedAction;
  const rawOptions: PermissionActionOption[] = [];
  const filteredUnavailable: UnavailablePermissionOption[] = [];
  for (const match of reconciled.matches) {
    if (isUnverifiedPersistentNativeOption(match.meta)) {
      filteredUnavailable.push({
        optionId: nonEmptyString(match.meta.optionId) ?? undefined,
        name: nonEmptyString(match.meta.name) ?? undefined,
        nativeKind: match.meta.nativeKind,
        reason: UNAVAILABLE_RULE_REASON,
      });
      continue;
    }
    rawOptions.push(
      makeVerifiedOption(
        match.decision,
        match.meta,
        rawOptions.length,
        forceConfirmAllow,
        match.exactDecisionJson,
      ),
    );
  }
  const unavailableOptions = mergeUnavailableOptions([
    extractPayloadUnavailableOptions(payload),
    filteredUnavailable,
  ]);
  const notes = [ctx.conflictNote, reconciled.discrepancyNote].filter(Boolean);
  const hasDiscrepancy = reconciled.hasDiscrepancy || ctx.conflictNote !== null;
  const actionNote =
    ctx.conflictNote === null && !hasVerifiedAction
      ? "Не удалось однозначно определить действие. Проверьте исходные данные в разделе «Детали»."
      : null;

  const workflow =
    meta.actionKind === "other" && meta.target && !forceConfirmAllow
      ? extractWorkflowInput(payload)
      : { script: null, args: null };

  return buildSpec("verified_confirm", heading.title, {
    fingerprint,
    // Exhaustive verified const schema: read-only JSON inspection only, no arbitrary JSON bypass.
    canUseRawJson: false,
    description: heading.description,
    actionKind: meta.actionKind ?? null,
    mcpArguments: meta.actionKind === "mcp" && meta.target && !forceConfirmAllow
      ? extractMcpArguments(payload)
      : null,
    workflowScript: workflow.script,
    workflowArgs: workflow.args,
    target: nonEmptyString(meta.target),
    command: ctx.command,
    cwd: ctx.cwd,
    actionDetails,
    permissionMeta: meta,
    options: disambiguateOptionLabels(rawOptions),
    unavailableOptions,
    emptyDecisionList: reconciled.emptyDecisionList,
    hasDiscrepancy,
    discrepancyNote: notes.length > 0 ? notes.join(". ") : null,
    actionNote,
  });
}

function inspectStructuredPermissions(
  dialog: Dialog,
  payload: Record<string, unknown>,
  fingerprint: string,
): PermissionDialogSpec {
  const req = extractPermissionsRequest(dialog);
  const options: PermissionActionOption[] = STRUCTURED_OPTIONS.map((item) => ({
    key: item.key,
    kind: item.kind,
    verified: false,
    requiresConfirmation: item.copy.requiresConfirmation,
    label: item.copy.label,
    tone: item.copy.tone,
    answer: Object.freeze(buildPermissionsAnswer(req.permissions, item.action)),
    disclosure: item.copy.disclosure,
  }));
  const reason = nonEmptyString(req.reason);
  const title = reason ?? "Запрос дополнительных прав";
  const cwd = nonEmptyString(getOwnRecordValue(payload, "cwd"));
  const actionDetails = projectActionDetails(payload, {
    command: null,
    cwd,
    title,
    description: null,
    hasPermissionsPayload: true,
  });
  return buildSpec("structured_permissions", title, {
    fingerprint,
    canUseRawJson: true,
    cwd,
    actionDetails,
    permissionsPayload: req.permissions,
    options,
  });
}

function inspectLegacyOrRaw(
  dialog: Dialog,
  payload: Record<string, unknown>,
  fingerprint: string,
): PermissionDialogSpec {
  const command = nonEmptyString(getOwnRecordValue(payload, "command"));
  const rawDesc =
    nonEmptyString(getOwnRecordValue(payload, "description")) ??
    nonEmptyString(getOwnRecordValue(payload, "message")) ??
    nonEmptyString(getOwnRecordValue(payload, "prompt")) ??
    extractRawActionTitle(payload);
  const rawReason = nonEmptyString(getOwnRecordValue(payload, "reason"));
  const cwd = nonEmptyString(getOwnRecordValue(payload, "cwd"));
  const baseContext = { fingerprint, command, cwd };

  if (classifyDialog(dialog) === "confirm") {
    const hasAvailable = Object.hasOwn(payload, "availableDecisions");
    const rawAvailable = hasAvailable ? payload["availableDecisions"] : undefined;
    if (hasAvailable && !Array.isArray(rawAvailable)) {
      return buildSpec("blocked", "Запрос подтверждения повреждён", {
        fingerprint,
        hasDiscrepancy: true,
        discrepancyNote: "Список допустимых решений повреждён, ручной обход отключён",
      });
    }
    const schemaObj = isRecord(dialog.schemaJson) ? dialog.schemaJson : {};
    const rawList = hasAvailable
      ? (rawAvailable as unknown[])
      : extractLegacySchemaDecisions(schemaObj);
    const emptyDecisionList = hasAvailable && rawList.length === 0;
    const legacyAcpConfirm = isLegacyAcpConfirm(schemaObj, payload);
    const allowEditableRejection = schemaAllowsEditableDeniedRejection(schemaObj);

    const seen = new Set<string>();
    const options: PermissionActionOption[] = [];
    const unavailableOptions: UnavailablePermissionOption[] = [];
    for (const entry of rawList) {
      const key = canonicalJson(entry);
      if (key === null || seen.has(key)) continue;
      seen.add(key);
      if (legacyAcpConfirm && (entry === "Always allow" || entry === "Always deny")) {
        unavailableOptions.push({ name: entry, reason: UNAVAILABLE_RULE_REASON });
        continue;
      }
      const editableRejection = allowEditableRejection && extractDeniedRejection(entry) === "";
      options.push({
        key: `opt-${options.length}`,
        kind: "unknown",
        verified: false,
        requiresConfirmation: true,
        editableRejection: editableRejection || undefined,
        label: editableRejection ? "Отклонить" : compactValueSnippet(entry),
        tone: "secondary",
        answer: Object.freeze({ decision: entry }),
        disclosure: LEGACY_DISCLOSURE,
      });
    }
    const heading = resolveHeading(
      rawReason,
      rawDesc,
      "Запрос подтверждения без проверенной схемы",
    );
    const actionDetails = projectActionDetails(payload, {
      command,
      cwd,
      title: heading.title,
      description: heading.description,
      hasPermissionsPayload: false,
    });
    return buildSpec("legacy_confirm", heading.title, {
      ...baseContext,
      description: heading.description,
      actionDetails,
      // Legacy confirm excludes submitting decisions outside the explicit list.
      canUseRawJson: false,
      options: disambiguateOptionLabels(options),
      unavailableOptions,
      emptyDecisionList,
      discrepancyNote:
        "Срок и область действия не подтверждены схемой, любой вариант требует отдельного подтверждения",
    });
  }

  const rawHeading = resolveHeading(
    rawReason,
    rawDesc,
    "Запрос с неизвестным форматом ответа",
  );
  const actionDetails = projectActionDetails(payload, {
    command,
    cwd,
    title: rawHeading.title,
    description: rawHeading.description,
    hasPermissionsPayload: false,
  });
  return buildSpec("raw_fallback", rawHeading.title, {
    ...baseContext,
    description: rawHeading.description,
    actionDetails,
    canUseRawJson: true,
    discrepancyNote:
      "Формат этого запроса не проверен, отправка доступна только через JSON с отдельным подтверждением",
  });
}

/**
 * Inspects any non-user_input, non-MCP dialog and produces a strictly typed
 * specification for `PermissionDock`.
 */
export function inspectPermissionDialog(dialog: Dialog): PermissionDialogSpec {
  const projection = permissionJsonProjection(dialog);
  const fingerprint = computeDialogProposalFingerprint(dialog, projection);
  if (fingerprint === null) {
    if (isPermissionSecretBlocked(dialog)) {
      return buildSpec("blocked", "Запрос содержит скрытые поля", { secretBlocked: true });
    }
    return buildSpec("blocked", "Запрос содержит некорректные данные JSON", {
      hasDiscrepancy: true,
      discrepancyNote: "Не удалось однозначно проверить данные запроса, отправка отключена",
    });
  }

  const payload = isRecord(projection.payload) ? projection.payload : {};

  if (dialog.kind === "confirm") {
    const verifiedSchema = parsePermissionSchema(projection.schema);
    if (verifiedSchema) {
      return inspectVerifiedConfirm(
        verifiedSchema,
        payload,
        fingerprint,
        dialog.schemaExactJson === undefined ? dialog.permissionDecisionExactJson : undefined,
      );
    }
    if (hasPermissionSchemaExtension(projection.schema)) {
      return buildSpec("blocked", "Схема разрешения повреждена", {
        fingerprint,
        hasDiscrepancy: true,
        discrepancyNote:
          "Расширение схемы разрешения повреждено, откат к упрощённой форме и ручному обходу отключён",
      });
    }
  }

  if (dialog.kind === "permissions") {
    return inspectStructuredPermissions(dialog, payload, fingerprint);
  }

  return inspectLegacyOrRaw(dialog, payload, fingerprint);
}
