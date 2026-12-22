<script lang="ts">
  import AlertCircle from "lucide-svelte/icons/circle-alert";
  import X from "lucide-svelte/icons/x";
  import { setContext, tick, untrack } from "svelte";
  import { SvelteSet } from "svelte/reactivity";
  import type {
    AttachmentRef,
    Capabilities,
    NodeInfo,
    Session,
    Stream,
    StreamEvent,
  } from "../../gen/client.js";
  import { withAncestorStreamId } from "../../lib/childVerdict.js";
  import {
    buildHandoffTransition,
    computeEffectiveSettingsTransition,
    extractEffectiveTurnSettings,
    matchesHandoffTarget,
    sameTurnSettingsTransition,
    type EffectiveTurnSettings,
    type TurnSettingsTransition,
  } from "../../lib/executionSettings.js";
  import {
    FeedReadingController,
    type VirtualListHandle,
  } from "../../lib/feedReadingController.js";
  import {
    buildMinimapMarks,
    type MinimapMark,
  } from "../../lib/minimap.js";
  import { formatSyncAge } from "../../lib/sessionList.js";
  import {
    setToolDetailsLoader,
    type ToolDetailsLoader,
  } from "../../lib/toolDetailsContext.js";
  import type { MessageTimeFormat } from "../../lib/deliveryPresentation.js";
  import {
    feedDisplayPrefsContext,
    visualizationToggle,
    type FeedDisplayPrefsReader,
    type VisualizationMode,
    type VisualizationToggle,
  } from "../../lib/visualization.js";
  import {
    clearSearchHighlights,
    highlightLiteralMatchesInElement,
    type SessionSearchMatch,
  } from "../../lib/sessionSearch.js";
  import {
    isTurnActiveInFeed,
    projectStreamPlan,
    projectStreamTurns,
    type XRayMessage,
    type XRayPlan,
    type XRayTurn,
  } from "../../lib/xray.js";
  import {
    makeReadingStreamKey,
    type ReadingStateStore,
    type ReadingStreamAddress,
  } from "../../stores/readingState.svelte.js";
  import VirtualList from "../ui/VirtualList.svelte";
  import FeedMinimap from "./FeedMinimap.svelte";
  import FeedPlanStrip from "./FeedPlanStrip.svelte";
  import FeedQueueSection, {
    type FeedQueueRowEntry,
    type FeedQueueView,
  } from "./FeedQueueSection.svelte";
  import StartupChecklist from "./StartupChecklist.svelte";
  import TurnCard from "./TurnCard.svelte";
  import TurnSettingsDivider from "./TurnSettingsDivider.svelte";
  import UserMessageBubble from "./UserMessageBubble.svelte";
  import type { PendingSubmission } from "../../lib/sessionSubmission.js";
  import type { StartupStep } from "../../lib/startupChecklist.js";

  type FeedRow =
    | {
        readonly kind: "turn";
        readonly id: string;
        readonly turn: XRayTurn;
        readonly turnIndex: number;
        readonly settingsTransition?: TurnSettingsTransition;
      }
    | {
        readonly kind: "handoff";
        readonly id: string;
        readonly transition: TurnSettingsTransition;
        readonly strategy: string;
      }
    | {
        readonly kind: "startup_checklist";
        readonly id: string;
        readonly steps: readonly StartupStep[];
      }
    | {
        readonly kind: "optimistic_pending";
        readonly id: string;
        readonly submission: PendingSubmission;
      }
    | FeedQueueRowEntry;

  interface Props {
    nodeId?: string | null;
    sessionId?: string | null;
    nodeEpoch?: string | null;
    loading?: boolean;
    resyncing?: boolean;
    isOffline?: boolean;
    offlineSnapshotAt?: number | null;
    serverTimeOffsetMs?: number;
    ancestorStreamIds?: ReadonlySet<string>;
    readingState?: ReadingStateStore;
    projectedTurns?: readonly XRayTurn[];
    projectedPlan?: XRayPlan | null;
    streamId: string;
    events: readonly StreamEvent[];
    handoffEvents?: readonly StreamEvent[];
    getStreamEvents?: (streamId: string) => readonly StreamEvent[];
    streams: readonly Stream[];
    sessionStatus?: Session["status"];
    queueFeed?: FeedQueueView | null;
    optimisticPending?: PendingSubmission | null;
    startupSteps?: readonly StartupStep[] | null;
    capabilities?: readonly Capabilities[];
    getNode?: (nodeId: string) => NodeInfo | undefined;
    getNodeDisplayName?: (node: NodeInfo) => string;
    hideLiveSubagentAction?: boolean;
    nested?: boolean;
    compact?: boolean;
    hidePlanStrip?: boolean;
    reserveScrollbarGutter?: boolean;
    layoutShiftPx?: number;
    isPhone?: boolean;
    defaultActionGroupExpanded?: boolean;
    visualizationMode?: VisualizationMode;
    messageTimeFormat?: MessageTimeFormat;
    searchQuery?: string;
    activeSearchMatch?: SessionSearchMatch | null;
    searchJumpSeq?: number;
    onInspectSubagent?: (streamId: string) => void;
    onOpenFileLink?: (href: string, triggerEl: HTMLElement | null) => void;
    onPreviewAttachment?: (att: AttachmentRef, triggerEl: HTMLElement | null) => void;
    onForkMessage?: (message: XRayMessage, triggerEl: HTMLElement | null) => void;
    onScrollbarWidthChange?: (width: number) => void;
    toolDetailsLoader?: ToolDetailsLoader;
  }

  let {
    nodeId = null,
    sessionId = null,
    nodeEpoch = null,
    loading = false,
    resyncing = false,
    isOffline = false,
    offlineSnapshotAt = null,
    serverTimeOffsetMs = 0,
    ancestorStreamIds,
    readingState,
    projectedTurns,
    projectedPlan,
    streamId,
    events,
    handoffEvents: indexedHandoffEvents,
    getStreamEvents,
    streams,
    sessionStatus,
    queueFeed = null,
    optimisticPending = null,
    startupSteps = null,
    capabilities,
    getNode,
    getNodeDisplayName,
    hideLiveSubagentAction = false,
    nested = false,
    compact = false,
    hidePlanStrip = false,
    reserveScrollbarGutter = false,
    layoutShiftPx = 0,
    isPhone = false,
    defaultActionGroupExpanded = false,
    visualizationMode = "auto",
    messageTimeFormat = "relative",
    searchQuery = "",
    activeSearchMatch = null,
    searchJumpSeq = 0,
    onInspectSubagent,
    onOpenFileLink,
    onPreviewAttachment,
    onForkMessage,
    onScrollbarWidthChange,
    toolDetailsLoader,
  }: Props = $props();

  let wrapperEl = $state<HTMLDivElement | null>(null);
  let scrollEl = $state<HTMLDivElement | null>(null);
  let virtualList = $state<VirtualListHandle | null>(null);
  let restoreNotice = $state<string | null>(null);
  let visibleRowsVersion = $state(0);
  let pendingCenterJumpSeq: number | null = null;
  let minimapGutterWidth = $state(0);
  let minimapAvailableHeight = $state(0);
  let planReturnScrollTop = $state<number | null>(null);
  let planJumpTurnId = $state<string | null>(null);
  const inViewTurnIds = new SvelteSet<string>();
  let minimapJumpToken = 0;
  let planJumpToken = 0;

  const controller = new FeedReadingController((notice) => {
    restoreNotice = notice;
  });

  const isRootStream = $derived.by(() => {
    if (nested || !streamId) return false;
    return streams.find((s) => s.id === streamId)?.role === "root";
  });

  const effectiveAncestorStreamIds = $derived(
    withAncestorStreamId(ancestorStreamIds, streamId),
  );

  const rootPlan = $derived<XRayPlan | null>(
    projectedPlan !== undefined
      ? projectedPlan
      : !nested && isRootStream && streamId
        ? projectStreamPlan(events, streamId, {
            ...(sessionId ? { sessionId } : {}),
          })
        : null,
  );

  const offlineAgeLabel = $derived(
    offlineSnapshotAt !== null ? formatSyncAge(offlineSnapshotAt) : null,
  );

  let turns = $derived<readonly XRayTurn[]>(
    projectedTurns ??
      (streamId
        ? projectStreamTurns(events, streamId, {
            ...(sessionId ? { sessionId } : {}),
          })
        : []),
  );
  let streamKey = $derived<string | null>(
    nodeId && sessionId && streamId
      ? makeReadingStreamKey({ nodeId, sessionId, streamId })
      : null,
  );
  // Derive address object only from the primitive streamKey so metadata, status,
  // or archive updates for the same stream keep object identity stable.
  let streamAddress = $derived<ReadingStreamAddress | null>(
    streamKey
      ? untrack(() =>
          nodeId && sessionId ? { nodeId, sessionId, streamId } : null,
        )
      : null,
  );

  const initialPinnedToBottom = untrack(() => {
    if (nested || !readingState || !streamAddress) return true;
    const saved = readingState.getSnapshot(streamAddress);
    return saved ? saved.followBottom : true;
  });

  let prevTurnRowsById: Record<
    string,
    Extract<FeedRow, { kind: "turn" }>
  > = Object.create(null);

  function classifyTurnForTransition(
    turn: XRayTurn,
  ): "unexecuted" | "uncertain" | "executed" {
    const primaryDelivery = turn.deliveryAttemptId
      ? turn.userMessages.find((m) => m.deliveryAttemptId === turn.deliveryAttemptId)?.delivery
      : turn.userMessages[0]?.delivery;
    const outcome = primaryDelivery?.outcome;
    if (
      turn.status === "uncertain" ||
      turn.deliveryState === "uncertain" ||
      outcome === "uncertain"
    ) {
      return "uncertain";
    }
    const hasStartedOrCompletedTurn =
      turn.status === "started" ||
      turn.status === "completed" ||
      turn.status === "interrupted";
    if (
      !hasStartedOrCompletedTurn &&
      (turn.deliveryState === "not_sent" ||
        outcome === "not_sent" ||
        outcome === "rejected")
    ) {
      return "unexecuted";
    }
    return "executed";
  }

  const feedRows = $derived.by<FeedRow[]>(() => {
    const rootHandoffEvents = isRootStream
      ? (indexedHandoffEvents ?? events).filter(
          (ev): ev is StreamEvent & { payload: Extract<StreamEvent["payload"], { kind: "handoff" }> } =>
            ev.streamId === streamId && ev.payload.kind === "handoff",
        )
      : [];

    const nextById: Record<
      string,
      Extract<FeedRow, { kind: "turn" }>
    > = Object.create(null);
    const rows: FeedRow[] = [];

    let hi = 0;
    let lastHandoff: TurnSettingsTransition | undefined;
    let lastExecutedSettings: EffectiveTurnSettings | undefined;
    for (let turnIndex = 0; turnIndex < turns.length; turnIndex += 1) {
      const turn = turns[turnIndex];
      const turnSeq = turn.firstSeq ?? Number.MAX_SAFE_INTEGER;
      while (hi < rootHandoffEvents.length && rootHandoffEvents[hi].seq < turnSeq) {
        const hev = rootHandoffEvents[hi];
        const handoffTransition = buildHandoffTransition(
          hev.payload,
          lastHandoff ? undefined : lastExecutedSettings,
        );
        rows.push({
          kind: "handoff",
          id: `handoff:${hev.seq}`,
          transition: handoffTransition,
          strategy: hev.payload.strategy,
        });
        lastHandoff = handoffTransition;
        hi += 1;
      }

      let transition: TurnSettingsTransition | undefined;
      if (isRootStream) {
        const turnKind = classifyTurnForTransition(turn);
        if (turnKind === "executed") {
          const turnEffective = extractEffectiveTurnSettings(turn.runtimeSettings);
          if (lastHandoff) {
            if (!matchesHandoffTarget(lastHandoff.to, turnEffective)) {
              transition = computeEffectiveSettingsTransition(lastHandoff.to, turnEffective);
            }
            lastHandoff = undefined;
          } else if (lastExecutedSettings) {
            transition = computeEffectiveSettingsTransition(lastExecutedSettings, turnEffective);
          }
          lastExecutedSettings = turnEffective;
        } else if (turnKind === "uncertain") {
          lastHandoff = undefined;
          lastExecutedSettings = undefined;
        }
        // "unexecuted" (proven not_sent / rejected before start) neither renders a divider
        // nor clobbers lastExecutedSettings / lastHandoff for the next real turn.
      }

      const prev = prevTurnRowsById[turn.id];
      const row: Extract<FeedRow, { kind: "turn" }> =
        prev &&
        prev.turn === turn &&
        prev.turnIndex === turnIndex &&
        sameTurnSettingsTransition(prev.settingsTransition, transition)
          ? prev
          : {
              kind: "turn",
              id: turn.id,
              turn,
              turnIndex,
              settingsTransition: transition,
            };
      nextById[turn.id] = row;
      rows.push(row);
    }

    let tailHandoffPrev = lastHandoff ? undefined : lastExecutedSettings;
    while (hi < rootHandoffEvents.length) {
      const hev = rootHandoffEvents[hi];
      rows.push({
        kind: "handoff",
        id: `handoff:${hev.seq}`,
        transition: buildHandoffTransition(hev.payload, tailHandoffPrev),
        strategy: hev.payload.strategy,
      });
      tailHandoffPrev = undefined;
      hi += 1;
    }

    prevTurnRowsById = nextById;
    if (!nested && startupSteps && startupSteps.length > 0) {
      rows.push({
        kind: "startup_checklist",
        id: "startup-checklist",
        steps: startupSteps,
      });
    }
    if (
      !nested &&
      optimisticPending &&
      optimisticPending.mode !== "queue" &&
      !turns.some((t) =>
        t.segments.some(
          (s) =>
            s.kind === "user_message" &&
            s.message.commandId === optimisticPending.commandId,
        ),
      )
    ) {
      rows.push({
        kind: "optimistic_pending",
        id: `optimistic:${optimisticPending.commandId}`,
        submission: optimisticPending,
      });
    }
    if (!nested && queueFeed) {
      rows.push(...queueFeed.rows);
    }
    return rows;
  });

  function resolveAttachmentUrl(att: AttachmentRef): string | null {
    if (!nodeId || !sessionId || !att.id || isOffline) return null;
    return `/api/nodes/${encodeURIComponent(nodeId)}/sessions/${encodeURIComponent(sessionId)}/uploads/${encodeURIComponent(att.id)}/content`;
  }

  function isTurnActive(turn: XRayTurn, index: number): boolean {
    return isTurnActiveInFeed(turn, index === turns.length - 1, sessionStatus);
  }

  function estimateRowSize(index: number): number {
    const row = feedRows[index];
    if (!row || row.kind === "turn") return 140;
    if (row.kind === "handoff") return 44;
    if (row.kind === "startup_checklist") return 112;
    if (row.kind === "optimistic_pending") return 72;
    if (row.kind === "queue_header") return 34;
    if (row.kind === "queue_resume") return 56;
    if (row.kind === "queue_notices") return 120;
    return 60;
  }

  // Keep restoration controller in sync with feed data, loading state, and DOM handles.
  $effect(() => {
    if (nested) return;
    const nextContext = {
      turns,
      loading,
      resyncing,
      nodeEpoch,
      scrollEl,
      virtualList,
    };
    untrack(() => {
      controller.updateContext(nextContext);
    });
  });

  // Register pre-navigation capture and start restoration only when the primitive
  // streamKey changes, never on same-address metadata/status/archive updates.
  $effect(() => {
    if (nested || !readingState || !streamKey) return;
    const store = readingState;
    const addr = untrack(() => streamAddress);
    if (!addr) return;

    const saved = untrack(() => store.getSnapshot(addr));
    untrack(() => {
      controller.startForStream(saved);
    });

    const unregister = untrack(() =>
      store.registerCapture(() => {
        controller.captureSnapshot(store, addr);
      }, addr),
    );

    return () => {
      minimapJumpToken += 1;
      planJumpToken += 1;
      unregister();
      controller.teardownStream();
    };
  });

  let prevMinimapMarks: readonly MinimapMark[] = [];
  const minimapMarks = $derived.by<readonly MinimapMark[]>(() => {
    if (nested) {
      prevMinimapMarks = [];
      return prevMinimapMarks;
    }
    const next = buildMinimapMarks(turns);
    if (
      next.length === prevMinimapMarks.length &&
      next.every((m, idx) => {
        const p = prevMinimapMarks[idx];
        return (
          p !== undefined &&
          p.turnId === m.turnId &&
          p.turnIndex === m.turnIndex &&
          p.question === m.question &&
          p.answer === m.answer
        );
      })
    ) {
      return prevMinimapMarks;
    }
    prevMinimapMarks = next;
    return next;
  });

  function syncMinimapGeometry(): void {
    const wrap = wrapperEl;
    const scroller = scrollEl;
    if (!wrap || !scroller) {
      minimapGutterWidth = 0;
      minimapAvailableHeight = 0;
      return;
    }
    const wrapRect = wrap.getBoundingClientRect();
    minimapAvailableHeight = scroller.clientHeight || wrapRect.height;
    const colEl = scroller.querySelector<HTMLElement>(".zavod-column-shell");
    if (colEl) {
      const colRect = colEl.getBoundingClientRect();
      if (colRect.width > 0 && wrapRect.width > 0) {
        minimapGutterWidth = Math.max(0, colRect.left - wrapRect.left);
        return;
      }
    }
    const scrollerWidth = scroller.clientWidth || wrapRect.width;
    if (scrollerWidth > 0) {
      const colWidth = Math.max(0, scrollerWidth - 48);
      minimapGutterWidth = Math.max(0, (scrollerWidth - colWidth) / 2);
    } else {
      minimapGutterWidth = 0;
    }
  }

  function syncInViewTurns(): void {
    const scroller = scrollEl;
    if (!scroller || nested) return;
    const viewRect = scroller.getBoundingClientRect();
    const next: string[] = [];
    const nodes = scroller.querySelectorAll<HTMLElement>("[data-turn-id]");
    for (const node of nodes) {
      const id = node.dataset.turnId;
      if (!id) continue;
      const rect = node.getBoundingClientRect();
      if (rect.height <= 0) continue;
      if (rect.bottom > viewRect.top + 4 && rect.top < viewRect.bottom - 4) {
        next.push(id);
      }
    }
    if (
      next.length !== inViewTurnIds.size ||
      next.some((id) => !inViewTurnIds.has(id))
    ) {
      inViewTurnIds.clear();
      for (const id of next) {
        inViewTurnIds.add(id);
      }
    }
  }

  let openingPreview = $state<HTMLElement | null>(null);

  // Inline subagent replies share the outer feed's scroll container and display prefs.
  if (!untrack(() => nested)) {
    setContext<VisualizationToggle>(visualizationToggle, handleVisualizationToggle);
    setContext<FeedDisplayPrefsReader>(feedDisplayPrefsContext, {
      getVisualizationMode: () => visualizationMode,
      getMessageTimeFormat: () => messageTimeFormat,
    });
  }
  const initialToolDetailsLoader = untrack(() => toolDetailsLoader);
  if (initialToolDetailsLoader) {
    setToolDetailsLoader(initialToolDetailsLoader);
  }

  async function handleVisualizationToggle(viewport: HTMLElement, opening: boolean, focusBottom?: number) {
    const list = virtualList;
    const el = scrollEl;
    if (!el || !list) return;
    controller.cancel({ captureAnchor: false });
    // Tab can scroll past the clipped preview before the frame reports focus.
    if (!opening || focusBottom !== undefined) {
      const delta = (viewport.closest("dialog") ?? viewport).getBoundingClientRect().top - el.getBoundingClientRect().top;
      if (delta < 0) list.setProgrammaticScrollTop(el.scrollTop + delta);
    }
    if (!opening) {
      openingPreview = null;
      return;
    }

    // Pause automatic following while the row grows, even if it initially fits.
    openingPreview = viewport;
    list.setPinnedToBottom(false);
    await tick();
    const animations = viewport.getAnimations?.() ?? [];
    await Promise.allSettled(animations.map((animation) => animation.finished));
    if (openingPreview !== viewport) return;
    openingPreview = null;
    if (focusBottom !== undefined && viewport.isConnected && viewport.contains(document.activeElement)) {
      const delta = viewport.getBoundingClientRect().top + focusBottom - el.getBoundingClientRect().bottom;
      if (delta > 0) list.setProgrammaticScrollTop(el.scrollTop + delta + 64);
    }
  }

  function handleMinimapJump(mark: Pick<MinimapMark, "turnId">): void {
    const vl = virtualList;
    if (!vl) return;
    const rowIndex = feedRows.findIndex(
      (row) => row.kind === "turn" && row.turn.id === mark.turnId,
    );
    if (rowIndex < 0) return;
    const jumpToken = ++minimapJumpToken;
    planJumpToken += 1;
    controller.cancel({ captureAnchor: false });
    scrollEl?.focus({ preventScroll: true });
    const escapedId =
      typeof CSS !== "undefined" && typeof CSS.escape === "function"
        ? CSS.escape(mark.turnId)
        : mark.turnId.replace(/["\\]/g, "\\$&");
    const selector = `[data-turn-id="${escapedId}"]`;
    const finalizeJump = (): void => {
      void tick().then(() => {
        if (jumpToken !== minimapJumpToken || !scrollEl || !scrollEl.isConnected) {
          return;
        }
        syncInViewTurns();
        controller.onUserScroll();
      });
    };
    if (typeof vl.smoothScrollToIndex === "function") {
      vl.smoothScrollToIndex(rowIndex, {
        align: "start",
        targetSelector: selector,
        onDone: finalizeJump,
      });
    } else {
      vl.scrollToIndex(rowIndex, { align: "start" });
      finalizeJump();
    }
  }

  function handleMinimapWheel(event: WheelEvent): void {
    const scroller = scrollEl;
    if (!scroller) return;
    if (event.deltaY !== 0) {
      scroller.scrollTop += event.deltaY;
    }
  }

  function prefersReducedMotion(): boolean {
    if (typeof window === "undefined" || typeof window.matchMedia !== "function") {
      return false;
    }
    return window.matchMedia("(prefers-reduced-motion: reduce)").matches;
  }

  function escapeCssValue(value: string): string {
    return typeof CSS !== "undefined" && typeof CSS.escape === "function"
      ? CSS.escape(value)
      : value.replace(/["\\]/g, "\\$&");
  }

  // Clear plan jump return state whenever the active session or stream changes.
  $effect(() => {
    void streamKey;
    void streamId;
    planJumpToken += 1;
    planReturnScrollTop = null;
    planJumpTurnId = null;
    return () => {
      planJumpToken += 1;
    };
  });

  export function jumpToTurn(turnId: string): boolean {
    // A cross-session jump can arrive before restoration starts. Wait for
    // the new list's first visible rows, then use the same explicit jump as
    // the minimap, which cancels restoration and tracks the chosen anchor.
    if (nested || !turnId || loading || resyncing || !visibleRowsVersion ||
        !virtualList || !scrollEl?.isConnected) return false;
    const row = feedRows.find(
      (entry) => entry.kind === "turn" && (entry.turn.turnId === turnId || entry.turn.id === turnId),
    );
    if (row?.kind !== "turn") return false;
    planJumpTurnId = row.turn.id;
    handleMinimapJump({ turnId: row.turn.id });
    return true;
  }

  export function jumpToPlanEntry(entryId: string, stepTitle: string): void {
    const vl = virtualList;
    if (nested || !vl || feedRows.length === 0) return;

    let targetTurn: XRayTurn | null = null;
    let targetGroupId: string | null = null;
    let targetToolId: string | null = null;

    // 1. Prefer the latest turn containing a tool call with the exact entryId.
    if (entryId) {
      for (let i = turns.length - 1; i >= 0 && !targetTurn; i -= 1) {
        const turn = turns[i]!;
        for (const seg of turn.segments) {
          if (seg.kind !== "action_group") continue;
          const matchedTool = seg.actions.find(
            (act) => act.kind === "tool_call" && act.id === entryId,
          );
          if (matchedTool) {
            targetTurn = turn;
            targetGroupId = seg.id;
            targetToolId = matchedTool.id;
            break;
          }
        }
      }
    }

    // 2. Locate the latest turn containing a matching plan update event (or any plan update).
    if (!targetTurn) {
      const normalizedTitle = stepTitle.trim().toLowerCase();
      let matchedPlanTurnId: string | null = null;
      let fallbackPlanTurnId: string | null = rootPlan?.turnId ?? null;
      for (let i = events.length - 1; i >= 0; i -= 1) {
        const ev = events[i]!;
        if (ev.streamId !== streamId) continue;
        if (sessionId && ev.sessionId !== sessionId) continue;
        if (ev.payload.kind !== "plan") continue;
        const evTurnId = ev.turnId?.trim() || null;
        if (!fallbackPlanTurnId && evTurnId) {
          fallbackPlanTurnId = evTurnId;
        }
        const hasMatch =
          (entryId && ev.payload.toolCallId === entryId) ||
          ev.payload.entries.some(
            (e) =>
              (entryId && (e.stepId === entryId || e.toolCallId === entryId)) ||
              (normalizedTitle && e.text.trim().toLowerCase() === normalizedTitle),
          );
        if (hasMatch && evTurnId) {
          matchedPlanTurnId = evTurnId;
          break;
        }
      }
      const chosenTurnId = matchedPlanTurnId ?? fallbackPlanTurnId;
      if (chosenTurnId) {
        targetTurn =
          turns.find((t) => t.turnId === chosenTurnId || t.id === chosenTurnId) ?? null;
      }
    }

    // 3. Fallback: latest turn mentioning the step title in actions/messages.
    if (!targetTurn && stepTitle.trim()) {
      const needle = stepTitle.trim().toLowerCase();
      for (let i = turns.length - 1; i >= 0; i -= 1) {
        const turn = turns[i]!;
        const matchesAction = turn.actions.some(
          (a) =>
            a.kind === "tool_call" &&
            ((a.summary && a.summary.toLowerCase().includes(needle)) ||
              (a.output && a.output.toLowerCase().includes(needle))),
        );
        const matchesMsg =
          turn.assistantMessages.some((m) => m.text.toLowerCase().includes(needle)) ||
          turn.userMessages.some((m) => m.text.toLowerCase().includes(needle));
        if (matchesAction || matchesMsg) {
          targetTurn = turn;
          break;
        }
      }
    }

    // 4. Ultimate fallback: latest turn in stream.
    if (!targetTurn && turns.length > 0) {
      targetTurn = turns[turns.length - 1]!;
    }
    if (!targetTurn) return;

    const rowIndex = feedRows.findIndex(
      (row) => row.kind === "turn" && row.turn.id === targetTurn!.id,
    );
    if (rowIndex < 0) return;

    const jumpToken = ++planJumpToken;

    // Preserve the original reading position across chained plan jumps.
    if (planReturnScrollTop === null && scrollEl) {
      planReturnScrollTop = scrollEl.scrollTop;
    }

    // Force-unfold the target turn if Mode B folded its prior work.
    planJumpTurnId = targetTurn.id;

    // Expand collapsed action group if relevant so the target step/tool is visible.
    if (readingState && streamAddress) {
      const groupToExpand =
        targetGroupId ??
        (() => {
          for (let i = targetTurn!.segments.length - 1; i >= 0; i -= 1) {
            const seg = targetTurn!.segments[i]!;
            if (seg.kind === "action_group") return seg.id;
          }
          return null;
        })();
      if (
        groupToExpand &&
        !readingState.isGroupExpanded(
          streamAddress,
          groupToExpand,
          defaultActionGroupExpanded,
        )
      ) {
        readingState.setGroupExpanded(streamAddress, groupToExpand, true);
      }
    }

    controller.cancel({ captureAnchor: false });
    vl.setPinnedToBottom(false);

    const turnSelector = `[data-turn-id="${escapeCssValue(targetTurn.id)}"]`;
    const targetSelector = targetToolId
      ? `[data-tool-call-id="${escapeCssValue(targetToolId)}"]`
      : turnSelector;

    const finishJump = (): void => {
      void tick().then(() => {
        if (jumpToken !== planJumpToken || !scrollEl || !scrollEl.isConnected) {
          return;
        }
        syncInViewTurns();
        controller.onUserScroll();
        if (prefersReducedMotion()) return;
        const el =
          scrollEl.querySelector<HTMLElement>(targetSelector) ??
          scrollEl.querySelector<HTMLElement>(turnSelector);
        if (el && typeof el.animate === "function") {
          el.animate(
            [{ backgroundColor: "#587c674d" }, { backgroundColor: "transparent" }],
            { duration: 900, easing: "ease-out" },
          );
        }
      });
    };

    void tick().then(() => {
      if (
        jumpToken !== planJumpToken ||
        !scrollEl ||
        !scrollEl.isConnected ||
        virtualList !== vl
      ) {
        return;
      }
      if (typeof vl.smoothScrollToIndex === "function") {
        vl.smoothScrollToIndex(rowIndex, {
          align: "start",
          targetSelector,
          onDone: finishJump,
        });
      } else {
        vl.scrollToIndex(rowIndex, { align: "start" });
        finishJump();
      }
    });
  }

  function handlePlanReturn(): void {
    const savedTop = planReturnScrollTop;
    planReturnScrollTop = null;
    planJumpTurnId = null;
    if (savedTop === null || !scrollEl) return;
    const jumpToken = ++planJumpToken;
    controller.cancel({ captureAnchor: false });
    const finalizeReturn = (): void => {
      void tick().then(() => {
        if (jumpToken !== planJumpToken || !scrollEl || !scrollEl.isConnected) {
          return;
        }
        syncInViewTurns();
        controller.onUserScroll();
      });
    };
    const vl = virtualList;
    if (vl && typeof vl.smoothScrollToTop === "function") {
      vl.smoothScrollToTop(savedTop, { onDone: finalizeReturn });
    } else if (vl && typeof vl.setProgrammaticScrollTop === "function") {
      vl.setProgrammaticScrollTop(savedTop);
      finalizeReturn();
    } else {
      scrollEl.scrollTop = savedTop;
      finalizeReturn();
    }
  }

  // Track minimap gutter geometry and in-view turns across scroll and layout resizes.
  $effect(() => {
    const wrap = wrapperEl;
    const scroller = scrollEl;
    if (nested || !wrap || !scroller) return;
    untrack(() => {
      syncMinimapGeometry();
      syncInViewTurns();
    });
    const onScroll = (): void => {
      syncInViewTurns();
    };
    const onTransitionEnd = (event: TransitionEvent): void => {
      if (event.propertyName === "padding-right") {
        syncMinimapGeometry();
      }
    };
    scroller.addEventListener("scroll", onScroll, { passive: true });
    scroller.addEventListener("transitionend", onTransitionEnd);
    let ro: ResizeObserver | null = null;
    if (typeof ResizeObserver !== "undefined") {
      ro = new ResizeObserver(() => {
        syncMinimapGeometry();
        syncInViewTurns();
      });
      ro.observe(wrap);
      ro.observe(scroller);
      const colEl = scroller.querySelector<HTMLElement>(".zavod-column-shell");
      if (colEl) ro.observe(colEl);
    }
    return () => {
      scroller.removeEventListener("scroll", onScroll);
      scroller.removeEventListener("transitionend", onTransitionEnd);
      ro?.disconnect();
    };
  });

  $effect(() => {
    void layoutShiftPx;
    if (nested || !wrapperEl || !scrollEl) return;
    untrack(() => {
      syncMinimapGeometry();
    });
  });

  $effect(() => {
    void turns.length;
    void visibleRowsVersion;
    if (nested || !scrollEl) return;
    untrack(() => {
      syncInViewTurns();
    });
  });

  // Track live selection, focus, user scroll cancellation, and viewport resizes.
  $effect(() => {
    const container = scrollEl;
    if (nested || !container) return;
    const detachTracker = controller.tracker.attach(container, {
      isRestoring: () => controller.isRestoring(),
      onUserScrollIntent: () => controller.cancel(),
    });
    const handleWindowResize = (): void => {
      controller.onLayoutChange();
    };
    window.addEventListener("resize", handleWindowResize);
    return () => {
      detachTracker();
      window.removeEventListener("resize", handleWindowResize);
    };
  });

  // Measure classic scrollbar width for the center column alignment.
  $effect(() => {
    if (nested || !wrapperEl || !onScrollbarWidthChange) return;
    const el = scrollEl ?? wrapperEl.querySelector<HTMLElement>(".overflow-y-auto");
    if (!el) {
      onScrollbarWidthChange(0);
      return;
    }

    const report = () => {
      if (el.offsetWidth <= 0) return;
      const sb = Math.max(0, Math.round(el.offsetWidth - el.clientWidth));
      onScrollbarWidthChange(sb);
    };
    report();

    if (typeof ResizeObserver === "undefined") {
      return;
    }

    const ro = new ResizeObserver(report);
    ro.observe(el);
    return () => {
      ro.disconnect();
    };
  });

  // Expand hidden groups/tools and scroll the virtualized feed to the active search match.
  $effect(() => {
    const query = searchQuery;
    const activeMatch = activeSearchMatch;
    const seq = searchJumpSeq;
    const list = virtualList;
    const addr = streamAddress;
    if (nested || !query || !activeMatch) {
      pendingCenterJumpSeq = null;
      return;
    }
    untrack(() => {
      if (readingState && addr) {
        if (
          activeMatch.groupId &&
          !readingState.isGroupExpanded(
            addr,
            activeMatch.groupId,
            defaultActionGroupExpanded,
          )
        ) {
          readingState.setGroupExpanded(addr, activeMatch.groupId, true);
        }
        if (
          activeMatch.toolId &&
          activeMatch.area === "tool_output" &&
          !readingState.isToolExpanded(addr, activeMatch.toolId, "more")
        ) {
          readingState.toggleTool(addr, activeMatch.toolId, "more");
        }
      }
      pendingCenterJumpSeq = seq;
      controller.cancel();
      list?.setPinnedToBottom(false);
      list?.scrollToIndex(activeMatch.turnIndex, { align: "center" });
    });
  });

  // Apply safe text-node highlights whenever search state, turns, disclosures, or
  // mounted virtualized rows change, and center the active <mark> once mounted.
  $effect(() => {
    const query = searchQuery;
    const activeMatch = activeSearchMatch;
    const seq = searchJumpSeq;
    const container = scrollEl;
    const addr = streamAddress;
    const disclosures = readingState && addr ? readingState.getDisclosures(addr) : null;
    void seq;
    void turns;
    void visibleRowsVersion;
    void disclosures;
    if (nested || !container) return;

    if (!query) {
      clearSearchHighlights(container);
      return;
    }

    let cancelled = false;
    let rafId: number | null = null;

    const applyHighlights = (): boolean => {
      if (cancelled || !container.isConnected) return false;
      clearSearchHighlights(container);
      let activeMark: HTMLElement | null = null;
      const segments = container.querySelectorAll<HTMLElement>("[data-segment-id]");
      for (const segEl of segments) {
        const segId = segEl.dataset.segmentId ?? "";
        const turnEl = segEl.closest<HTMLElement>("[data-turn-id]");
        const turnId = turnEl?.dataset.turnId ?? "";
        const isActiveSeg = Boolean(
          activeMatch &&
            activeMatch.turnId === turnId &&
            activeMatch.segmentId === segId,
        );
        const found = highlightLiteralMatchesInElement(
          segEl,
          query,
          isActiveSeg ? activeMatch!.occurrenceInSegment : null,
        );
        if (found) activeMark = found;
      }
      if (activeMark && pendingCenterJumpSeq === seq) {
        pendingCenterJumpSeq = null;
        activeMark.scrollIntoView?.({ block: "center" });
        return true;
      }
      return Boolean(activeMark);
    };

    void tick().then(() => {
      const foundActive = applyHighlights();
      if (
        !cancelled &&
        !foundActive &&
        pendingCenterJumpSeq === seq &&
        typeof requestAnimationFrame === "function"
      ) {
        rafId = requestAnimationFrame(() => {
          rafId = null;
          applyHighlights();
        });
      }
    });

    return () => {
      cancelled = true;
      if (rafId !== null && typeof cancelAnimationFrame === "function") {
        cancelAnimationFrame(rafId);
      }
      clearSearchHighlights(container);
    };
  });
</script>

{#if feedRows.length === 0}
  {#if !loading}
    <div class="zavod-column-track py-8">
      <div class="zavod-column-shell text-center text-xs text-text-muted">
        В этом потоке пока нет событий.
      </div>
    </div>
  {/if}
{:else if nested}
  <div class="isolate space-y-1">
    {#each turns as turn, index (turn.id)}
      <TurnCard
        {turn}
        {streams}
        allEvents={events}
        {getStreamEvents}
        isFirstTurn={index === 0}
        isActiveTurn={isTurnActive(turn, index)}
        {isOffline}
        serverTimeOffsetMs={serverTimeOffsetMs}
        ancestorStreamIds={effectiveAncestorStreamIds}
        {readingState}
        {streamAddress}
        {defaultActionGroupExpanded}
        {capabilities}
        {getNode}
        {getNodeDisplayName}
        {hideLiveSubagentAction}
        {onInspectSubagent}
        {onOpenFileLink}
      />
    {/each}
  </div>
{:else}
  <div bind:this={wrapperEl} class="relative flex h-full flex-col" data-testid="stream-feed">
    {#if offlineSnapshotAt !== null}
      <div class="zavod-column-track shrink-0 pt-2">
        <div
          role="status"
          data-testid="offline-snapshot-banner"
          class="zavod-column-shell flex items-center gap-2 rounded-lg border border-status-warning-border bg-status-warning-soft px-3 py-1.5 text-[0.8125rem] leading-[1.125rem] text-status-warning-text"
        >
          <AlertCircle class="h-3.5 w-3.5 shrink-0" />
          <span>
            Показан локальный снимок истории только для чтения{offlineAgeLabel
              ? ` (сохранён ${offlineAgeLabel})`
              : ""}. Запись, живые индикаторы и доступ к файлам отключены до восстановления связи.
          </span>
        </div>
      </div>
    {/if}

    {#if restoreNotice}
      <div class="zavod-column-track shrink-0 pt-2">
        <div
          role="status"
          data-testid="reading-restore-notice"
          class="zavod-column-shell flex items-center justify-between gap-2 rounded-md border border-status-warning/30 bg-status-warning-soft px-3 py-1.5 text-xs text-status-warning"
        >
          <span class="inline-flex items-center gap-1.5">
            <AlertCircle class="h-3.5 w-3.5 shrink-0" />
            <span>{restoreNotice}</span>
          </span>
          <button
            type="button"
            aria-label="Скрыть уведомление"
            onclick={() => (restoreNotice = null)}
            class="rounded p-0.5 text-status-warning/80 hover:bg-status-warning/15 hover:text-status-warning cursor-pointer"
          >
            <X class="h-3.5 w-3.5" />
          </button>
        </div>
      </div>
    {/if}

    <div class="relative min-h-0 flex-1">
      {#if minimapMarks.length > 0}
        <FeedMinimap
          marks={minimapMarks}
          {inViewTurnIds}
          gutterWidth={minimapGutterWidth}
          availableHeight={minimapAvailableHeight}
          onJump={handleMinimapJump}
          onWheelForward={handleMinimapWheel}
        />
      {/if}
      <!-- Keep the initial gap on the content so sticky headers sit flush with the scrollport. -->
      <VirtualList
        bind:this={virtualList}
        items={feedRows}
        estimateSize={estimateRowSize}
        getItemKey={(item) => item.id}
        overscan={5}
        followBottom={!openingPreview}
        {initialPinnedToBottom}
        {isPhone}
        onPinnedChange={(pinned) => controller.onPinnedChange(pinned)}
        onScrollElementChange={(el) => (scrollEl = el)}
        onVisibleItemsChange={() => {
          visibleRowsVersion += 1;
        }}
        onLayoutChange={() => controller.onLayoutChange()}
        onUserScroll={() => {
          minimapJumpToken += 1;
          planJumpToken += 1;
          controller.onUserScroll();
        }}
        class="zavod-feed-scroll h-full {compact
          ? 'pb-4 px-[0.9375rem]'
          : 'zavod-feed-column-track pb-[1.125rem]'} {reserveScrollbarGutter
          ? '[scrollbar-gutter:stable]'
          : ''}"
        contentClass={compact ? "mt-2.5 w-full min-w-0" : "mt-[1.25rem] zavod-column-shell pr-[1px]"}
      >
        {#snippet row(entry)}
          {#if entry.kind === "turn"}
            <div>
              {#if entry.settingsTransition}
                <TurnSettingsDivider transition={entry.settingsTransition} {capabilities} />
              {/if}
              <TurnCard
                turn={entry.turn}
                {streams}
                allEvents={events}
                {getStreamEvents}
                isFirstTurn={entry.turnIndex === 0}
                isActiveTurn={isTurnActive(entry.turn, entry.turnIndex)}
                hideWaitingPlaceholder={Boolean(!nested && startupSteps && startupSteps.length > 0 && entry.turnIndex === 0)}
                {isOffline}
                serverTimeOffsetMs={serverTimeOffsetMs}
                ancestorStreamIds={effectiveAncestorStreamIds}
                {readingState}
                {streamAddress}
                {defaultActionGroupExpanded}
                {compact}
                {capabilities}
                {getNode}
                {getNodeDisplayName}
                {hideLiveSubagentAction}
                forceUnfold={activeSearchMatch?.turnId === entry.turn.id ||
                  planJumpTurnId === entry.turn.id}
                onFoldToggle={() => {
                  if (planJumpTurnId === entry.turn.id) {
                    planJumpTurnId = null;
                  }
                }}
                {onInspectSubagent}
                {onOpenFileLink}
                {resolveAttachmentUrl}
                {onPreviewAttachment}
                {onForkMessage}
              />
            </div>
          {:else if entry.kind === "handoff"}
            <TurnSettingsDivider
              transition={entry.transition}
              {capabilities}
              handoffStrategy={entry.strategy}
            />
          {:else if entry.kind === "startup_checklist"}
            <div class="pb-2">
              <StartupChecklist steps={entry.steps} />
            </div>
          {:else if entry.kind === "optimistic_pending"}
            <div class="pt-[0.75rem] pb-[0.75rem]">
              <UserMessageBubble
                segmentId={entry.id}
                message={{
                  id: entry.submission.commandId,
                  seq: 0,
                  role: "user",
                  createdAt: "",
                  commandId: entry.submission.commandId,
                  text: entry.submission.text,
                  attachments: [...entry.submission.attachments],
                  deliveryState: "dispatching",
                  inputMode: entry.submission.mode,
                  streaming: false,
                }}
                {resolveAttachmentUrl}
                {onPreviewAttachment}
              />
            </div>
          {:else if queueFeed}
            <FeedQueueSection row={entry} feed={queueFeed} />
          {/if}
        {/snippet}
      </VirtualList>

      {#if planReturnScrollTop !== null}
        <button
          type="button"
          data-testid="plan-return-pill"
          onclick={handlePlanReturn}
          class="zavod-plan-return-pill"
        >
          ↩ К месту чтения
        </button>
      {/if}
    </div>

    {#if !hidePlanStrip && rootPlan && rootPlan.entries.length > 0}
      <FeedPlanStrip plan={rootPlan} {isOffline} />
    {/if}
  </div>
{/if}

<style>
  :global([data-testid="stream-feed"] mark[data-zavod-search-mark]) {
    background: #39443b;
    color: #f4f6f3;
    border-radius: 2px;
    padding: 0 2px;
  }

  :global([data-testid="stream-feed"] mark[data-zavod-search-active="true"]) {
    background: #87deb3;
    color: #101512;
    border-radius: 2px;
    padding: 0 2px;
  }

  /* Shift the jump-to-bottom control into the left margin while a right-aligned turn settings panel is open. */
  [data-testid="stream-feed"]
    :global(
      .zavod-feed-scroll:has(.zavod-msg-meta [data-settings-toggle="true"][aria-expanded="true"])
        ~ .zavod-jump-bottom-wrap
    ) {
    left: 2rem;
  }

  .zavod-plan-return-pill {
    position: absolute;
    bottom: 3.5rem;
    left: calc(50% - var(--zavod-float-shift, 0px));
    transform: translateX(-50%);
    background: var(--zavod-bg-elevated);
    color: var(--zavod-text-primary);
    padding: 0.5625rem 0.875rem;
    border-radius: 9999px;
    z-index: var(--zavod-z-overlay);
    font-size: 0.8125rem;
    border: 1px solid var(--zavod-border-default);
    cursor: pointer;
    box-shadow: var(--zavod-shadow-card);
    white-space: nowrap;
  }

  .zavod-plan-return-pill:hover {
    background: var(--zavod-bg-surface);
    border-color: var(--zavod-border-strong);
  }

  .zavod-plan-return-pill:focus-visible {
    outline: 2px solid var(--zavod-focus-ring);
    outline-offset: 2px;
  }
</style>
