import type { Schemas } from "../../gen/client.js";
import {
  formatLaunchCommand,
  formatLaunchEnv,
  parseLaunchCommand,
  parseLaunchEnv,
} from "../../lib/harnessLaunch.js";
import type { ExternalLaunchSync } from "./types.js";

type HarnessLaunchEntry = Schemas["HarnessLaunchEntry"];
type HarnessLaunchSpec = Schemas["HarnessLaunchSpec"];
type NodeHarnessLaunchResponse = Schemas["NodeHarnessLaunchConfigResponse"];
type UpdateHarnessLaunchRequest = Schemas["UpdateHarnessLaunchConfigRequest"];

export interface HarnessLaunchHost {
  readonly getNodeId: () => string;
  readonly isOnline: () => boolean;
  readonly getExpandedHarness: () => string | null;
  readonly getOnLoad: () =>
    | ((nodeId: string) => Promise<NodeHarnessLaunchResponse>)
    | undefined;
  readonly getOnSave: () =>
    | ((nodeId: string, body: UpdateHarnessLaunchRequest) => Promise<NodeHarnessLaunchResponse>)
    | undefined;
  readonly getOnRefreshNodes: () =>
    | ((options?: { readonly refresh?: boolean }) => Promise<void> | void)
    | undefined;
  readonly getOnLaunchSaved: () =>
    | ((info: {
        readonly nodeId: string;
        readonly harness: string;
        readonly previousHarnesses: Record<string, HarnessLaunchSpec>;
      }) => void)
    | undefined;
}

/**
 * Manages per-node harness launch config loading, per-harness draft preservation
 * across switches/refreshes, CAS-free full-map save, and undo resync.
 */
export class HarnessLaunchController {
  entries = $state<HarnessLaunchEntry[]>([]);
  loaded = $state(false);
  loading = $state(false);
  loadError = $state<string | null>(null);
  cmdDraft = $state("");
  envDraft = $state("");
  savingHarness = $state<string | null>(null);
  saveError = $state<string | null>(null);

  private pendingDrafts: Record<string, { cmd: string; env: string }> = Object.create(null);
  private loadSeq = 0;

  constructor(private readonly host: HarnessLaunchHost) {}

  get anySaving(): boolean {
    return this.savingHarness !== null;
  }

  get readOnly(): boolean {
    return (
      !this.host.isOnline() ||
      !this.host.getOnSave() ||
      !this.loaded ||
      this.loading ||
      Boolean(this.loadError)
    );
  }

  entryFor(harness: string): HarnessLaunchEntry {
    return (
      this.entries.find((e) => e.harness === harness) ?? {
        harness,
        defaultBinary: harness,
        command: [],
        env: {},
      }
    );
  }

