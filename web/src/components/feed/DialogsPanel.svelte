<script lang="ts">
  import {
    AlertTriangle,
    Check,
    MessageSquareWarning,
    RotateCcw,
    Send,
    ShieldCheck,
    X,
  } from "lucide-svelte";
  import type { Dialog } from "../../gen/client.js";
  import {
    buildConfirmAnswer,
    buildDefaultRawDialogAnswer,
    buildPermissionsAnswer,
    buildUserInputAnswer,
    classifyDialog,
    extractConfirmDecisions,
    extractDialogPrompt,
    extractPermissionsRequest,
    hasSecretUserInputQuestion,
    inspectUserInputDialog,
    isUserInputSecretBlocked,
    parseRawDialogAnswer,
    SECRET_INPUT_BLOCKED_MESSAGE,
    validateUserInputAnswers,
    type ConfirmDecisionValue,
    type PermissionsDecisionAction,
    type UserInputDraftValue,
    type UserInputQuestion,
  } from "../../lib/dialogs.js";
  import { inspectMCPElicitation } from "../../lib/mcp-elicitation.js";
  import { formatJsonSafe } from "../../lib/xray.js";
  import type { ComposerStore } from "../../stores/composer.svelte.js";
  import Badge from "../ui/Badge.svelte";
  import Button from "../ui/Button.svelte";
  import Tooltip from "../ui/Tooltip.svelte";
  import MCPElicitationForm from "./MCPElicitationForm.svelte";

  interface Props {
    nodeId: string;
    sessionId: string;
    dialogs: readonly Dialog[];
    composer: ComposerStore;
    nodeOnline: boolean;
  }

  let { nodeId, sessionId, dialogs, composer, nodeOnline }: Props = $props();

  let rawModeByRequest = $state<Record<string, boolean>>({});
  let rawTextByRequest = $state<Record<string, string>>({});
  let formErrorByRequest = $state<Record<string, string | null>>({});
  let userInputStateByRequest = $state<
    Record<string, Record<string, UserInputDraftValue>>
  >({});

  function getQuestionDraft(
    requestId: string,
    questionId: string,
  ): UserInputDraftValue {
    return userInputStateByRequest[requestId]?.[questionId] ?? {};
  }

  function updateQuestionDraft(
    dialog: Dialog,
    questions: readonly UserInputQuestion[],
    questionId: string,
    patch: Partial<UserInputDraftValue>,
  ): void {
    if (hasSecretUserInputQuestion(questions)) {
      return;
    }
    const reqId = dialog.requestId;
    const prevReq = userInputStateByRequest[reqId] ?? {};
    const nextReq: Record<string, UserInputDraftValue> = {
      ...prevReq,
      [questionId]: {
        ...(prevReq[questionId] ?? {}),
        ...patch,
      },
    };
    userInputStateByRequest = {
      ...userInputStateByRequest,
      [reqId]: nextReq,
    };
    formErrorByRequest = { ...formErrorByRequest, [reqId]: null };
    const built = buildUserInputAnswer(questions, nextReq);
    composer.setDialogAnswer(
      nodeId,
      sessionId,
      reqId,
      built as unknown as Record<string, unknown>,
    );
  }

  async function submitUserInput(
    dialog: Dialog,
    questions: readonly UserInputQuestion[],
  ): Promise<void> {
    if (hasSecretUserInputQuestion(questions)) {
      formErrorByRequest = {
        ...formErrorByRequest,
        [dialog.requestId]: SECRET_INPUT_BLOCKED_MESSAGE,
      };
      return;
    }
    if (!nodeOnline) return;
    const reqId = dialog.requestId;
    const values = userInputStateByRequest[reqId] ?? {};
    const validationError = validateUserInputAnswers(questions, values);
    if (validationError) {
      formErrorByRequest = {
        ...formErrorByRequest,
        [reqId]: validationError,
      };
      return;
    }
    formErrorByRequest = { ...formErrorByRequest, [reqId]: null };
    const answer = buildUserInputAnswer(questions, values);
    await composer.submitDialogAnswer(
      nodeId,
      sessionId,
      reqId,
      answer as unknown as Record<string, unknown>,
    );
  }

  async function submitPermissions(
    dialog: Dialog,
    requestedPermissions: Record<string, unknown>,
    action: PermissionsDecisionAction,
  ): Promise<void> {
    if (!nodeOnline) return;
    formErrorByRequest = { ...formErrorByRequest, [dialog.requestId]: null };
    const answer = buildPermissionsAnswer(requestedPermissions, action);
    await composer.submitDialogAnswer(
      nodeId,
      sessionId,
      dialog.requestId,
      answer as unknown as Record<string, unknown>,
    );
  }

  async function submitConfirm(
    dialog: Dialog,
    decision: ConfirmDecisionValue,
  ): Promise<void> {
    if (!nodeOnline) return;
    formErrorByRequest = { ...formErrorByRequest, [dialog.requestId]: null };
    const answer = buildConfirmAnswer(decision);
    await composer.submitDialogAnswer(
      nodeId,
      sessionId,
      dialog.requestId,
      answer as unknown as Record<string, unknown>,
    );
  }

  async function submitRawJson(dialog: Dialog): Promise<void> {
    if (isUserInputSecretBlocked(dialog)) {
      formErrorByRequest = {
        ...formErrorByRequest,
        [dialog.requestId]: SECRET_INPUT_BLOCKED_MESSAGE,
      };
      return;
    }
    if (!nodeOnline) return;
    const reqId = dialog.requestId;
    const raw =
      rawTextByRequest[reqId] ??
      formatJsonSafe(buildDefaultRawDialogAnswer(dialog));
    const parsed = parseRawDialogAnswer(raw);
    if (!parsed.ok) {
      formErrorByRequest = {
        ...formErrorByRequest,
        [reqId]: parsed.error,
      };
      return;
    }
    formErrorByRequest = { ...formErrorByRequest, [reqId]: null };
    await composer.submitDialogAnswer(nodeId, sessionId, reqId, parsed.value);
  }

  function toggleRawMode(dialog: Dialog): void {
    if (isUserInputSecretBlocked(dialog)) {
      return;
    }
    const reqId = dialog.requestId;
    const next = !rawModeByRequest[reqId];
    rawModeByRequest = { ...rawModeByRequest, [reqId]: next };
    formErrorByRequest = { ...formErrorByRequest, [reqId]: null };
    if (next && rawTextByRequest[reqId] === undefined) {
      const draft = composer.getDialogDraft(nodeId, sessionId, reqId);
      const initial =
        Object.keys(draft.answer).length > 0
          ? draft.answer
          : buildDefaultRawDialogAnswer(dialog);
      rawTextByRequest = {
        ...rawTextByRequest,
        [reqId]: formatJsonSafe(initial),
      };
    }
  }
