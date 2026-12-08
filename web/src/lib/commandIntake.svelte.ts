import { SvelteMap, SvelteSet } from "svelte/reactivity";
import type { NodeInfo, Schemas } from "../gen/client.js";
import { uuidv7 } from "./uuidv7.js";

export type IntakeReceipt = Schemas["CommandIntakeReceipt"];
export type IntakeRequest = Schemas["CommandRequest"];

export interface IntakeAddress {
  readonly nodeId: string;
  readonly nodeEpoch: string;
  readonly commandId: string;
}

interface IntakeUpload {
  readonly sessionId: string;
  readonly attachmentId: string;
  readonly file: File;
}

type FrozenCommand =
  | { readonly operation: string; readonly json: string }
  | { readonly operation: "upload_attachment"; readonly upload: IntakeUpload };

interface IntakeTransport {
  submit(address: IntakeAddress, command: FrozenCommand, signal: AbortSignal): Promise<IntakeReceipt>;
  lookup(address: IntakeAddress): Promise<IntakeReceipt>;
  errorStatus(error: unknown): number;
}

const prefix = "zavod.command.v1.";
const statusValues: ReadonlySet<string> = new Set(["accepted", "applied", "failed", "uncertain"]);

type RecoveryStatus = "sending" | "accepted" | "missing" | "unavailable" | "uncertain" | "failed" | "applied";

export interface IntakeNotice {
  readonly address: IntakeAddress;
  readonly status: RecoveryStatus;
  readonly sessionId?: string;
  readonly lostInviteId?: string;
  readonly canRepeat: boolean;
}

interface RecoveryEntry {
  readonly address: IntakeAddress;
  readonly status: RecoveryStatus;
  readonly command?: FrozenCommand;
  readonly receipt?: IntakeReceipt;
  readonly recovering?: boolean;
}

interface AwaitingReceipt {
  readonly promise: Promise<IntakeReceipt>;
  resolve(receipt: IntakeReceipt): void;
  reject(error: unknown): void;
}

function keyOf(a: IntakeAddress): string {
  return prefix + JSON.stringify([a.nodeId, a.nodeEpoch, a.commandId]);
}

function addressOf(key: string): IntakeAddress | null {
  if (!key.startsWith(prefix)) return null;
  try {
    const values: unknown = JSON.parse(key.slice(prefix.length));
    if (!Array.isArray(values) || values.length !== 3 ||
      values.some((v) => typeof v !== "string" || v.length === 0 || v.length > 256)) {
      return null;
    }
    const [nodeId, nodeEpoch, commandId] = values as string[];
    return { nodeId, nodeEpoch, commandId };
  } catch {
    return null;
  }
}

export function hasCommandIntake(node: NodeInfo | undefined | null): node is NodeInfo & { nodeEpoch: string } {
  return node?.supportsCommandIntake === true && typeof node.nodeEpoch === "string" && node.nodeEpoch.length > 0;
}

export class CommandIntake {
  storageWarning = $state(false);
  legacyWarning = $state(false);

  private transport: IntakeTransport | undefined;
  private readonly entries = new SvelteMap<string, RecoveryEntry>();
  private readonly completed = new SvelteMap<string, IntakeAddress>();
  private readonly reconciling = new SvelteSet<string>();
  private readonly awaiting = new SvelteMap<string, AwaitingReceipt>();
  private readonly hidden = new SvelteSet<string>();
  private interval: number | undefined;

  constructor(private readonly getNode: (nodeId: string) => NodeInfo | undefined | null) {}

  get notices(): readonly IntakeNotice[] {
    return [...this.entries.entries()].filter(([key, entry]) => entry.status !== "sending" && !this.hidden.has(key)).map(([, entry]) => ({
      address: entry.address,
      status: entry.status,
      sessionId: entry.receipt?.sessionId,
      lostInviteId: entry.receipt && isLostInvite(entry.receipt) ? entry.receipt.resultId : undefined,
      canRepeat: entry.command !== undefined && (entry.status === "missing" || entry.status === "unavailable"),
    }));
  }

  supported(nodeId: string): boolean {
    return hasCommandIntake(this.getNode(nodeId));
  }

  configure(transport: IntakeTransport): void {
    this.transport = transport;
  }

  start(): void {
    if (typeof window === "undefined" || this.interval !== undefined || !this.transport) return;
    this.restore();
    window.addEventListener("storage", this.onStorage);
    window.addEventListener("focus", this.refresh);
    this.interval = window.setInterval(this.refresh, 2500);
  }

  destroy(): void {
    if (typeof window === "undefined" || this.interval === undefined) return;
    window.clearInterval(this.interval);
    window.removeEventListener("storage", this.onStorage);
    window.removeEventListener("focus", this.refresh);
    this.interval = undefined;
  }

  async submit(nodeId: string, request: IntakeRequest, commandId = uuidv7()): Promise<IntakeReceipt | undefined> {
    return this.send(nodeId, commandId, { operation: request.operation, json: JSON.stringify(request) });
  }