  summary(cfg: HarnessLaunchEntry): string {
    const hasCmd = (cfg.command?.length ?? 0) > 0;
    const envCount = Object.keys(cfg.env ?? {}).length;
    if (!hasCmd && envCount === 0) return `стандартный запуск (${cfg.defaultBinary})`;
    const parts: string[] = [];
    if (hasCmd) {
      const cmdText = formatLaunchCommand(cfg.command);
      parts.push(/["'\\]/.test(cmdText) ? "особая команда" : cmdText);
    }
    if (envCount > 0) parts.push(`env: ${envCount}`);
    return parts.join(" · ");
  }

  customBadge(cfg: HarnessLaunchEntry): string | null {
    const hasCmd = (cfg.command?.length ?? 0) > 0;
    const envCount = Object.keys(cfg.env ?? {}).length;
    if (!hasCmd && envCount === 0) return null;
    return this.summary(cfg);
  }

  syncDraftFor(
    harness: string | null,
    options?: { readonly ignorePending?: boolean },
  ): void {
    if (!harness) {
      this.cmdDraft = "";
      this.envDraft = "";
      this.saveError = null;
      return;
    }
    const pending = options?.ignorePending ? undefined : this.pendingDrafts[harness];
    if (pending) {
      this.cmdDraft = pending.cmd;
      this.envDraft = pending.env;
    } else {
      const cfg = this.entryFor(harness);
      this.cmdDraft = formatLaunchCommand(cfg.command);
      this.envDraft = formatLaunchEnv(cfg.env);
    }
    this.saveError = null;
  }

  stashDraft(harness: string | null): void {
    if (!harness || !this.loaded) return;
    const cfg = this.entryFor(harness);
    const dirty =
      this.cmdDraft !== formatLaunchCommand(cfg.command) ||
      this.envDraft !== formatLaunchEnv(cfg.env);
    if (dirty) {
      this.pendingDrafts[harness] = { cmd: this.cmdDraft, env: this.envDraft };
    } else {
      delete this.pendingDrafts[harness];
    }
  }

  discardDraft(harness: string): void {
    delete this.pendingDrafts[harness];
    this.syncDraftFor(harness, { ignorePending: true });
  }

  clearDraft(): void {
    this.cmdDraft = "";
    this.envDraft = "";
    this.saveError = null;
  }

  resetForNode(targetNodeId: string, online: boolean): void {
    this.entries = [];
    this.loaded = false;
    this.pendingDrafts = Object.create(null);
    this.cmdDraft = "";
    this.envDraft = "";
    this.savingHarness = null;
    this.saveError = null;
    if (online) {
      void this.load(targetNodeId);
    } else {
      this.loadSeq += 1;
      this.loading = false;
      this.loadError = null;
    }
  }

  applyExternalSync(sync: ExternalLaunchSync): void {
    this.loadSeq += 1;
    this.loading = false;
    this.entries = [...(sync.response.harnesses ?? [])];
    this.loaded = true;
    this.loadError = null;
    this.pendingDrafts = Object.create(null);
    this.syncDraftFor(this.host.getExpandedHarness(), { ignorePending: true });
  }

  async load(targetNodeId: string): Promise<void> {
    const onLoad = this.host.getOnLoad();
    if (!onLoad || !this.host.isOnline()) {
      this.loadSeq += 1;
      this.entries = [];
      this.loaded = false;
      this.loading = false;
      this.loadError = null;
      this.cmdDraft = "";
      this.envDraft = "";
      this.saveError = null;
      return;
    }
    const seq = ++this.loadSeq;
    this.entries = [];
    this.loaded = false;
    this.loading = true;
    this.loadError = null;
    this.cmdDraft = "";
    this.envDraft = "";
    this.saveError = null;
    try {
      const res = await onLoad(targetNodeId);
      if (seq !== this.loadSeq || targetNodeId !== this.host.getNodeId()) return;
      this.entries = [...(res.harnesses ?? [])];
      this.loaded = true;
      this.syncDraftFor(this.host.getExpandedHarness());
    } catch (err) {
      if (seq !== this.loadSeq || targetNodeId !== this.host.getNodeId()) return;
      this.entries = [];
      this.loaded = false;
      this.loadError =
        err instanceof Error && err.message
          ? err.message
          : "Не удалось загрузить настройки запуска сред.";
    } finally {
      if (seq === this.loadSeq) this.loading = false;
    }
  }

  async save(harness: string): Promise<void> {
    const onSave = this.host.getOnSave();
    const cmdParsed = parseLaunchCommand(this.cmdDraft);
    const envParsed = parseLaunchEnv(this.envDraft);
    if (!onSave || this.readOnly || this.anySaving) return;
    if (!cmdParsed.ok || !envParsed.ok) return;

    const targetNodeId = this.host.getNodeId();
    const previousHarnesses: Record<string, HarnessLaunchSpec> = {};
    for (const e of this.entries) {
      previousHarnesses[e.harness] = {
        command: [...(e.command ?? [])],
        env: { ...(e.env ?? {}) },
      };
    }
    const nextHarnesses: Record<string, HarnessLaunchSpec> = {
      ...previousHarnesses,
      [harness]: { command: [...cmdParsed.argv], env: { ...envParsed.env } },
    };

    this.savingHarness = harness;
    this.saveError = null;
    try {
      const res = await onSave(targetNodeId, { harnesses: nextHarnesses });
      if (targetNodeId !== this.host.getNodeId()) return;
      this.entries = [...(res.harnesses ?? [])];
      this.loaded = true;
      delete this.pendingDrafts[harness];
      if (this.host.getExpandedHarness() === harness) {
        this.syncDraftFor(harness, { ignorePending: true });
      }
      this.host.getOnLaunchSaved()?.({ nodeId: targetNodeId, harness, previousHarnesses });
      try {
        await this.host.getOnRefreshNodes()?.({ refresh: true });
      } catch {
        // Save already succeeded.
      }
    } catch (err) {
      if (targetNodeId !== this.host.getNodeId()) return;
      this.saveError =
        err instanceof Error && err.message
          ? err.message
          : "Не удалось сохранить настройки запуска.";
    } finally {
      if (targetNodeId === this.host.getNodeId() && this.savingHarness === harness) {
        this.savingHarness = null;
      }
    }
  }
}
