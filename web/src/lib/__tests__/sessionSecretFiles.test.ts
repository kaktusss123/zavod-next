import { describe, expect, it, vi } from "vitest";
import type { Schemas } from "../../gen/client.js";
import type { ZavodApi } from "../api.js";
import {
  formatSecretRetention,
  formatSecretSourceLabel,
  isSecretFileExpired,
  validateSecretDraft,
  type SecretFile,
} from "../sessionSecretFiles.js";
import { ComposerStore } from "../../stores/composer.svelte.js";

function makeSecret(overrides: Partial<SecretFile> = {}): SecretFile {
  return {
    id: "sec-1",
    sessionId: "sess-1",
    name: "prod-token",
    sourceKind: "manual",
    sizeBytes: 18,
    keepUntilDeleted: false,
    createdAt: "2026-06-01T10:00:00Z",
    expiresAt: "2026-06-02T10:00:00Z",
    ...overrides,
  };
}

describe("sessionSecretFiles helpers", () => {
  it("validates plain metadata name and non-empty value", () => {
    expect(validateSecretDraft("   ", "val")).toEqual({
      ok: false,
      error: "Укажите открытое название ключа.",
    });
    expect(validateSecretDraft("api-key", "")).toEqual({
      ok: false,
      error: "Введите значение секрета.",
    });
    expect(validateSecretDraft("  api-key  ", "secret")).toEqual({
      ok: true,
      name: "api-key",
    });
  });

  it("treats exact expiry boundary as expired and preserves keepUntilDeleted", () => {
    const timed = makeSecret();
    const boundary = Date.parse("2026-06-02T10:00:00Z");
    expect(isSecretFileExpired(timed, boundary - 1)).toBe(false);
    expect(isSecretFileExpired(timed, boundary)).toBe(true);
    expect(formatSecretRetention(timed, boundary - 90 * 60_000)).toBe("Осталось 1 ч 30 мин");
    expect(formatSecretRetention(timed, boundary)).toBe("Истёк");

    const permanent = makeSecret({ keepUntilDeleted: true, expiresAt: null });
    expect(isSecretFileExpired(permanent, boundary + 100_000)).toBe(false);
    expect(formatSecretRetention(permanent, boundary)).toBe("До удаления");
  });

  it("formats tool output source labels", () => {
    expect(formatSecretSourceLabel(makeSecret({ sourceKind: "manual" }))).toBeNull();
    expect(
      formatSecretSourceLabel(
        makeSecret({ sourceKind: "tool_output", sourceRef: "root/t1/c1" }),
      ),
    ).toBe("Из результата инструмента (root/t1/c1)");
  });
});