  async upload(nodeId: string, upload: IntakeUpload, commandId: string): Promise<IntakeReceipt | undefined> {
    return this.send(nodeId, commandId, { operation: "upload_attachment", upload });
  }

  async lookupKnown(nodeId: string, commandId: string): Promise<IntakeReceipt | undefined> {
    const existing = this.findAddress(nodeId, commandId);
    if (!existing || !this.transport) return undefined;
    return this.checkReceipt(existing, await this.transport.lookup(existing));
  }

  async lookup(address: IntakeAddress): Promise<IntakeReceipt | undefined> {
    if (!this.transport) return undefined;
    return this.checkReceipt(address, await this.transport.lookup(address));
  }

  async waitForResult(receipt: IntakeReceipt): Promise<IntakeReceipt> {
    for (let delay = 50; receipt.state === "accepted" && delay <= 1600; delay *= 2) {
      await new Promise<void>((resolve) => setTimeout(resolve, delay));
      const next = await this.lookup(receipt);
      if (next) this.observe(receipt, next);
      receipt = next ?? receipt;
    }
    return receipt;
  }

  readonly refresh = (): void => {
    for (const entry of this.entries.values()) {
      if (entry.status !== "failed" && entry.status !== "applied") {
        void this.reconcile(entry.address);
      }
    }
  };

  async reconcile(address: IntakeAddress): Promise<void> {
    if (!this.transport) return;
    const key = keyOf(address);
    const entry = this.entries.get(key);
    if (!entry || this.reconciling.has(key)) return;
    this.reconciling.add(key);
    try {
      const receipt = this.checkReceipt(address, await this.transport.lookup(address), entry.command?.operation ?? entry.receipt?.operation);
      if (this.entries.get(key) === entry) {
        const waiting = this.awaiting.get(key);
        // Only the original POST can deliver an invitation's one-time token.
        // A lookup may finish recovery once that bounded wait has ended.
        if (waiting && isLostInvite(receipt)) return;
        this.awaiting.delete(key);
        this.observe(address, receipt);
        waiting?.resolve(receipt);
      }
    } catch (error) {
      if (this.entries.get(key) === entry) {
        const missing = this.transport.errorStatus(error) === 404 && entry.receipt === undefined;
        this.entries.set(key, { ...entry, status: missing ? "missing" : "unavailable" });
      }
    } finally {
      this.reconciling.delete(key);
    }
  }

  async repeat(address: IntakeAddress): Promise<void> {
    const entry = this.entries.get(keyOf(address));
    if (!entry?.command || entry.status === "sending" || entry.receipt !== undefined) return;
    try {
      await this.sendFrozen(address, entry.command);
    } catch {
      // Keep the addressed status available for the next reconciliation.
    }
  }

  dismiss(address: IntakeAddress): void {
    const key = keyOf(address);
    const entry = this.entries.get(key);
    if (entry?.status === "applied" || entry?.status === "failed") {
      if (entry.receipt && isLostInvite(entry.receipt)) this.clearPersisted(address);
      this.entries.delete(key);
      this.hidden.delete(key);
    } else {
      this.hidden.add(key);
    }
  }

  private async send(nodeId: string, commandId: string, command: FrozenCommand): Promise<IntakeReceipt | undefined> {
    const previous = this.findAddress(nodeId, commandId);
    if (previous) return this.sendFrozen(previous, command);
    const node = this.getNode(nodeId);
    if (!node) throw new Error("Сведения о выбранной машине ещё не получены.");
    if (!hasCommandIntake(node)) {
      this.legacyWarning = true;
      return undefined;
    }
    return this.sendFrozen({ nodeId, nodeEpoch: node.nodeEpoch, commandId }, command);
  }

  private async sendFrozen(address: IntakeAddress, command: FrozenCommand): Promise<IntakeReceipt> {
    const transport = this.transport;
    if (!transport) throw new Error("Command transport is unavailable");
    const key = keyOf(address);
    const original = this.entries.get(key);
    if (original?.command && !sameFrozenCommand(original.command, command)) {
      throw new Error("Изменённое действие требует нового идентификатора.");
    }
    const running = this.awaiting.get(key);
    if (running) return running.promise;
    if (original?.receipt) {
      const receipt = this.checkReceipt(address, await transport.lookup(address), original.receipt.operation);
      this.observe(address, receipt);
      return receipt;
    }
    const frozen = original?.command ?? command;
    this.entries.set(key, { address, command: frozen, status: "sending", recovering: original?.recovering });
    this.hidden.delete(key);
    this.persist(address);

    const abort = new AbortController();
    const waiter = createReceiptWaiter();
    this.awaiting.set(key, waiter);
    const firstLookup = setTimeout(() => void this.reconcile(address), 450);
    const stopWaiting = setTimeout(() => waiter.reject(new Error("Ответ на команду задерживается. Идёт сверка с владельцем.")), 7500);

    void transport.submit(address, frozen, abort.signal).then(
      (result) => {
        if (this.awaiting.get(key) !== waiter) return;
        try {
          const receipt = this.checkReceipt(address, result, frozen.operation);
          this.observe(address, receipt);
          waiter.resolve(receipt);
        } catch (error) {
          waiter.reject(error);
        }
      },
      (error: unknown) => {
        if (this.awaiting.get(key) === waiter) waiter.reject(error);
      },
    );

    try {
      const receipt = await waiter.promise;
      // A lookup can prove acceptance while the original POST is still waiting.
      abort.abort();
      return receipt;
    } catch (error) {
      const entry = this.entries.get(key);
      if (entry && !entry.receipt) {
        const status = transport.errorStatus(error);
        if (status >= 400 && status < 500 && status !== 404 && original === undefined && entry.status === "sending") {
          this.entries.delete(key);
          this.clearPersisted(address);
        } else {
          this.entries.set(key, { ...entry, status: entry.status === "missing" ? "missing" : "unavailable", recovering: true });
        }
      }
      if (frozen.operation === "create_peer_invite") {
        if (this.awaiting.get(key) === waiter) this.awaiting.delete(key);
        abort.abort();
        void this.reconcile(address);
      }
      throw error;
    } finally {
      clearTimeout(firstLookup);
      clearTimeout(stopWaiting);
      if (this.awaiting.get(key) === waiter) this.awaiting.delete(key);
    }
  }

