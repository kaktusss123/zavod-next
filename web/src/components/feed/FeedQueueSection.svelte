<script lang="ts" module>
  export type {
    FeedQueueRowEntry,
    FeedQueueView,
  } from "../../lib/feedQueueView.js";
</script>

<script lang="ts">
  import type {
    FeedQueueRowEntry,
    FeedQueueView,
  } from "../../lib/feedQueueView.js";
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
    mutationRisks={feed.mutationRisksByMessage[msg.id] ?? []}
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
    onDismissMutationRisk={(target) => feed.queueStore.dismissMutationRisk(target)}
  />
{:else if row.kind === "queue_resume"}
  <QueuePanel
    addressKey={feed.addressKey}
    showPausedQueueChrome={feed.showPausedQueueChrome}
    showOldNodeResumeLimitation={feed.showOldNodeResumeLimitation}
    supportsGuardedResume={feed.supportsGuardedResume}
    resumeCursor={feed.resumeCursor}
    resume={feed.queueState.resume}
    canWrite={feed.canWrite}
    writeDisabledReason={feed.writeDisabledReason}
    restartAvailability={feed.restartAvailability}
    restarting={feed.restarting}
    suppressRestartButton={Boolean(feed.suppressRestartButton)}
    resyncing={feed.resyncing}
    isPhone={feed.isPhone}
    onResume={(cursor) =>
      void feed.queueStore.resumeQueue(feed.nodeId, feed.sessionId, cursor, {
        node: feed.node,
        onRequestResync: feed.onResync,
      })}
    onDismissResumeError={() =>
      feed.queueStore.dismissResumeError(feed.nodeId, feed.sessionId)}
    onRestart={feed.onRestart}
    onResync={feed.onResync}
  />
{:else if row.kind === "queue_notices"}
  <FeedQueueNotices
    orphanedEdits={feed.orphanedEdits}
    orphanedMutationRisks={feed.orphanedMutationRisks}
    promotes={feed.promotes}
    deleting={feed.queueState.deleting}
    activeRootTurnId={feed.activeRootTurnId}
    showOldNodeLimitation={feed.showOldNodeLimitation}
    canWrite={feed.canWrite}
    writeDisabledReason={feed.writeDisabledReason}
    resyncing={feed.resyncing}
    restartAvailability={feed.restartAvailability}
    restarting={feed.restarting}
    suppressRestartButton={Boolean(feed.suppressRestartButton)}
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
    onDismissMutationRisk={(target) => feed.queueStore.dismissMutationRisk(target)}
    onRestartProcess={feed.onRestart}
  />
{/if}
