import { describe, expect, it, vi } from "vitest";
import type { Schemas } from "../../gen/client.js";
import type { ZavodApi } from "../api.js";
import {
  formatSecretRetention,
  formatSecretSourceLabel,
  isSecretFileExpired,
  pruneSelectedSecretIds,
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

  it("prunes expired and removed secret IDs and formats tool output source labels", () => {
    const now = Date.parse("2026-06-02T10:00:00Z");
    const active = [
      makeSecret({ id: "expired-1", expiresAt: "2026-06-02T10:00:00Z" }),
      makeSecret({ id: "live-1", keepUntilDeleted: true, expiresAt: null }),
    ];
    expect(pruneSelectedSecretIds(["expired-1", "live-1", "deleted-1"], active, now)).toEqual([
      "live-1",
    ]);
    expect(formatSecretSourceLabel(makeSecret({ sourceKind: "manual" }))).toBeNull();
    expect(
      formatSecretSourceLabel(
        makeSecret({ sourceKind: "tool_output", sourceRef: "root/t1/c1" }),
      ),
    ).toBe("Из результата инструмента (root/t1/c1)");
  });
});

describe("ComposerStore + SecretFilesStore integration", () => {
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
});