  private observe(address: IntakeAddress, receipt: IntakeReceipt): void {
    const key = keyOf(address);
    const lostInvite = isLostInvite(receipt);
    const recovering = this.entries.get(key)?.recovering || lostInvite;
    if (receipt.state === "applied" || receipt.state === "failed") {
      this.remember(address);
      if (!lostInvite) this.clearPersisted(address);
      if ((receipt.state === "failed" || recovering) && !this.hidden.has(key)) {
        this.entries.set(key, { address, status: receipt.state, receipt });
      } else {
        this.entries.delete(key);
        this.hidden.delete(key);
      }
    } else {
      this.entries.set(key, { address, status: receipt.state, receipt, recovering });
    }
  }

  private findAddress(nodeId: string, commandId: string): IntakeAddress | undefined {
    for (const { address } of this.entries.values()) {
      if (address.commandId === commandId && address.nodeId === nodeId) return address;
    }
    return this.completed.get(JSON.stringify([nodeId, commandId]));
  }

  private remember(address: IntakeAddress): void {
    this.completed.set(JSON.stringify([address.nodeId, address.commandId]), address);
    if (this.completed.size > 128) {
      const oldest = this.completed.keys().next().value;
      if (oldest !== undefined) this.completed.delete(oldest);
    }
  }

  private checkReceipt(address: IntakeAddress, receipt: IntakeReceipt, operation?: string): IntakeReceipt {
    if (!receipt || receipt.nodeId !== address.nodeId || receipt.nodeEpoch !== address.nodeEpoch ||
      receipt.commandId !== address.commandId || typeof receipt.operation !== "string" ||
      (operation !== undefined && operation !== receipt.operation) || !statusValues.has(receipt.state)) {
      throw new Error("Unexpected command receipt");
    }
    return receipt;
  }

  private persist(address: IntakeAddress): void {
    try {
      window.localStorage.setItem(keyOf(address), "");
    } catch {
      this.storageWarning = true;
    }
  }

  private clearPersisted(address: IntakeAddress): void {
    try {
      window.localStorage.removeItem(keyOf(address));
    } catch {
      this.storageWarning = true;
    }
  }

  private restore(): void {
    try {
      const storage = window.localStorage;
      for (let i = 0; i < storage.length; i++) {
        const key = storage.key(i);
        if (key !== null) this.restoreAddress(key);
      }
    } catch {
      this.storageWarning = true;
    }
    this.refresh();
  }

  private restoreAddress(key: string): void {
    const address = addressOf(key);
    if (address && !this.entries.has(key)) {
      this.entries.set(key, { address, status: "unavailable", recovering: true });
    }
  }

  private readonly onStorage = (event: StorageEvent): void => {
    if (event.key === null || !event.key.startsWith(prefix)) return;
    if (event.newValue !== null) this.restoreAddress(event.key);
    this.refresh();
  };
}

function isLostInvite(receipt: IntakeReceipt): boolean {
  return receipt.operation === "create_peer_invite" && receipt.state === "applied" && !receipt.peerInvite;
}

function createReceiptWaiter(): AwaitingReceipt {
  let resolve!: AwaitingReceipt["resolve"];
  let reject!: AwaitingReceipt["reject"];
  const promise = new Promise<IntakeReceipt>((resolvePromise, rejectPromise) => {
    resolve = resolvePromise;
    reject = rejectPromise;
  });
  return { promise, resolve, reject };
}

function sameFrozenCommand(left: FrozenCommand, right: FrozenCommand): boolean {
  if ("json" in left && "json" in right) return left.json === right.json;
  return "upload" in left && "upload" in right &&
    left.upload.sessionId === right.upload.sessionId && left.upload.attachmentId === right.upload.attachmentId &&
    left.upload.file === right.upload.file;
}
