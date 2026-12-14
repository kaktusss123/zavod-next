import { SvelteMap } from "svelte/reactivity";
import type { NodeInfo } from "../gen/client.js";
import {
  INTAKE_STORAGE_PREFIX,
  IntakeRouteError,
  addressOfKey,
  describeIntakeRequest,
  describeIntakeUpload,
  idTail,
  isDirectInput,
  isFinalCloseStatus,
  isLostInvite,
  isNonEmptyString,
  keyOfAddress,
  sameFrozenCommand,
  targetLabelFor,
  validateIntakeReceipt,
  type CommandDescriptor,
  type FrozenCommand,
  type IntakeAddress,
  type IntakeReceipt,
  type IntakeRequest,
  type IntakeUpload,
  type NodeIntakeRoute,
  type RecoveryStatus,
} from "./commandIntakeModel.js";
import { uuidv7 } from "./uuidv7.js";

export { IntakeRouteError };
export type {
  FrozenCommand,
  IntakeAddress,
  IntakeReceipt,
  IntakeRequest,
  IntakeUpload,
  NodeIntakeRoute,
  RecoveryStatus,
};

export interface IntakeTransport {
  submit(address: IntakeAddress, command: FrozenCommand, signal: AbortSignal): Promise<IntakeReceipt>;
  lookup(address: IntakeAddress): Promise<IntakeReceipt>;
  errorStatus(error: unknown): number;
}

export interface IntakeNotice {
  readonly address: IntakeAddress;
  readonly status: Exclude<RecoveryStatus, "sending">;
  readonly operation?: string;
  readonly targetLabel: string;
  readonly sessionId?: string;
  readonly lostInviteId?: string;
  readonly hadPriorReceipt: boolean;
  readonly staleEpoch: boolean;
  readonly canRepeat: boolean;
  readonly canCheck: boolean;
  readonly isDirectInput: boolean;
  readonly isFinalClose: boolean;
  readonly deliveryState?: IntakeReceipt["deliveryState"];
}

interface AwaitingReceipt {
  readonly promise: Promise<IntakeReceipt>;
  resolve(receipt: IntakeReceipt): void;
  reject(error: unknown): void;
}

interface CommandEntry {
  readonly address: IntakeAddress;
  readonly status: RecoveryStatus;
  readonly command?: FrozenCommand;
  readonly descriptor?: CommandDescriptor;
  readonly receipt?: IntakeReceipt;
  readonly recovering: boolean;
  readonly hidden: boolean;
  readonly inflight?: AwaitingReceipt;
  readonly check?: { readonly token: symbol; readonly promise: Promise<IntakeReceipt | undefined> };
}

const prefix = INTAKE_STORAGE_PREFIX;
const keyOf = keyOfAddress;
const addressOf = addressOfKey;

export class CommandIntake {
  storageWarning = $state(false);

  private transport: IntakeTransport | undefined;
  /** Single reactive registry owning every unresolved command, its in-flight waiter, reconcile guard, and local visibility. */
  private readonly entries = new SvelteMap<string, CommandEntry>();
  /** Bounded cache of settled (nodeId, commandId) -> address + terminal receipt. */
  private readonly completed = new SvelteMap<
    string,
    { readonly address: IntakeAddress; readonly receipt: IntakeReceipt }
  >();
  private interval: number | undefined;

  constructor(
    private readonly getNode: (nodeId: string) => NodeInfo | undefined | null,
    private readonly getSessionTitle?: (nodeId: string, sessionId: string) => string | undefined | null,
    private readonly isNodeCatalogConfirmed: (nodeId: string) => boolean = () => true,
  ) {}

  get configured(): boolean {
    return this.transport !== undefined;
  }

