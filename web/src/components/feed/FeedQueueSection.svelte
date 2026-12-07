<script lang="ts" module>
  import type { NodeInfo } from "../../gen/client.js";
  import type {
    ProcessRestartAvailability,
    VisibleQueueItem,
  } from "../../lib/queuePresentation.js";
  import type {
    PendingQueuePromote,
    QueueEditEntry,
    QueueStore,
    SessionQueueState,
  } from "../../stores/queue.svelte.js";

  export type FeedQueueRowEntry =
    | { readonly kind: "queue_header"; readonly id: string }
    | { readonly kind: "queue_item"; readonly id: string; readonly item: VisibleQueueItem }
    | { readonly kind: "queue_resume"; readonly id: string }
    | { readonly kind: "queue_notices"; readonly id: string };

  export interface FeedQueueView {
    readonly nodeId: string;
    readonly sessionId: string;
    readonly addressKey: string;
    readonly node: NodeInfo | null | undefined;
    readonly queueStore: QueueStore;
    readonly queueState: SessionQueueState;
    readonly promotes: readonly PendingQueuePromote[];
    readonly orphanedEdits: readonly QueueEditEntry[];
    readonly rows: readonly FeedQueueRowEntry[];
    readonly showPausedQueueChrome: boolean;
    readonly showOldNodeLimitation: boolean;
    readonly supportsGuarded: boolean;
    readonly canWrite: boolean;
    readonly writeDisabledReason: string | null;
    readonly canPromote: boolean;
    readonly promoteDisabledReason: string | null;
    readonly activeRootTurnId: string | null;
    readonly restartAvailability: ProcessRestartAvailability;
    readonly restarting: boolean;
    readonly resyncing: boolean;
    readonly isPhone: boolean;
    readonly onRestart?: () => void;
    readonly onResync?: () => void;
  }
</script>

<script lang="ts">
  import FeedQueueNotices from "./FeedQueueNotices.svelte";
  import FeedQueueRow from "./FeedQueueRow.svelte";
  import QueuePanel from "./QueuePanel.svelte";

  interface Props {
    row: FeedQueueRowEntry;
    feed: FeedQueueView;
  }

  let { row, feed }: Props = $props();
</script>

{#if row.kind === "queue_header"}
  <div
    data-testid="feed-queue-paused-header"
    class="pt-4 pb-1 text-[15px] leading-[1.45] text-text-secondary"
  >
    Очередь приостановлена
  </div>
{:else if row.kind === "queue_item"}
  {@const msg = row.item.message}
  <FeedQueueRow
    addressKey={feed.addressKey}
    activeRootTurnId={feed.activeRootTurnId}
    message={msg}
    suppressDuplicateText={row.item.suppressDuplicateText}
    editDraft={feed.queueState.edits[msg.id]}
    deleteState={feed.queueState.deleting[msg.id]}
    promoteBusy={feed.queueStore.promote.isSubmittingForMessage(
      feed.nodeId,
      feed.sessionId,
      msg.id,
    )}
    promoteBlocked={feed.queueStore.promote.hasActiveForVersion(
      feed.nodeId,
      feed.sessionId,
      msg.id,
      msg.version,
    )}
    supportsGuarded={feed.supportsGuarded}
    canWrite={feed.canWrite}
    writeDisabledReason={feed.writeDisabledReason}
    canPromote={feed.canPromote}
    promoteDisabledReason={feed.promoteDisabledReason}
    resyncing={feed.resyncing}
    isPhone={feed.isPhone}
    onStartEdit={(m) => feed.queueStore.startEdit(feed.nodeId, feed.sessionId, m)}
    onChangeEditText={(id, text) =>
      feed.queueStore.setEditText(feed.nodeId, feed.sessionId, id, text)}
    onSaveEdit={(m) =>
      void feed.queueStore.saveEdit(feed.nodeId, feed.sessionId, m.id, {
        node: feed.node,
        allowEmptyText: m.state === "oversized" && (m.attachments?.length ?? 0) > 0,
        onRequestResync: feed.onResync,
      })}
    onCancelEdit={(id) => feed.queueStore.cancelEdit(feed.nodeId, feed.sessionId, id)}
    onRebaseEdit={(m) => feed.queueStore.rebaseEdit(feed.nodeId, feed.sessionId, m)}
    onDelete={(m) =>
      void feed.queueStore.deleteItem(feed.nodeId, feed.sessionId, m, {
        node: feed.node,
        onRequestResync: feed.onResync,
      })}
    onPromote={(m, turnId) =>
      void feed.queueStore.promote.promote(feed.nodeId, feed.sessionId, m, turnId, {
        node: feed.node,
        onRequestResync: feed.onResync,
      })}
    onReconcile={feed.onResync}
  />
{:else if row.kind === "queue_resume"}
  <QueuePanel
    showPausedQueueChrome={feed.showPausedQueueChrome}
    resume={feed.queueState.resume}
    canWrite={feed.canWrite}
    writeDisabledReason={feed.writeDisabledReason}
    restartAvailability={feed.restartAvailability}
    restarting={feed.restarting}
    resyncing={feed.resyncing}
    isPhone={feed.isPhone}
    onResume={() => void feed.queueStore.resumeQueue(feed.nodeId, feed.sessionId)}
    onDismissResumeError={() =>
      feed.queueStore.dismissResumeError(feed.nodeId, feed.sessionId)}
    onRestart={feed.onRestart}
    onResync={feed.onResync}
  />
{:else if row.kind === "queue_notices"}
  <FeedQueueNotices
    orphanedEdits={feed.orphanedEdits}
    promotes={feed.promotes}
    deleting={feed.queueState.deleting}
    activeRootTurnId={feed.activeRootTurnId}
    showOldNodeLimitation={feed.showOldNodeLimitation}
    canWrite={feed.canWrite}
    writeDisabledReason={feed.writeDisabledReason}
    resyncing={feed.resyncing}
    restartAvailability={feed.restartAvailability}
    restarting={feed.restarting}
    isPhone={feed.isPhone}
    onReconcileSession={() => feed.onResync?.()}
    onDismissEdit={(msgId) => feed.queueStore.cancelEdit(feed.nodeId, feed.sessionId, msgId)}
    onReconcilePromote={(commandId) =>
      void feed.queueStore.promote.reconcile(feed.nodeId, feed.sessionId, commandId, {
        node: feed.node,
        onRequestResync: feed.onResync,
      })}
    onReplayPromote={(commandId) =>
      void feed.queueStore.promote.replay(feed.nodeId, feed.sessionId, commandId, {
        activeRootTurnId: feed.activeRootTurnId,
        onRequestResync: feed.onResync,
      })}
    onDismissPromote={(commandId) =>
      feed.queueStore.promote.dismiss(feed.nodeId, feed.sessionId, commandId)}
    onDismissDeleteError={(msgId) =>
      feed.queueStore.dismissDeleteError(feed.nodeId, feed.sessionId, msgId)}
    onRestartProcess={feed.onRestart}
  />
{/if}