describe("ComposerStore + SecretFilesStore integration", () => {
  it("refreshes the draft selection, dropping expired and deleted secrets", async () => {
    const clock = vi.spyOn(Date, "now").mockReturnValue(Date.parse("2026-06-02T10:00:00Z"));
    try {
      const composer = new ComposerStore({
        listSecretFiles: vi.fn().mockResolvedValue([
          makeSecret({ id: "expired-1" }),
          makeSecret({ id: "live-1", keepUntilDeleted: true, expiresAt: null }),
        ]),
      } as unknown as ZavodApi);
      const selected = ["expired-1", "live-1", "deleted-1"];
      for (const id of selected) composer.toggleSecretFile("node-1", "sess-1", id);
      expect(composer.getDraft("node-1", "sess-1").selectedSecretFileIds).toEqual(selected);
      await composer.refreshAndPruneSecretFiles("node-1", "sess-1");
      expect(composer.getDraft("node-1", "sess-1").selectedSecretFileIds).toEqual(["live-1"]);
    } finally {
      clock.mockRestore();
    }
  });

  it("creates, selects, submits secretFileIds, clears selection after confirm, and never writes secret bytes to storage", async () => {
    const secretVal = "BROWSER_SECRET_VALUE_MUST_NOT_PERSIST_999";
    const stored: SecretFile[] = [];
    const submitCalls: Schemas["SubmitInputRequest"][] = [];

    const api = {
      listSecretFiles: vi.fn(async () => [...stored]),
      createSecretFile: vi.fn(async (_nodeId, sessionId, body) => {
        const id = body.secretId ?? "sec-new";
        stored.push(
          makeSecret({
            id,
            sessionId,
            name: body.name,
            keepUntilDeleted: Boolean(body.keepUntilDeleted),
            expiresAt: body.keepUntilDeleted ? null : "2099-06-02T10:00:00Z",
          }),
        );
        return {
          nodeId: "node-1",
          nodeEpoch: "ep-1",
          commandId: "cmd-1",
          operation: "create_secret_file",
          state: "applied",
          replayed: false,
          sessionId,
          resultId: id,
        };
      }),
      updateSecretFileRetention: vi.fn(async (_nodeId, _sessionId, secretId, keepUntilDeleted) => {
        const idx = stored.findIndex((s) => s.id === secretId);
        if (idx >= 0) {
          stored[idx] = {
            ...stored[idx],
            keepUntilDeleted,
            expiresAt: keepUntilDeleted ? null : "2099-06-02T10:00:00Z",
          };
        }
        return {
          nodeId: "node-1",
          nodeEpoch: "ep-1",
          commandId: "cmd-2",
          operation: "update_secret_file",
          state: "applied",
          replayed: false,
          resultId: secretId,
        };
      }),
      deleteSecretFile: vi.fn(async (_nodeId, _sessionId, secretId) => {
        const idx = stored.findIndex((s) => s.id === secretId);
        if (idx >= 0) stored.splice(idx, 1);
        return {
          nodeId: "node-1",
          nodeEpoch: "ep-1",
          commandId: "cmd-3",
          operation: "delete_secret_file",
          state: "applied",
          replayed: false,
          resultId: secretId,
        };
      }),
      submitInput: vi.fn(async (_nodeId, _sessionId, commandId, body) => {
        submitCalls.push(body);
        return {
          commandId,
          mode: body.mode,
          accepted: true,
          replayed: false,
          deliveryAttemptId: "att-1",
          deliveryState: "delivered",
        };
      }),
    } as unknown as ZavodApi;

    let seq = 0;
    const composer = new ComposerStore(api, () => `id-${++seq}`);

    const createdId = await composer.secretFiles.create("node-1", "sess-1", {
      name: "deploy-key",
      value: secretVal,
      keepUntilDeleted: false,
    });
    expect(createdId).toBe("id-1");
    expect(composer.secretFiles.getState("node-1", "sess-1").items).toHaveLength(1);

    // Toggle retention to keepUntilDeleted=true.
    const updated = await composer.secretFiles.setKeepUntilDeleted(
      "node-1",
      "sess-1",
      createdId!,
      true,
    );
    expect(updated).toBe(true);
    expect(composer.secretFiles.getState("node-1", "sess-1").items[0]?.keepUntilDeleted).toBe(true);

    // Select secret and submit input with empty text (secret reference alone is valid input).
    composer.toggleSecretFile("node-1", "sess-1", createdId!);
    expect(composer.getDraft("node-1", "sess-1").selectedSecretFileIds).toEqual([createdId]);

    await composer.submitInput("node-1", "sess-1", "send");
    expect(submitCalls).toHaveLength(1);
    expect(submitCalls[0]).toEqual({
      mode: "send",
      text: "",
      secretFileIds: [createdId],
    });
    expect(composer.getDraft("node-1", "sess-1").selectedSecretFileIds).toEqual([]);

    // Verify browser storage never contains secret value.
    if (typeof window !== "undefined") {
      for (let i = 0; i < window.localStorage.length; i++) {
        const k = window.localStorage.key(i)!;
        expect(k).not.toContain(secretVal);
        expect(window.localStorage.getItem(k) ?? "").not.toContain(secretVal);
      }
    }

    // Delete secret removes it from store.
    const removed = await composer.secretFiles.remove("node-1", "sess-1", createdId!);
    expect(removed).toBe(true);
    expect(composer.secretFiles.getState("node-1", "sess-1").items).toHaveLength(0);
  });

  it("drops stale in-flight refresh responses after remove or clearSession and supports idempotent retry IDs", async () => {
    let resolveStaleRefresh!: (items: SecretFile[]) => void;
    let resolveClearRefresh!: (items: SecretFile[]) => void;
    const itemA = makeSecret({ id: "sec-a", name: "token-a", expiresAt: "2099-06-02T10:00:00Z" });
    const createCalls: Array<{ secretId?: string; commandId?: string }> = [];

    const api = {
      listSecretFiles: vi
        .fn()
        .mockResolvedValueOnce([itemA])
        .mockImplementationOnce(
          () =>
            new Promise<SecretFile[]>((resolve) => {
              resolveStaleRefresh = resolve;
            }),
        )
        .mockImplementationOnce(
          () =>
            new Promise<SecretFile[]>((resolve) => {
              resolveClearRefresh = resolve;
            }),
        )
        .mockResolvedValue([itemA]),
      deleteSecretFile: vi.fn(async () => ({
        nodeId: "node-1",
        nodeEpoch: "ep-1",
        commandId: "cmd-del",
        operation: "delete_secret_file",
        state: "applied",
        replayed: false,
      })),
      createSecretFile: vi.fn(async (_nodeId, _sessionId, body, commandId) => {
        createCalls.push({ secretId: body.secretId, commandId });
        if (createCalls.length === 1) {
          throw new Error("network timeout");
        }
        return {
          nodeId: "node-1",
          nodeEpoch: "ep-1",
          commandId,
          operation: "create_secret_file",
          state: "applied",
          replayed: false,
          resultId: body.secretId,
        };
      }),
    } as unknown as ZavodApi;

    const composer = new ComposerStore(api);
    await composer.secretFiles.refresh("node-1", "sess-1");
    expect(composer.secretFiles.getState("node-1", "sess-1").items.map((i) => i.id)).toEqual([
      "sec-a",
    ]);

    // Start refresh while removing sec-a -> remove completes first, then stale refresh settles.
    const staleRefreshPromise = composer.secretFiles.refresh("node-1", "sess-1");
    const removed = await composer.secretFiles.remove("node-1", "sess-1", "sec-a");
    expect(removed).toBe(true);
    expect(composer.secretFiles.getState("node-1", "sess-1").items).toEqual([]);

    resolveStaleRefresh([itemA]);
    const staleResult = await staleRefreshPromise;
    expect(staleResult).toBeNull();
    expect(composer.secretFiles.getState("node-1", "sess-1").items).toEqual([]);

    // In-flight refresh settling after clearSession must never resurrect session state.
    const clearRefreshPromise = composer.secretFiles.refresh("node-1", "sess-1");
    composer.secretFiles.clearSession("node-1", "sess-1");
    resolveClearRefresh([itemA]);
    expect(await clearRefreshPromise).toBeNull();
    expect(composer.secretFiles.getState("node-1", "sess-1").loaded).toBe(false);
    expect(composer.secretFiles.getState("node-1", "sess-1").items).toEqual([]);

    // Explicit (secretId, commandId) allows idempotent retry across failure.
    const failed = await composer.secretFiles.create("node-1", "sess-1", {
      name: "retry-key",
      value: "s3cr3t",
      keepUntilDeleted: true,
      secretId: "sec-fixed",
      commandId: "cmd-fixed",
    });
    expect(failed).toBeNull();
    const succeeded = await composer.secretFiles.create("node-1", "sess-1", {
      name: "retry-key",
      value: "s3cr3t",
      keepUntilDeleted: true,
      secretId: "sec-fixed",
      commandId: "cmd-fixed",
    });
    expect(succeeded).toBe("sec-fixed");
    expect(createCalls).toEqual([
      { secretId: "sec-fixed", commandId: "cmd-fixed" },
      { secretId: "sec-fixed", commandId: "cmd-fixed" },
    ]);
  });
});