  get notices(): readonly IntakeNotice[] {
    const result: IntakeNotice[] = [];
    for (const entry of this.entries.values()) {
      if (entry.status === "sending" || entry.hidden) continue;
      const staleEpoch = this.isStaleEpoch(entry.address);
      const canCheck =
        entry.status === "accepted" ||
        entry.status === "missing" ||
        entry.status === "unavailable" ||
        this.canUncertainResolve(entry);
      const canRepeat =
        entry.command !== undefined &&
        entry.receipt === undefined &&
        !staleEpoch &&
        (entry.status === "missing" || entry.status === "unavailable");
      result.push({
        address: entry.address,
        status: entry.status,
        operation: entry.descriptor?.operation ?? entry.receipt?.operation,
        targetLabel: targetLabelFor(entry.address, entry.descriptor, entry.receipt),
        sessionId: entry.receipt?.sessionId ?? entry.descriptor?.sessionId,
        lostInviteId: entry.receipt && isLostInvite(entry.receipt) ? entry.receipt.resultId : undefined,
        hadPriorReceipt: entry.receipt !== undefined,
        staleEpoch,
        canRepeat,
        canCheck,
        isDirectInput: isDirectInput(entry.descriptor, entry.receipt),
        isFinalClose: isFinalCloseStatus(entry.status),
        deliveryState: entry.receipt?.deliveryState,
      });
    }
    return result;
  }

  routeFor(nodeId: string): NodeIntakeRoute {
    const node = this.getNode(nodeId);
    if (!node || !this.isNodeCatalogConfirmed(nodeId) || !isNonEmptyString(node.nodeEpoch)) {
      return { kind: "unknown" };
    }
    return { kind: "addressed", nodeEpoch: node.nodeEpoch };
  }

