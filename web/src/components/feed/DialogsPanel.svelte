<script lang="ts">
  import {
    AlertTriangle,
    Check,
    MessageSquareWarning,
    RotateCcw,
    Send,
    X,
  } from "lucide-svelte";
  import type { Dialog } from "../../gen/client.js";
  import { formatJsonSafe } from "../../lib/xray.js";
  import type { ComposerStore } from "../../stores/composer.svelte.js";
  import Badge from "../ui/Badge.svelte";
  import Button from "../ui/Button.svelte";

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
  let parseErrorByRequest = $state<Record<string, string | null>>({});

  function extractPrompt(dialog: Dialog): string {
    const p = dialog.payloadJson;
    for (const key of ["message", "prompt", "question", "title", "description"]) {
      const val = p[key];
      if (typeof val === "string" && val.trim()) {
        return val;
      }
    }
    return `Dialog request (${dialog.kind})`;
  }

  function extractChoices(dialog: Dialog): string[] {
    const schema = dialog.schemaJson;
    if (Array.isArray(schema["enum"])) {
      return schema["enum"].map(String);
    }
    if (Array.isArray(schema["choices"])) {
      return schema["choices"].map(String);
    }
    const props = schema["properties"];
    if (props && typeof props === "object") {
      const record = props as Record<string, unknown>;
      for (const field of ["decision", "choice", "action", "option"]) {
        const sub = record[field];
        if (sub && typeof sub === "object" && Array.isArray((sub as Record<string, unknown>)["enum"])) {
          return ((sub as Record<string, unknown>)["enum"] as unknown[]).map(String);
        }
      }
    }
    const payloadOptions = dialog.payloadJson["options"];
    if (Array.isArray(payloadOptions)) {
      return payloadOptions.map((item) =>
        typeof item === "string"
          ? item
          : typeof item === "object" && item !== null && "label" in item
            ? String((item as Record<string, unknown>)["label"])
            : String(item),
      );
    }
    return [];
  }

  function isApprovalKind(dialog: Dialog): boolean {
    const k = dialog.kind.toLowerCase();
    return k.includes("confirm") || k.includes("approve") || k.includes("permission");
  }

  function getTextValue(requestId: string): string {
    const draft = composer.getDialogDraft(nodeId, sessionId, requestId);
    const val = draft.answer["value"] ?? draft.answer["text"];
    return typeof val === "string" ? val : "";
  }

  function setTextValue(requestId: string, value: string): void {
    composer.setDialogAnswer(nodeId, sessionId, requestId, { value, text: value });
  }

  async function submitChoice(dialog: Dialog, choice: string): Promise<void> {
    if (!nodeOnline) return;
    await composer.submitDialogAnswer(nodeId, sessionId, dialog.requestId, {
      decision: choice,
      choice,
    });
  }

  async function submitApproval(dialog: Dialog, approved: boolean): Promise<void> {
    if (!nodeOnline) return;
    await composer.submitDialogAnswer(nodeId, sessionId, dialog.requestId, {
      approved,
      decision: approved ? "approve" : "deny",
    });
  }

  async function submitForm(dialog: Dialog): Promise<void> {
    if (!nodeOnline) return;
    const reqId = dialog.requestId;
    if (rawModeByRequest[reqId]) {
      const raw = rawTextByRequest[reqId] ?? "{}";
      try {
        const parsed = JSON.parse(raw) as unknown;
        if (typeof parsed !== "object" || parsed === null || Array.isArray(parsed)) {
          parseErrorByRequest = {
            ...parseErrorByRequest,
            [reqId]: "Answer JSON must be an object.",
          };
          return;
        }
        parseErrorByRequest = { ...parseErrorByRequest, [reqId]: null };
        await composer.submitDialogAnswer(
          nodeId,
          sessionId,
          reqId,
          parsed as Record<string, unknown>,
        );
      } catch {
        parseErrorByRequest = {
          ...parseErrorByRequest,
          [reqId]: "Invalid JSON syntax.",
        };
      }
      return;
    }

    const draft = composer.getDialogDraft(nodeId, sessionId, reqId);
    await composer.submitDialogAnswer(nodeId, sessionId, reqId, draft.answer);
  }

  function toggleRawMode(dialog: Dialog): void {
    const reqId = dialog.requestId;
    const next = !rawModeByRequest[reqId];
    rawModeByRequest = { ...rawModeByRequest, [reqId]: next };
    if (next && rawTextByRequest[reqId] === undefined) {
      const draft = composer.getDialogDraft(nodeId, sessionId, reqId);
      rawTextByRequest = {
        ...rawTextByRequest,
        [reqId]: formatJsonSafe(draft.answer),
      };
    }
  }