</script>

{#if dialogs.length > 0}
  <section class="zavod-column-track border-t border-border-subtle bg-bg-panel/95 py-2.5">
    <div class="zavod-column-shell space-y-2">
      <div class="flex items-center gap-1.5 text-[11px] font-medium text-status-waiting">
        <MessageSquareWarning class="h-3.5 w-3.5" />
        <span>Open dialogs ({dialogs.length})</span>
      </div>

      {#each dialogs as dialog (dialog.requestId)}
        {@const draft = composer.getDialogDraft(nodeId, sessionId, dialog.requestId)}
        {@const formKind = classifyDialog(dialog)}
        {@const userInputSpec =
          formKind === "user_input" ? inspectUserInputDialog(dialog) : null}
        {@const questions = userInputSpec ? userInputSpec.questions : []}
        {@const secretBlocked = Boolean(userInputSpec?.secretBlocked)}
        {@const permissionsReq = formKind === "permissions" ? extractPermissionsRequest(dialog) : null}
        {@const mcpElicitation = formKind === "mcp_elicitation" ? inspectMCPElicitation(dialog) : null}
        {@const confirmDecisions = formKind === "confirm" ? extractConfirmDecisions(dialog) : []}
        {@const effectiveRawMode =
          !secretBlocked &&
          (Boolean(rawModeByRequest[dialog.requestId]) ||
            formKind === "raw" ||
            (formKind === "user_input" && questions.length === 0))}
        <div
          data-dialog-id={dialog.requestId}
          class="rounded-md border border-status-waiting/35 bg-bg-surface p-3"
        >
          <div class="flex items-start justify-between gap-2">
            <div class="min-w-0 space-y-1">
              <div class="flex flex-wrap items-center gap-1.5">
                <Badge tone="waiting" mono>{dialog.kind}</Badge>
                <Badge
                  tone={dialog.state === "uncertain"
                    ? "uncertain"
                    : dialog.state === "failed"
                      ? "danger"
                      : "neutral"}
                >
                  {dialog.state}
                </Badge>
                <span class="font-mono text-[10px] text-text-faint">
                  {dialog.requestId}
                </span>
              </div>
              <p class="text-xs text-text-primary">{extractDialogPrompt(dialog)}</p>
            </div>

            {#if !secretBlocked && formKind !== "raw" && formKind !== "mcp_elicitation" && !(formKind === "user_input" && questions.length === 0)}
              <button
                type="button"
                onclick={() => toggleRawMode(dialog)}
                class="shrink-0 rounded border border-border-subtle px-1.5 py-0.5 font-mono text-[10px] text-text-muted hover:text-text-primary cursor-pointer"
              >
                {effectiveRawMode ? "form" : "json"}
              </button>
            {/if}
          </div>

          {#if Object.keys(dialog.payloadJson).length > 0}
            <details class="mt-2">
              <summary class="cursor-pointer text-[11px] text-text-muted hover:text-text-secondary">
                Request payload
              </summary>
              <pre class="mt-1 max-h-36 overflow-auto rounded border border-border-subtle bg-bg-code p-2 font-mono text-[10px] text-text-secondary">{formatJsonSafe(dialog.payloadJson)}</pre>
            </details>
          {/if}

          <div class="mt-2.5">
            {#if effectiveRawMode}
              <div class="space-y-1.5">
                <textarea
                  rows="3"
                  value={rawTextByRequest[dialog.requestId] ??
                    formatJsonSafe(buildDefaultRawDialogAnswer(dialog))}
                  oninput={(e) => {
                    rawTextByRequest = {
                      ...rawTextByRequest,
                      [dialog.requestId]: e.currentTarget.value,
                    };
                  }}
                  disabled={!nodeOnline || draft.submitting}
                  class="w-full rounded border border-border-default bg-bg-code p-2 font-mono text-xs text-text-primary focus:border-accent focus:outline-none"
                ></textarea>
                {#if formErrorByRequest[dialog.requestId]}
                  <div class="text-[11px] text-status-danger">
                    {formErrorByRequest[dialog.requestId]}
                  </div>
                {/if}
                <Button
                  variant="primary"
                  size="xs"
                  disabled={!nodeOnline || draft.submitting}
                  onclick={() => submitRawJson(dialog)}
                >
                  <Send class="h-3 w-3" />
                  Submit JSON answer
                </Button>
              </div>
            {:else if mcpElicitation}
              <MCPElicitationForm
                elicitation={mcpElicitation}
                disabled={!nodeOnline || draft.submitting}
                onAnswer={(answer) => void composer.submitDialogAnswer(nodeId, sessionId, dialog.requestId, answer)}
              />
            {:else if formKind === "user_input" && secretBlocked}
              <div
                role="alert"
                data-secret-blocked="true"
                class="space-y-2 rounded-md border border-status-danger/40 bg-status-danger-soft p-2.5 text-xs text-status-danger"
              >
                <div class="flex items-start gap-2">
                  <AlertTriangle class="mt-0.5 h-3.5 w-3.5 shrink-0" />
                  <div class="space-y-1">
                    <p class="font-medium">
                      {userInputSpec?.blockedReason ?? SECRET_INPUT_BLOCKED_MESSAGE}
                    </p>
                    <p class="text-[11px] opacity-90">
                      Plaintext submission is disabled for dialogs containing secret questions.
                    </p>
                  </div>
                </div>

                {#if questions.length > 0}
                  <ul class="space-y-1 pl-5 text-[11px] text-text-secondary">
                    {#each questions as q (q.id)}
                      <li class="flex flex-wrap items-center gap-1.5">
                        <span class="font-medium text-text-primary">{q.header ?? q.id}:</span>
                        <span>{q.question}</span>
                        {#if q.isSecret}
                          <Badge tone="danger">secret</Badge>
                        {/if}
                      </li>
                    {/each}
                  </ul>
                {/if}
              </div>
            {:else if formKind === "user_input"}
              <form
                onsubmit={(e) => {
                  e.preventDefault();
                  void submitUserInput(dialog, questions);
                }}
                class="space-y-3"
              >
                {#each questions as q (q.id)}
                  {@const qDraft = getQuestionDraft(dialog.requestId, q.id)}
                  <fieldset class="space-y-1.5 rounded border border-border-subtle/80 bg-bg-panel/60 p-2.5">
                    <legend class="px-1 text-[11px] font-medium text-text-secondary">
                      {q.header ?? q.id}
                    </legend>
                    <p class="text-xs text-text-primary">{q.question}</p>

                    {#if q.options.length > 0}
                      <div class="space-y-1">
                        {#each q.options as opt (opt.label)}
                          <label class="flex items-start gap-2 rounded px-1.5 py-1 text-xs hover:bg-bg-hover cursor-pointer">
                            <input
                              type="radio"
                              name={`dlg-${dialog.requestId}-${q.id}`}
                              checked={!qDraft.useOther && qDraft.selected === opt.label}
                              onchange={() =>
                                updateQuestionDraft(dialog, questions, q.id, {
                                  selected: opt.label,
                                  useOther: false,
                                })}
                              disabled={!nodeOnline || draft.submitting}
                              class="mt-0.5"
                            />
                            <span class="min-w-0">
                              <span class="block font-medium text-text-primary">
                                {opt.label}
                              </span>
                              {#if opt.description}
                                <span class="block text-[11px] text-text-muted">
                                  {opt.description}
                                </span>
                              {/if}
                            </span>
                          </label>
                        {/each}

                        {#if q.isOther}
                          <div class="space-y-1 rounded px-1.5 py-1">
                            <label class="flex items-center gap-2 text-xs cursor-pointer">
                              <input
                                type="radio"
                                name={`dlg-${dialog.requestId}-${q.id}`}
                                checked={Boolean(qDraft.useOther)}
                                onchange={() =>
                                  updateQuestionDraft(dialog, questions, q.id, {
                                    useOther: true,
                                  })}
                                disabled={!nodeOnline || draft.submitting}
                              />
                              <span class="font-medium text-text-primary">Other</span>
                            </label>
                            {#if qDraft.useOther}
                              <input
                                type="text"
                                value={qDraft.otherText ?? ""}
                                oninput={(e) =>
                                  updateQuestionDraft(dialog, questions, q.id, {
                                    useOther: true,
                                    otherText: e.currentTarget.value,
                                  })}
                                disabled={!nodeOnline || draft.submitting}
                                placeholder="Enter custom response..."
                                class="w-full rounded-md border border-border-default bg-bg-surface px-2.5 py-1 text-xs text-text-primary placeholder:text-text-faint focus:border-accent focus:outline-none"
                              />
                            {/if}
                          </div>
                        {/if}
                      </div>
                    {:else}
                      <input
                        type="text"
                        value={qDraft.otherText ?? qDraft.selected ?? ""}
                        oninput={(e) =>
                          updateQuestionDraft(dialog, questions, q.id, {
                            otherText: e.currentTarget.value,
                          })}
                        disabled={!nodeOnline || draft.submitting}
                        placeholder="Enter response..."
                        class="w-full rounded-md border border-border-default bg-bg-surface px-2.5 py-1 text-xs text-text-primary placeholder:text-text-faint focus:border-accent focus:outline-none"
                      />
                    {/if}
                  </fieldset>
                {/each}

                {#if formErrorByRequest[dialog.requestId]}
                  <div class="text-[11px] text-status-danger">
                    {formErrorByRequest[dialog.requestId]}
                  </div>
                {/if}

                <Button
                  type="submit"
                  variant="primary"
                  size="xs"
                  disabled={!nodeOnline || draft.submitting}
                >
                  <Send class="h-3 w-3" />
                  Submit answers
                </Button>
              </form>
            {:else if formKind === "permissions" && permissionsReq}
              <div class="space-y-2">
                <div class="rounded border border-border-subtle bg-bg-code p-2">
                  <div class="mb-1 flex items-center gap-1.5 text-[10px] font-medium uppercase tracking-wide text-text-muted">
                    <ShieldCheck class="h-3 w-3" />
                    <span>Requested permissions</span>
                  </div>
                  <pre class="max-h-32 overflow-auto font-mono text-[11px] text-text-primary">{formatJsonSafe(permissionsReq.permissions)}</pre>
                </div>

                <div class="flex flex-wrap items-center gap-1.5">
                  <Button
                    variant="primary"
                    size="xs"
                    disabled={!nodeOnline || draft.submitting}
                    onclick={() =>
                      submitPermissions(dialog, permissionsReq.permissions, "allow_turn")}
                  >
                    <Check class="h-3 w-3" />
                    Allow for turn
                  </Button>
                  <Button
                    variant="secondary"
                    size="xs"
                    disabled={!nodeOnline || draft.submitting}
                    onclick={() =>
                      submitPermissions(dialog, permissionsReq.permissions, "allow_session")}
                  >
                    <ShieldCheck class="h-3 w-3" />
                    Allow for session
                  </Button>
                  <Button
                    variant="danger"
                    size="xs"
                    disabled={!nodeOnline || draft.submitting}
                    onclick={() =>
                      submitPermissions(dialog, permissionsReq.permissions, "deny")}
                  >
                    <X class="h-3 w-3" />
                    Deny
                  </Button>
                </div>
              </div>
            {:else}
              <div class="flex flex-wrap items-center gap-1.5">
                {#each confirmDecisions as opt (opt.key)}
                  <Tooltip text={opt.description ?? ""} disabled={!opt.description} placement="top">
                    <Button
                      variant={opt.tone}
                      size="xs"
                      disabled={!nodeOnline || draft.submitting}
                      onclick={() => submitConfirm(dialog, opt.value)}
                    >
                      {#if opt.value === "accept" || opt.value === "approved"}
                        <Check class="h-3 w-3" />
                      {:else if opt.value === "decline" || opt.value === "denied" || (typeof opt.value === "object" && opt.value !== null && "denied" in opt.value)}
                        <X class="h-3 w-3" />
                      {/if}
                      {opt.label}
                    </Button>
                  </Tooltip>
                {/each}
              </div>
            {/if}
          </div>

          {#if draft.error}
            <div class="mt-2 flex items-center justify-between gap-2 rounded border border-status-uncertain/35 bg-status-uncertain-soft px-2.5 py-1.5 text-[11px] text-status-uncertain">
              <div class="flex items-center gap-1.5">
                <AlertTriangle class="h-3 w-3 shrink-0" />
                <span>
                  {draft.error}
                  {#if draft.pendingCommandId}
                    <code class="ml-1 opacity-80">({draft.pendingCommandId.slice(0, 8)})</code>
                  {/if}
                </span>
              </div>
              {#if draft.outcomeUncertain && draft.pendingCommandId}
                <Button
                  variant="warning"
                  size="xs"
                  disabled={!nodeOnline || draft.submitting}
                  onclick={() =>
                    composer.retryDialogAnswer(
                      nodeId,
                      sessionId,
                      dialog.requestId,
                    )}
                >
                  <RotateCcw class="h-3 w-3" />
                  Retry
                </Button>
              {/if}
            </div>
          {/if}
        </div>
      {/each}
    </div>
  </section>
{/if}