  supported(nodeId: string): boolean {
    return this.routeFor(nodeId).kind === "addressed";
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

  async submit(
    nodeId: string,
    request: IntakeRequest,
    commandId = uuidv7(),
  ): Promise<IntakeReceipt> {
    const descriptor = describeIntakeRequest(request, (sid) => this.sessionLabel(nodeId, sid));
    return this.send(
      nodeId,
      commandId,
      { operation: request.operation, json: JSON.stringify(request) },
      descriptor,
    );
  }

  /**
   * Revokes a lost invite proven by an exact verified GET receipt in this store.
   * Verification is mandatory before selecting either the confirmed current epoch
   * of the same owner or the receipt's own pre-catalog address.
   */
  async revokeRecoveredInvite(
    inviteId: string,
    receiptAddress: IntakeAddress,
  ): Promise<IntakeReceipt> {
    const entry = this.entries.get(keyOf(receiptAddress));
    if (
      !isNonEmptyString(inviteId) ||
      !entry?.receipt ||
      !isLostInvite(entry.receipt) ||
      entry.receipt.resultId !== inviteId
    ) {
      throw new IntakeRouteError("unverified_receipt", "Квитанция приглашения не подтверждена.");
    }
    const request: IntakeRequest = { operation: "revoke_peer_invite", body: { inviteId } };
    const descriptor = describeIntakeRequest(request, (sid) => this.sessionLabel(receiptAddress.nodeId, sid));
    const command: FrozenCommand = { operation: request.operation, json: JSON.stringify(request) };
    const route = this.routeFor(receiptAddress.nodeId);
    const targetEpoch = route.kind === "addressed" ? route.nodeEpoch : receiptAddress.nodeEpoch;
    return this.sendFrozen(
      { nodeId: receiptAddress.nodeId, nodeEpoch: targetEpoch, commandId: uuidv7() },
      command,
      descriptor,
    );
  }

  async upload(nodeId: string, upload: IntakeUpload, commandId: string): Promise<IntakeReceipt> {
    const descriptor = describeIntakeUpload(upload, this.sessionLabel(nodeId, upload.sessionId));
    return this.send(nodeId, commandId, { operation: "upload_attachment", upload }, descriptor);
  }

  async lookup(address: IntakeAddress): Promise<IntakeReceipt | undefined> {
    if (!this.transport) return undefined;
    const entry = this.entries.get(keyOf(address));
    return validateIntakeReceipt(address, await this.transport.lookup(address), {
      operation: entry?.command?.operation ?? entry?.descriptor?.operation ?? entry?.receipt?.operation,
      descriptor: entry?.descriptor,
      fromLookup: true,
    });
  }

  async waitForResult(
    receipt: IntakeReceipt,
    options?: { readonly maxWaitMs?: number },
  ): Promise<IntakeReceipt> {
    const key = keyOf(receipt);
    let current = this.settledReceipt(receipt) ?? receipt;
    const maxWaitMs = options?.maxWaitMs;
    if (maxWaitMs === undefined) {
      for (let delay = 50; current.state === "accepted" && delay <= 1600; delay *= 2) {
        const before = this.entries.get(key);
        if (!before || isFinalCloseStatus(before.status)) break;
        await new Promise<void>((resolve) => setTimeout(resolve, delay));
        if (!this.entries.has(key)) break;
        current = (await this.reconcile(receipt)) ?? current;
      }
      return this.settledReceipt(receipt) ?? this.entries.get(key)?.receipt ?? current;
    }

    let elapsed = 0;
    let delay = 50;
    while (current.state === "accepted" && elapsed < maxWaitMs) {
      const before = this.entries.get(key);
      if (!before || isFinalCloseStatus(before.status)) break;
      const step = Math.min(delay, maxWaitMs - elapsed);
      await new Promise<void>((resolve) => setTimeout(resolve, step));
      elapsed += step;
      delay = Math.min(delay * 2, 1000);
      if (!this.entries.has(key)) break;
      current = (await this.reconcile(receipt)) ?? current;
    }
    return this.settledReceipt(receipt) ?? this.entries.get(key)?.receipt ?? current;
  }

  /** Polls only active transient states; uncertain and stale_epoch never auto-poll. */
  readonly refresh = (): void => {
    for (const entry of this.entries.values()) {
      if (entry.status === "accepted" || entry.status === "missing" || entry.status === "unavailable") {
        void this.reconcile(entry.address);
      }
    }
  };

  reconcile(address: IntakeAddress): Promise<IntakeReceipt | undefined> {
    if (!this.transport) return Promise.resolve(undefined);
    const key = keyOf(address);
    const startEntry = this.entries.get(key);
    if (!startEntry) return Promise.resolve(this.settledReceipt(address));
    if (startEntry.check !== undefined) return startEntry.check.promise;

    const transport = this.transport;
    const token = Symbol("reconcile");
    const lookupPromise = transport.lookup(address);
    const promise = (async (): Promise<IntakeReceipt | undefined> => {
      try {
        const receipt = validateIntakeReceipt(address, await lookupPromise, {
          operation: startEntry.command?.operation ?? startEntry.receipt?.operation,
          descriptor: startEntry.descriptor,
          fromLookup: true,
        });
        const current = this.entries.get(key);
        if (!current || current.check?.token !== token) return this.settledReceipt(address);
        // Only the original POST can deliver an invitation's one-time token.
        if (current.inflight && isLostInvite(receipt)) return undefined;
        const waiter = current.inflight;
        this.observe(address, receipt);
        waiter?.resolve(receipt);
        return this.settledReceipt(address) ?? this.entries.get(key)?.receipt ?? receipt;
      } catch (error) {
        const current = this.entries.get(key);
        if (!current || current.check?.token !== token || current.inflight) return undefined;
        const status = transport.errorStatus(error);
        // A missing receipt on a superseded nodeEpoch returns 409 from the owner/hub.
        const nextStatus: RecoveryStatus =
          status === 409 || (status === 404 && this.isStaleEpoch(address))
            ? "stale_epoch"
            : status === 404 && current.receipt === undefined
              ? "missing"
              : current.status === "uncertain"
                ? "uncertain"
                : "unavailable";
        this.entries.set(key, { ...current, status: nextStatus, check: undefined });
        return undefined;
      } finally {
        const after = this.entries.get(key);
        if (after?.check?.token === token) this.entries.set(key, { ...after, check: undefined });
      }
    })();
    this.entries.set(key, { ...startEntry, check: { token, promise } });
    return promise;
  }

  async repeat(address: IntakeAddress): Promise<void> {
    const entry = this.entries.get(keyOf(address));
    if (
      !entry?.command ||
      entry.status === "sending" ||
      entry.status === "stale_epoch" ||
      entry.receipt !== undefined ||
      this.isStaleEpoch(address)
    ) {
      return;
    }
    try {
      await this.sendFrozen(address, entry.command, entry.descriptor);
    } catch {
      // Keep the addressed status available for the next reconciliation.
    }
  }

  dismiss(address: IntakeAddress): void {
    const key = keyOf(address);
    const entry = this.entries.get(key);
    if (!entry) return;
    if (isFinalCloseStatus(entry.status)) {
      this.clearPersisted(address);
      this.entries.delete(key);
    } else {
      this.entries.set(key, { ...entry, hidden: true });
    }
  }

  private async send(
    nodeId: string,
    commandId: string,
    command: FrozenCommand,
    descriptor: CommandDescriptor,
  ): Promise<IntakeReceipt> {
    const previous = this.findAddress(nodeId, commandId);
    if (previous) return this.sendFrozen(previous, command, descriptor);
    const route = this.routeFor(nodeId);
    if (route.kind === "unknown") {
      throw new IntakeRouteError("unknown_node", "Сведения о выбранной машине ещё не получены.");
    }
    return this.sendFrozen({ nodeId, nodeEpoch: route.nodeEpoch, commandId }, command, descriptor);
  }

  private async sendFrozen(
    address: IntakeAddress,
    command: FrozenCommand,
    descriptor?: CommandDescriptor,
  ): Promise<IntakeReceipt> {
    const transport = this.transport;
    if (!transport) throw new Error("Command transport is unavailable");
    const key = keyOf(address);
    const original = this.entries.get(key);
    if (original?.command && !sameFrozenCommand(original.command, command)) {
      throw new Error("Изменённое действие требует нового идентификатора.");
    }
    if (original?.inflight) return original.inflight.promise;
    if (original?.receipt) {
      const receipt = (await this.lookup(address))!;
      this.observe(address, receipt);
      return this.settledReceipt(address) ?? receipt;
    }

    const frozen = original?.command ?? command;
    const frozenDescriptor = original?.descriptor ?? descriptor;
    const abort = new AbortController();
    const waiter = createReceiptWaiter();
    this.entries.set(key, {
      address,
      command: frozen,
      descriptor: frozenDescriptor,
      status: "sending",
      recovering: original?.recovering ?? false,
      hidden: false,
      inflight: waiter,
    });
    this.persist(address);

    const firstLookup = setTimeout(() => void this.reconcile(address), 450);
    const stopWaiting = setTimeout(
      () => waiter.reject(new Error("Ответ на команду задерживается. Идёт проверка статуса на машине.")),
      frozenDescriptor?.receiptTimeoutMs ?? 7500,
    );

    void transport.submit(address, frozen, abort.signal).then(
      (result) => {
        if (this.entries.get(key)?.inflight !== waiter) return;
        try {
          const receipt = validateIntakeReceipt(address, result, {
            operation: frozen.operation,
            descriptor: frozenDescriptor,
          });
          this.observe(address, receipt);
          waiter.resolve(receipt);
        } catch (error) {
          waiter.reject(error);
        }
      },
      (error: unknown) => {
        if (this.entries.get(key)?.inflight === waiter) waiter.reject(error);
      },
    );

    try {
      const receipt = await waiter.promise;
      abort.abort();
      return receipt;
    } catch (error) {
      const entry = this.entries.get(key);
      if (entry && !entry.receipt) {
        const status = transport.errorStatus(error);
        const definiteClientRejection =
          status >= 400 && status < 500 && status !== 404 && status !== 408 && status !== 429;
        if (definiteClientRejection && original === undefined && !entry.recovering && entry.status === "sending") {
          this.entries.delete(key);
          this.clearPersisted(address);
        } else {
          const nextStatus: RecoveryStatus = original?.status === "missing" ? "missing" : "unavailable";
          this.entries.set(key, {
            ...entry,
            status: nextStatus,
            recovering: true,
            inflight: undefined,
            check: undefined,
          });
        }
      }
      if (frozen.operation === "create_peer_invite" && this.entries.has(key)) {
        abort.abort();
        void this.reconcile(address);
      }
      throw error;
    } finally {
      clearTimeout(firstLookup);
      clearTimeout(stopWaiting);
      const current = this.entries.get(key);
      if (current?.inflight === waiter) {
        this.entries.set(key, { ...current, inflight: undefined });
      }
    }
  }

  private observe(address: IntakeAddress, receipt: IntakeReceipt): void {
    const key = keyOf(address);
    const existing = this.entries.get(key);
    if (
      existing?.receipt?.state === "applied" ||
      existing?.receipt?.state === "failed" ||
      this.settledReceipt(address) !== undefined
    ) {
      return;
    }
    const lostInvite = isLostInvite(receipt);
    const recovering = (existing?.recovering ?? false) || lostInvite;
    if (receipt.state === "applied" || receipt.state === "failed") {
      this.remember(address, receipt);
      if (!lostInvite) this.clearPersisted(address);
      if ((receipt.state === "failed" || recovering) && !(existing?.hidden ?? false)) {
        this.entries.set(key, {
          address,
          status: receipt.state,
          descriptor: existing?.descriptor,
          receipt,
          recovering,
          hidden: false,
        });
      } else {
        this.entries.delete(key);
      }
    } else {
      this.entries.set(key, {
        address,
        status: receipt.state,
        descriptor: existing?.descriptor,
        receipt,
        recovering,
        hidden: existing?.hidden ?? false,
      });
    }
  }

  private isStaleEpoch(address: IntakeAddress): boolean {
    const node = this.getNode(address.nodeId);
    return typeof node?.nodeEpoch === "string" && node.nodeEpoch.length > 0 && node.nodeEpoch !== address.nodeEpoch;
  }

  private canUncertainResolve(entry: CommandEntry): boolean {
    return (
      entry.status === "uncertain" &&
      isNonEmptyString(entry.receipt?.deliveryAttemptId) &&
      entry.receipt.targetDeleted !== true &&
      !this.isStaleEpoch(entry.address)
    );
  }

  private sessionLabel(nodeId: string, sessionId: string): string {
    const title = this.getSessionTitle?.(nodeId, sessionId)?.trim();
    return title && title.length > 0 ? title : `задача ${idTail(sessionId)}`;
  }

  private findAddress(nodeId: string, commandId: string): IntakeAddress | undefined {
    for (const { address } of this.entries.values()) {
      if (address.commandId === commandId && address.nodeId === nodeId) return address;
    }
    return this.completed.get(JSON.stringify([nodeId, commandId]))?.address;
  }

  private settledReceipt(address: IntakeAddress): IntakeReceipt | undefined {
    const settled = this.completed.get(JSON.stringify([address.nodeId, address.commandId]));
    return settled && settled.address.nodeEpoch === address.nodeEpoch ? settled.receipt : undefined;
  }

  private remember(address: IntakeAddress, receipt: IntakeReceipt): void {
    this.completed.set(JSON.stringify([address.nodeId, address.commandId]), { address, receipt });
    if (this.completed.size > 128) {
      const oldest = this.completed.keys().next().value;
      if (oldest !== undefined) this.completed.delete(oldest);
    }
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
      this.entries.set(key, {
        address,
        status: "unavailable",
        recovering: true,
        hidden: false,
      });
    }
  }

  private readonly onStorage = (event: StorageEvent): void => {
    if (event.storageArea !== null && event.storageArea !== window.localStorage) return;
    // External localStorage.clear() (key === null) does not prove any command settled.
    if (event.key === null || !event.key.startsWith(prefix)) return;
    if (event.newValue === null) {
      const entry = this.entries.get(event.key);
      if (!entry || entry.inflight) return;
      // Drop cross-tab restored entries and settled/lost-invite entries when another tab
      // clears the shared key, without erasing an unconfirmed frozen body owned by this tab.
      if (!entry.command || (entry.receipt !== undefined && isLostInvite(entry.receipt))) {
        this.entries.delete(event.key);
      }
      return;
    }
    this.restoreAddress(event.key);
    this.refresh();
  };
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