</script>

{#if dialogs.length > 0}
  <section class="border-t border-border-subtle bg-bg-panel/95 px-4 py-2.5">
    <div class="mx-auto max-w-4xl space-y-2">
      <div class="flex items-center gap-1.5 text-[11px] font-medium text-status-waiting">
        <MessageSquareWarning class="h-3.5 w-3.5" />
        <span>Open dialogs ({dialogs.length})</span>
      </div>

      {#each dialogs as dialog (dialog.requestId)}
        {@const draft = composer.getDialogDraft(nodeId, sessionId, dialog.requestId)}
        {@const choices = extractChoices(dialog)}
        {@const approval = isApprovalKind(dialog)}
        {@const rawMode = Boolean(rawModeByRequest[dialog.requestId])}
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
              <p class="text-xs text-text-primary">{extractPrompt(dialog)}</p>
            </div>

            <button
              type="button"
              onclick={() => toggleRawMode(dialog)}
              class="shrink-0 rounded border border-border-subtle px-1.5 py-0.5 font-mono text-[10px] text-text-muted hover:text-text-primary cursor-pointer"
            >
              {rawMode ? "form" : "json"}
            </button>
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
            {#if rawMode}
              <div class="space-y-1.5">
                <textarea
                  rows="3"
                  value={rawTextByRequest[dialog.requestId] ?? "{}"}
                  oninput={(e) => {
                    rawTextByRequest = {
                      ...rawTextByRequest,
                      [dialog.requestId]: e.currentTarget.value,
                    };
                  }}
                  disabled={!nodeOnline || draft.submitting}
                  class="w-full rounded border border-border-default bg-bg-code p-2 font-mono text-xs text-text-primary focus:border-accent focus:outline-none"
                ></textarea>
                {#if parseErrorByRequest[dialog.requestId]}
                  <div class="text-[11px] text-status-danger">
                    {parseErrorByRequest[dialog.requestId]}
                  </div>
                {/if}
                <Button
                  variant="primary"
                  size="xs"
                  disabled={!nodeOnline || draft.submitting}
                  onclick={() => submitForm(dialog)}
                >
                  <Send class="h-3 w-3" />
                  Submit JSON answer
                </Button>
              </div>
            {:else if choices.length > 0}
              <div class="flex flex-wrap gap-1.5">
                {#each choices as choice (choice)}
                  <Button
                    variant="secondary"
                    size="xs"
                    disabled={!nodeOnline || draft.submitting}
                    onclick={() => submitChoice(dialog, choice)}
                  >
                    {choice}
                  </Button>
                {/each}
              </div>
            {:else if approval}
              <div class="flex items-center gap-2">
                <Button
                  variant="primary"
                  size="xs"
                  disabled={!nodeOnline || draft.submitting}
                  onclick={() => submitApproval(dialog, true)}
                >
                  <Check class="h-3 w-3" />
                  Approve
                </Button>
                <Button
                  variant="danger"
                  size="xs"
                  disabled={!nodeOnline || draft.submitting}
                  onclick={() => submitApproval(dialog, false)}
                >
                  <X class="h-3 w-3" />
                  Deny
                </Button>
              </div>
            {:else}
              <form
                onsubmit={(e) => {
                  e.preventDefault();
                  void submitForm(dialog);
                }}
                class="flex items-center gap-2"
              >
                <input
                  type="text"
                  value={getTextValue(dialog.requestId)}
                  oninput={(e) => setTextValue(dialog.requestId, e.currentTarget.value)}
                  disabled={!nodeOnline || draft.submitting}
                  placeholder="Enter response..."
                  class="min-w-0 flex-1 rounded-md border border-border-default bg-bg-panel px-2.5 py-1 text-xs text-text-primary placeholder:text-text-faint focus:border-accent focus:outline-none"
                />
                <Button
                  type="submit"
                  variant="primary"
                  size="xs"
                  disabled={!nodeOnline || draft.submitting}
                >
                  <Send class="h-3 w-3" />
                  Respond
                </Button>
              </form>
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
                    composer.submitDialogAnswer(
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
