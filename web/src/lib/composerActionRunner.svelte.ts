import type { Session } from "../gen/client.js";
import type { ComposerStore, InputMode } from "../stores/composer.svelte.js";
import type { FirstSendStore } from "../stores/firstSend.svelte.js";
import type { SessionStore } from "../stores/session.svelte.js";
import {
  isTouchPhoneInput,
  type ComposerActionDescriptor,
  type ComposerActionKind,
  type ComposerActionsState,
} from "./composerActions.js";
import type { FirstSendActionResult } from "./firstSendState.js";
import type { SteerAvailability } from "./steerTarget.js";

export interface ComposerActionContext {
  readonly mode: "draft" | "session";
  readonly nodeId: string | null;
  readonly session: Session | null;
  readonly sessionStore: SessionStore;
  readonly composer: ComposerStore;
  readonly firstSend: FirstSendStore;
  readonly actions: ComposerActionsState;
  readonly steerAvailability: SteerAvailability;
  readonly isBusySession: boolean;
  readonly canSubmitDraft: boolean;
  readonly draftDisabledReason?: string;
  readonly canSubmitSession: boolean;
  readonly canContinueAfterStop: boolean;
  readonly canSubmitContinue: boolean;
  readonly canStop: boolean;
  readonly tryHandleExactAppCommand: () => boolean;
  readonly onValidationError: (reason: string | null) => void;
  readonly onFirstSendResult: (result: FirstSendActionResult) => void;
}

/**
 * Binds primary/menu action target protection to the currently confirmed root turn
 * without altering the session draft, selection cache, or focus key.
 */
export function buildActionTargetKey(
  mode: "draft" | "session",
  baseTargetKey: string,
  activeRootTurnId: string | null,
): string {
  if (mode === "draft") return baseTargetKey;
  return `${baseTargetKey}\u0000turn:${activeRootTurnId ?? ""}`;
}

/**
 * Coordinates composer action dispatch (`send`, `queue`, `steer`, `stop`, `continue`),
 * keyboard Enter/Cmd+Enter rules, and re-entry protection while the session textarea
 * remains editable during in-flight submissions.
 */
export class ComposerActionRunner {
  executing = $state(false);
  draftEditVersion = $state(0);
  private seq = 0;

  reset(): void {
    this.seq += 1;
    this.executing = false;
  }

  noteDraftEdit(): void {
    this.draftEditVersion += 1;
  }

  async execute(
    kind: ComposerActionKind,
    ctx: ComposerActionContext,
  ): Promise<void> {
    if (kind === "stop") {
      await this.stop(ctx);
      return;
    }
    if (kind === "continue") {
      await this.continueAfterStop(ctx);
      return;
    }
    await this.runEditableTextAction(ctx, () => this.submit(kind, ctx));
  }

  async stop(
    ctx: Pick<
      ComposerActionContext,
      "canStop" | "nodeId" | "session" | "sessionStore" | "composer"
    >,
  ): Promise<void> {
    if (
      !ctx.canStop ||
      ctx.sessionStore.stopPending ||
      ctx.sessionStore.stopPhase === "uncertain"
    ) {
      return;
    }
    if (ctx.nodeId && ctx.session) {
      ctx.composer.markStopRequested(ctx.nodeId, ctx.session.id);
    }
    await ctx.sessionStore.stop();
  }

  async runDraftContinue(
    ctx: Pick<
      ComposerActionContext,
      "firstSend" | "tryHandleExactAppCommand" | "onValidationError" | "onFirstSendResult"
    >,
  ): Promise<void> {
    await this.runEditableTextAction(ctx, async () => {
      ctx.onValidationError(null);
      ctx.onFirstSendResult(await ctx.firstSend.continueAttempt());
    });
  }

  async runDraftReplayLostInput(
    ctx: Pick<
      ComposerActionContext,
      "firstSend" | "tryHandleExactAppCommand" | "onValidationError" | "onFirstSendResult"
    >,
  ): Promise<void> {
    await this.runEditableTextAction(ctx, async () => {
      ctx.onValidationError(null);
      ctx.onFirstSendResult(await ctx.firstSend.replayLostInputWithSameKey());
    });
  }

  handleEnterKeydown(
    event: KeyboardEvent,
    isPhone: boolean,
    ctx: ComposerActionContext,
  ): boolean {
    if (event.key !== "Enter" || event.shiftKey || event.altKey) return false;

    const touchPhone = isTouchPhoneInput(isPhone);
    if (event.repeat) {
      if (!touchPhone || event.ctrlKey || event.metaKey) event.preventDefault();
      return true;
    }

    if (event.metaKey && !event.ctrlKey) {
      event.preventDefault();
      this.triggerFromKeyboard(ctx.actions.alternative, ctx);
      return true;
    }

    if (!event.ctrlKey && touchPhone) return false;
    event.preventDefault();
    this.triggerFromKeyboard(ctx.actions.primary, ctx);
    return true;
  }

  private async runEditableTextAction(
    ctx: Pick<ComposerActionContext, "tryHandleExactAppCommand">,
    action: () => Promise<void>,
  ): Promise<void> {
    if (this.executing) return;
    if (ctx.tryHandleExactAppCommand()) return;
    const seq = ++this.seq;
    this.executing = true;
    try {
      await action();
    } finally {
      if (seq === this.seq) this.executing = false;
    }
  }

  private async submit(
    targetMode: InputMode,
    ctx: ComposerActionContext,
  ): Promise<void> {
    if (ctx.mode === "draft") {
      if (!ctx.canSubmitDraft) {
        ctx.onValidationError(ctx.draftDisabledReason ?? null);
        return;
      }
      ctx.onValidationError(null);
      ctx.onFirstSendResult(await ctx.firstSend.submit());
      return;
    }
    if (!ctx.canSubmitSession || !ctx.nodeId || !ctx.session) return;
    if (targetMode === "steer") {
      if (!ctx.steerAvailability.ok) return;
      await ctx.composer.submitInput(ctx.nodeId, ctx.session.id, "steer", {
        expectedTurnId: ctx.steerAvailability.expectedTurnId,
      });
      return;
    }
    if (targetMode === "send" && ctx.isBusySession) return;
    await ctx.composer.submitInput(ctx.nodeId, ctx.session.id, targetMode);
  }

  private async continueAfterStop(ctx: ComposerActionContext): Promise<void> {
    if (
      !ctx.canContinueAfterStop ||
      !ctx.canSubmitContinue ||
      !ctx.nodeId ||
      !ctx.session
    ) {
      return;
    }
    await ctx.composer.submitContinue(ctx.nodeId, ctx.session.id);
  }

  private triggerFromKeyboard(
    descriptor: ComposerActionDescriptor | null,
    ctx: ComposerActionContext,
  ): void {
    if (!descriptor || descriptor.busy) return;
    if (descriptor.kind === "stop") {
      if (!descriptor.disabled) void this.execute("stop", ctx);
      return;
    }
    if (descriptor.disabled) {
      if (!this.executing) ctx.tryHandleExactAppCommand();
      return;
    }
    void this.execute(descriptor.kind, ctx);
  }
}
