import type { Schemas } from "../../gen/client.js";
import type {
  PreferencesStore,
  SinglePreferenceUndoSpec,
} from "../../stores/preferences.svelte.js";
import { VisibleUndoTimer } from "../../stores/undoTimer.svelte.js";
import type {
  ExternalLaunchSync,
  PendingResetPreview,
  UndoToastState,
} from "./types.js";

export interface SettingsUndoHost {
  readonly isOpen: () => boolean;
  readonly getPreferences: () => PreferencesStore;
  readonly isOnAgentsForNode: (nodeId: string) => boolean;
  readonly getOnSaveHarnessLaunchConfig: () =>
    | ((
        nodeId: string,
        body: Schemas["UpdateHarnessLaunchConfigRequest"],
      ) => Promise<Schemas["NodeHarnessLaunchConfigResponse"]>)
    | undefined;
  readonly getOnRefreshNodes: () =>
    | ((options?: { readonly refresh?: boolean }) => Promise<void> | void)
    | undefined;
}

/**
 * Owns settings undo toast lifecycle, reset preview confirmation, concurrent-edit
 * conflict notices, and harness launch undo sync.
 */
export class SettingsUndoController {
  readonly timer = new VisibleUndoTimer<UndoToastState>();
  pendingReset = $state<PendingResetPreview | null>(null);
  undoBusy = $state(false);
  undoConflictNotice = $state<string | null>(null);
  launchSync = $state<ExternalLaunchSync | null>(null);

  private launchSyncSeq = 0;
  private closeEpoch = 0;

  constructor(private readonly host: SettingsUndoHost) {}

  get toast(): UndoToastState | null {
    return this.timer.entry?.payload ?? null;
  }

  get progress(): number {
    return this.timer.entry && this.timer.entry.durationMs > 0
      ? this.timer.entry.remainingMs / this.timer.entry.durationMs
      : 0;
  }

  get paused(): boolean {
    return Boolean(this.timer.entry?.paused);
  }

  dismiss(): void {
    this.timer.dismiss();
  }

  show(next: UndoToastState, durationMs = 6500): void {
    this.undoConflictNotice = null;
    this.timer.open(next, durationMs);
  }

  notifySingleChange(
    title: string,
    detail: string,
    spec: SinglePreferenceUndoSpec,
  ): void {
    this.pendingReset = null;
    this.show({ kind: "single_change", title, detail, spec }, 6500);
  }

  notifyLaunchSaved(info: {
    readonly nodeId: string;
    readonly nodeDisplayName: string;
    readonly harness: string;
    readonly previousHarnesses: Record<string, Schemas["HarnessLaunchSpec"]>;
  }): void {
    this.launchSync = null;
    this.show(
      {
        kind: "harness_launch_save",
        title: "Сохранено",
        detail: `Запуск ${info.harness} обновлён на узле ${info.nodeDisplayName}`,
        nodeId: info.nodeId,
        harness: info.harness,
        previousHarnesses: info.previousHarnesses,
      },
      6500,
    );
  }

  requestReset(preview: PendingResetPreview): void {
    this.pendingReset = preview;
  }

  cancelReset(): void {
    this.pendingReset = null;
  }

  confirmReset(): void {
    if (!this.pendingReset) return;
    const fields = this.pendingReset.changes.map((c) => c.field);
    const batch = this.host
      .getPreferences()
      .resetSection(this.pendingReset.sectionId, fields);
    this.pendingReset = null;
    if (!batch) return;
    this.show(
      {
        kind: "section_reset",
        title: "Сброшено по умолчанию",
        detail: `Изменено параметров: ${batch.changes.length}`,
        batch,
      },
      6500,
    );
  }

  async undo(): Promise<void> {
    const entry = this.timer.entry;
    const current = entry?.payload ?? null;
    if (!entry || !current || current.kind === "reverted" || this.undoBusy) return;
    this.undoBusy = true;
    this.timer.setBusy(entry.id, true);
    try {
      const prefs = this.host.getPreferences();
      if (current.kind === "single_change") {
        const res = prefs.undoFieldChange(current.spec);
        if (res.conflict) {
          this.dismiss();
          this.undoConflictNotice =
            "Не удалось вернуть изменение: параметр уже был изменён в другом месте.";
          return;
        }
        this.show(
          { kind: "reverted", title: "Изменение отменено", detail: current.detail },
          2500,
        );
      } else if (current.kind === "section_reset") {
        const res = prefs.undoSectionReset(current.batch);
        if (res.skippedConcurrent.length > 0) {
          this.dismiss();
          this.undoConflictNotice =
            res.restored.length > 0
              ? "Часть параметров возвращена; остальные уже были изменены в другой вкладке."
              : "Возврат пропущен: параметры уже были изменены в другой вкладке.";
          return;
        }
        this.show(
          {
            kind: "reverted",
            title: "Изменения отменены",
            detail: `Возвращено параметров: ${res.restored.length}`,
          },
          2500,
        );
      } else if (current.kind === "harness_launch_save") {
        const saveLaunch = this.host.getOnSaveHarnessLaunchConfig();
        if (!saveLaunch) return;
        const epoch = this.closeEpoch;
        try {
          const res = await saveLaunch(current.nodeId, {
            harnesses: current.previousHarnesses,
          });
          if (
            this.host.isOpen() &&
            epoch === this.closeEpoch &&
            this.host.isOnAgentsForNode(current.nodeId)
          ) {
            this.launchSync = {
              nodeId: current.nodeId,
              seq: ++this.launchSyncSeq,
              response: res,
            };
          }
          try {
            await this.host.getOnRefreshNodes()?.({ refresh: true });
          } catch {
            // Best-effort refresh; revert already succeeded.
          }
          if (this.host.isOpen() && epoch === this.closeEpoch) {
            this.show(
              {
                kind: "reverted",
                title: "Изменение отменено",
                detail: `${current.harness} восстановлен`,
              },
              2500,
            );
          }
        } catch (err) {
          if (this.host.isOpen() && epoch === this.closeEpoch) {
            this.dismiss();
            this.undoConflictNotice =
              err instanceof Error && err.message
                ? err.message
                : "Не удалось отменить изменение настроек запуска.";
          }
        }
      }
    } finally {
      this.undoBusy = false;
      this.timer.setBusy(entry.id, false);
    }
  }

  clearRouteTransient(): void {
    this.launchSync = null;
    this.pendingReset = null;
  }

  resetOnOpen(): void {
    this.dismiss();
    this.undoConflictNotice = null;
    this.pendingReset = null;
    this.launchSync = null;
  }

  resetOnClose(): void {
    this.dismiss();
    this.pendingReset = null;
    this.closeEpoch += 1;
    this.launchSync = null;
  }

  destroy(): void {
    this.timer.destroy();
  }
}
