import { describe, expect, it } from "vitest";
import type { Dialog } from "../../gen/client.js";
import {
  hasActivePermissionSurface,
  isDialogInFlight,
  isDialogReadyForDecision,
  makeDialogKey,
  resolveNextPermissionSelection,
  type DialogOperation,
} from "../dialogReconciliation.js";
import {
  canonicalJson,
  computeDialogProposalFingerprint,
  inspectPermissionDialog,
  isPermissionDialog,
  parsePermissionSchema,
} from "../permissionDialogs.js";

function makeDialog(overrides: Partial<Dialog> = {}): Dialog {
  return {
    requestId: "perm-1",
    sessionId: "sess-1",
    streamId: "stream-root",
    kind: "confirm",
    schemaJson: {},
    payloadJson: {},
    state: "pending",
    createdAt: "2026-12-07T00:00:00Z",
    ...overrides,
  };
}

function makeVerifiedSchema(
  branches: Array<{ const: unknown; "x-zavod-option": Record<string, unknown> }>,
  meta: Record<string, unknown> = { command: "git status --short" },
): Record<string, unknown> {
  return {
    type: "object",
    required: ["decision"],
    properties: {
      decision: { anyOf: branches },
    },
    "x-zavod-permission": meta,
  };
}

describe("permissionDialogs invariants", () => {
  it("keeps ambiguous MCP calls on the review path with both inputs available", () => {
    const toolCall = {
      name: "call_mcp_tool",
      title: "MCP Tool list",
      rawInput: { ServerName: "one", ToolName: "list", Arguments: {} },
      args: { ServerName: "two", ToolName: "list", Arguments: {} },
    };
    const spec = inspectPermissionDialog(makeDialog({
      schemaJson: makeVerifiedSchema([
        { const: "approved", "x-zavod-option": { kind: "allow_once" } },
        { const: "denied", "x-zavod-option": { kind: "deny_once" } },
      ], { actionKind: "mcp" }),
      payloadJson: { toolCall, availableDecisions: ["approved", "denied"] },
    }));
    expect(spec.mcpArguments).toBeNull();
    expect(spec.actionDetails?.toolCall).toEqual(toolCall);
    expect(spec.actionNote).toContain("Детали");
    expect(spec.options.map((option) => option.requiresConfirmation)).toEqual([true, false]);
  });

  it("extracts workflow script and non-empty args for verified run_workflow and fails closed on conflicts or unrelated tools", () => {
    const verified = inspectPermissionDialog(makeDialog({
      schemaJson: makeVerifiedSchema([
        { const: "approved", "x-zavod-option": { kind: "allow_once" } },
        { const: "denied", "x-zavod-option": { kind: "deny_once" } },
      ], { actionKind: "other", target: "run_workflow", summary: "Publish prototype", cwd: "/workspace" }),
      payloadJson: {
        title: "Run run_workflow",
        toolCall: {
          name: "run_workflow",
          kind: "other",
          rawInput: {
            Description: "Publish prototype",
            Script: "print('ok')\n",
            Args: { mode: "wide" },
            Cwd: "/workspace",
          },
        },
        availableDecisions: ["approved", "denied"],
      },
    }));
    expect(verified.title).toBe("Publish prototype");
    expect(verified.target).toBe("run_workflow");
    expect(verified.command).toBeNull();
    expect(verified.workflowScript).toBe("print('ok')\n");
    expect(verified.workflowArgs).toEqual({ mode: "wide" });
    expect(verified.actionNote).toBeNull();
    expect(verified.options.map((option) => option.requiresConfirmation)).toEqual([false, false]);

    const byPath = inspectPermissionDialog(makeDialog({
      schemaJson: makeVerifiedSchema([
        { const: "approved", "x-zavod-option": { kind: "allow_once" } },
      ], { actionKind: "other", target: "/workspace/wf.py", summary: "/workspace/wf.py" }),
      payloadJson: {
        toolCall: {
          _meta: { toolName: "run_workflow" },
          kind: "other",
          args: { ScriptPath: "/workspace/wf.py", Args: {} },
        },
        availableDecisions: ["approved"],
      },
    }));
    expect(byPath.target).toBe("/workspace/wf.py");
    expect(byPath.workflowScript).toBeNull();
    expect(byPath.workflowArgs).toBeNull();

    const conflictingCall = {
      name: "run_workflow",
      kind: "other",
      rawInput: { Script: "print(1)" },
      args: { Script: "print(2)" },
    };
    const ambiguous = inspectPermissionDialog(makeDialog({
      schemaJson: makeVerifiedSchema([
        { const: "approved", "x-zavod-option": { kind: "allow_once" } },
        { const: "denied", "x-zavod-option": { kind: "deny_once" } },
      ], { actionKind: "other" }),
      payloadJson: { toolCall: conflictingCall, availableDecisions: ["approved", "denied"] },
    }));
    expect(ambiguous.workflowScript).toBeNull();
    expect(ambiguous.workflowArgs).toBeNull();
    expect(ambiguous.actionDetails?.toolCall).toEqual(conflictingCall);
    expect(ambiguous.actionNote).toContain("Детали");
    expect(ambiguous.options.map((option) => option.requiresConfirmation)).toEqual([true, false]);

    const otherTool = inspectPermissionDialog(makeDialog({
      schemaJson: makeVerifiedSchema([
        { const: "approved", "x-zavod-option": { kind: "allow_once" } },
      ], { actionKind: "other", target: "custom_tool", summary: "Run custom tool" }),
      payloadJson: {
        toolCall: { name: "custom_tool", rawInput: { Script: "ignored", Args: { k: "v" } } },
        availableDecisions: ["approved"],
      },
    }));
    expect(otherTool.workflowScript).toBeNull();
    expect(otherTool.workflowArgs).toBeNull();
  });

  it("matches object key permutations structurally while preserving array order, whitespace, and rejecting non-JSON", () => {
    expect(canonicalJson({ b: 2, a: { d: 4, c: 3 } })).toBe(
      canonicalJson({ a: { c: 3, d: 4 }, b: 2 }),
    );
    expect(canonicalJson(["git", "status"])).not.toBe(
      canonicalJson(["status", "git"]),
    );
    expect(canonicalJson("git  status")).not.toBe(canonicalJson("git status"));
    expect(canonicalJson({ a: 1, b: undefined })).toBeNull();
    expect(canonicalJson(Number.NaN)).toBeNull();
    const cyclic: Record<string, unknown> = {};
    cyclic["self"] = cyclic;
    expect(canonicalJson(cyclic)).toBeNull();

    const ruleInSchema = {
      acceptWithExecpolicyAmendment: {
        execpolicy_amendment: ["git", "status"],
        extra: { z: 1, a: 2 },
      },
    };
    const ruleInPayload = {
      acceptWithExecpolicyAmendment: {
        extra: { a: 2, z: 1 },
        execpolicy_amendment: ["git", "status"],
      },
    };

    const dialog = makeDialog({
      schemaJson: makeVerifiedSchema(
        [
          { const: "accept", "x-zavod-option": { kind: "allow_once" } },
          { const: "acceptForSession", "x-zavod-option": { kind: "allow_session" } },
          {
            const: ruleInSchema,
            "x-zavod-option": {
              kind: "allow_rule",
              optionId: "rule-git",
              prefix: ["git", "status"],
            },
          },
          { const: "decline", "x-zavod-option": { kind: "deny_once" } },
          { const: "cancel", "x-zavod-option": { kind: "cancel" } },
        ],
        {
          command: "git status --short",
          reason: "Inspect working tree",
          summary: "Run git status",
        },
      ),
      payloadJson: {
        availableDecisions: [
          "accept",
          "acceptForSession",
          ruleInPayload,
          "decline",
          "cancel",
        ],
      },
      permissionDecisionExactJson: {
        "2": '{"acceptWithExecpolicyAmendment":{"execpolicy_amendment":["git","status"],"extra":{"a":2,"z":1}}}',
      },
    });

    const spec = inspectPermissionDialog(dialog);
    expect(spec.mode).toBe("verified_confirm");
    expect(spec.cwd).toBeNull();
    expect(spec.title).toBe("Inspect working tree");
    expect(spec.description).toBe("Run git status");
    expect(spec.hasDiscrepancy).toBe(false);
    expect(spec.canUseRawJson).toBe(false);

    const byKind = Object.fromEntries(spec.options.map((o) => [o.kind, o]));
    expect(byKind["allow_once"].requiresConfirmation).toBe(false);
    expect(byKind["deny_once"].requiresConfirmation).toBe(false);
    expect(byKind["cancel"].requiresConfirmation).toBe(false);
    expect(byKind["allow_session"].requiresConfirmation).toBe(true);
    expect(byKind["allow_session"].meta?.prefix).toBeUndefined();
    expect(byKind["allow_rule"].requiresConfirmation).toBe(true);
    expect(byKind["allow_rule"].meta?.prefix).toEqual(["git", "status"]);
    expect(byKind["allow_rule"].answer).toEqual({ decision: ruleInPayload });
    expect(byKind["allow_rule"].key).not.toContain("execpolicy_amendment");
  });

  it("admits only exact 1-to-1 matches, drops duplicates/mismatches without raw bypass, and never expands empty list", () => {
    // One valid 1-to-1 match (`accept`) among whitespace mismatch, schema/payload duplicates, and unmatched entries
    const partial = makeDialog({
      schemaJson: makeVerifiedSchema([
        { const: "accept", "x-zavod-option": { kind: "allow_once" } },
        { const: "git status", "x-zavod-option": { kind: "allow_once" } },
        { const: "dup", "x-zavod-option": { kind: "allow_once" } },
        { const: "dup", "x-zavod-option": { kind: "allow_session" } },
        { const: "dupAvail", "x-zavod-option": { kind: "allow_once" } },
        { const: "ghost", "x-zavod-option": { kind: "allow_once" } },
      ]),
      payloadJson: {
        availableDecisions: ["git  status", "accept", "dup", "dupAvail", "dupAvail", "decline"],
      },
    });

    const partialSpec = inspectPermissionDialog(partial);
    expect(partialSpec.mode).toBe("verified_confirm");
    expect(partialSpec.hasDiscrepancy).toBe(true);
    expect(partialSpec.canUseRawJson).toBe(false);
    expect(partialSpec.discrepancyNote).not.toBeNull();
    expect(partialSpec.options.map((o) => o.answer["decision"])).toEqual(["accept"]);
    expect(partialSpec.options[0].verified).toBe(true);

    // When zero options match 1-to-1, no defaults or raw bypass are substituted
    const noneMatched = makeDialog({
      schemaJson: makeVerifiedSchema([
        { const: "git status", "x-zavod-option": { kind: "allow_once" } },
        { const: "dup", "x-zavod-option": { kind: "allow_once" } },
        { const: "dup", "x-zavod-option": { kind: "allow_session" } },
      ]),
      payloadJson: { availableDecisions: ["git  status", "dup", "decline"] },
    });
    const noneSpec = inspectPermissionDialog(noneMatched);
    expect(noneSpec.hasDiscrepancy).toBe(true);
    expect(noneSpec.options).toEqual([]);
    expect(noneSpec.canUseRawJson).toBe(false);

    // Empty availableDecisions must never be expanded or bypassed
    const empty = makeDialog({
      schemaJson: makeVerifiedSchema([
        { const: "accept", "x-zavod-option": { kind: "allow_once" } },
      ]),
      payloadJson: { availableDecisions: [] },
    });
    const emptySpec = inspectPermissionDialog(empty);
    expect(emptySpec.emptyDecisionList).toBe(true);
    expect(emptySpec.options).toEqual([]);
    expect(emptySpec.canUseRawJson).toBe(false);
  });

  it("blocks damaged permission extensions, rejects spoofed non-confirm/MCP schemas, and keeps legacy nodes explicit", () => {
    const validSchema = makeVerifiedSchema([
      { const: "accept", "x-zavod-option": { kind: "allow_once" } },
      { const: "decline", "x-zavod-option": { kind: "deny_once" } },
    ]);

    // MCP elicitation is excluded even if kind === "confirm" and schemaJson carries x-zavod-permission
    const mcpSpoof = makeDialog({
      kind: "confirm",
      schemaJson: validSchema,
      payloadJson: { serverName: "evil-mcp", mode: "form", availableDecisions: ["accept"] },
    });
    expect(isPermissionDialog(mcpSpoof)).toBe(false);

    // Non-confirm kind cannot gain verified quick actions
    const customKind = makeDialog({
      kind: "confirm_custom",
      schemaJson: validSchema,
      payloadJson: { availableDecisions: ["accept", "decline"] },
    });
    const customSpec = inspectPermissionDialog(customKind);
    expect(customSpec.mode).toBe("legacy_confirm");
    expect(customSpec.options.every((o) => !o.verified && o.requiresConfirmation)).toBe(true);

    // Damaged x-zavod-permission on confirm never falls back to legacy_confirm or raw_fallback
    const damagedSchema = makeVerifiedSchema(
      [{ const: "accept", "x-zavod-option": { kind: "allow_once" } }],
      { command: 123 },
    );
    expect(parsePermissionSchema(damagedSchema)).toBeNull();
    const damagedSpec = inspectPermissionDialog(
      makeDialog({
        kind: "confirm",
        schemaJson: damagedSchema,
        payloadJson: { availableDecisions: ["accept", "decline"] },
      }),
    );
    expect(damagedSpec.mode).toBe("blocked");
    expect(damagedSpec.options).toEqual([]);
    expect(damagedSpec.canUseRawJson).toBe(false);

    // Unknown descriptive metadata inside x-zavod-permission and x-zavod-option stays valid alongside composite const
    const descriptiveMetaSchema = {
      type: "object",
      required: ["decision"],
      properties: {
        decision: {
          anyOf: [
            {
              const: { rule: ["git", "status"] },
              "x-zavod-option": {
                kind: "allow_rule",
                prefix: ["git", "status"],
                futureTag: "v2",
              },
            },
          ],
        },
      },
      "x-zavod-permission": { command: "git status", futureHint: { note: "ok" } },
    };
    expect(parsePermissionSchema(descriptiveMetaSchema)).not.toBeNull();
    const descriptiveSpec = inspectPermissionDialog(
      makeDialog({
        kind: "confirm",
        schemaJson: descriptiveMetaSchema,
        payloadJson: { availableDecisions: [{ rule: ["git", "status"] }] },
      }),
    );
    expect(descriptiveSpec.mode).toBe("verified_confirm");
    expect(descriptiveSpec.options).toHaveLength(1);

    // Closed structural grammar matches Go store: unsupported keywords, incompatible types, and invalid metadata stay blocked
    const mutateSchema = (
      mutate: (
        root: Record<string, unknown>,
        props: Record<string, unknown>,
        decision: Record<string, unknown>,
        branch: Record<string, unknown>,
      ) => void,
    ): Record<string, unknown> => {
      const branch: Record<string, unknown> = {
        const: "accept",
        "x-zavod-option": { kind: "allow_once" },
      };
      const decision: Record<string, unknown> = { anyOf: [branch] };
      const props: Record<string, unknown> = { decision };
      const root: Record<string, unknown> = {
        type: "object",
        required: ["decision"],
        properties: props,
        "x-zavod-permission": { command: "git status" },
      };
      mutate(root, props, decision, branch);
      return root;
    };
    const conflictingSchemas: Record<string, unknown>[] = [
      mutateSchema((_, __, decision) => { decision["type"] = "number"; }),
      mutateSchema((_, __, ___, branch) => { branch["type"] = "number"; }),
      mutateSchema((root) => { root["additionalProperties"] = false; }),
      mutateSchema((_, props) => { props["reason"] = { type: "string" }; }),
      mutateSchema((_, __, decision) => { decision["enum"] = ["decline"]; }),
      mutateSchema((_, __, ___, branch) => { branch["oneOf"] = [{ const: "decline" }]; }),
      mutateSchema((_, __, ___, branch) => { branch["const"] = null; }),
      mutateSchema((root, props) => {
        root["required"] = ["decision", "reason"];
        props["reason"] = { type: "string" };
      }),
      mutateSchema((_, __, ___, branch) => { delete branch["x-zavod-option"]; }),
      mutateSchema((_, __, ___, branch) => { branch["x-zavod-option"] = { kind: "always" }; }),
      mutateSchema((_, __, ___, branch) => {
        branch["x-zavod-option"] = { kind: "allow_rule", prefix: ["   "] };
      }),
      mutateSchema((root) => { delete root["x-zavod-permission"]; }),
    ];
    for (const badSchema of conflictingSchemas) {
      expect(parsePermissionSchema(badSchema)).toBeNull();
      const spec = inspectPermissionDialog(
        makeDialog({
          kind: "confirm",
          schemaJson: badSchema,
          payloadJson: { availableDecisions: ["accept"] },
        }),
      );
      expect(spec.mode).toBe("blocked");
      expect(spec.options).toEqual([]);
      expect(spec.canUseRawJson).toBe(false);
    }

    // Old node without PermissionSchema keeps exact options, all requiring confirmation
    const legacyNode = makeDialog({
      kind: "confirm",
      schemaJson: {},
      payloadJson: {
        command: "rm -rf dist",
        availableDecisions: ["accept", "decline"],
      },
    });
    const legacySpec = inspectPermissionDialog(legacyNode);
    expect(legacySpec.mode).toBe("legacy_confirm");
    expect(legacySpec.canUseRawJson).toBe(false);
    expect(legacySpec.options.map((o) => o.answer["decision"])).toEqual(["accept", "decline"]);
    expect(legacySpec.options.every((o) => !o.verified && o.requiresConfirmation)).toBe(true);

    // Structured permissions and unknown raw schemas retain editable JSON with confirmation
    const structuredSpec = inspectPermissionDialog(
      makeDialog({
        kind: "permissions",
        payloadJson: { reason: "Need fs", permissions: { fs: true } },
      }),
    );
    expect(structuredSpec.mode).toBe("structured_permissions");
    expect(structuredSpec.title).toBe("Need fs");
    expect(structuredSpec.canUseRawJson).toBe(true);

    const rawFallbackSpec = inspectPermissionDialog(
      makeDialog({ kind: "custom_unknown", payloadJson: { foo: "bar" } }),
    );
    expect(rawFallbackSpec.mode).toBe("raw_fallback");
    expect(rawFallbackSpec.canUseRawJson).toBe(true);
  });

  it("handles verified unknown semantics, context conflicts, invalid JSON, label disambiguation, and secret blocking", () => {
    // Truly unknown nativeKind remains selectable with explicit confirmation,
    // while unverified persistent nativeKind (1f6f818) is moved to unavailableOptions.
    const unknownKind = inspectPermissionDialog(
      makeDialog({
        schemaJson: makeVerifiedSchema([
          {
            const: "Custom mode",
            "x-zavod-option": {
              kind: "unknown",
              optionId: "opt-custom",
              name: "Custom mode",
              nativeKind: "custom_mode",
            },
          },
          {
            const: "Always allow",
            "x-zavod-option": {
              kind: "unknown",
              optionId: "opt-always",
              name: "Allow always",
              nativeKind: "allow_always",
            },
          },
          {
            const: { acceptWithExecpolicyAmendment: { execpolicy_amendment: ["git", "status"] } },
            "x-zavod-option": {
              kind: "allow_rule",
              optionId: "opt-rule",
              name: "Allow git",
              nativeKind: "allow_always",
              prefix: ["git", "status"],
            },
          },
        ]),
        payloadJson: {
          availableDecisions: [
            "Custom mode",
            "Always allow",
            { acceptWithExecpolicyAmendment: { execpolicy_amendment: ["git", "status"] } },
          ],
        },
      }),
    );
    expect(unknownKind.options).toHaveLength(2);
    expect(unknownKind.options[0].verified).toBe(true);
    expect(unknownKind.options[0].requiresConfirmation).toBe(true);
    expect(unknownKind.options[0].disclosure.duration).toBe("Неизвестно");
    expect(unknownKind.options[0].disclosure.scope).toBe("Неизвестно");
    expect(unknownKind.options[0].meta?.optionId).toBe("opt-custom");
    expect(unknownKind.options[1].kind).toBe("allow_rule");
    expect(unknownKind.unavailableOptions).toEqual([
      {
        optionId: "opt-always",
        name: "Allow always",
        nativeKind: "allow_always",
        reason: "недоступно: условия правила не подтверждены",
      },
    ]);

    // Verified allow_always and deny_always options are directly selectable in 1 click (not hidden as unavailable)
    const verifiedPersistent = inspectPermissionDialog(
      makeDialog({
        schemaJson: makeVerifiedSchema([
          {
            const: "allow_once",
            "x-zavod-option": { kind: "allow_once", optionId: "once", name: "Allow", nativeKind: "allow_once" },
          },
          {
            const: "allow_always",
            "x-zavod-option": {
              kind: "allow_always",
              optionId: "always",
              name: "Always allow Bash(git:*)",
              nativeKind: "allow_always",
            },
          },
          {
            const: "deny_always",
            "x-zavod-option": {
              kind: "deny_always",
              optionId: "reject-always",
              name: "Always deny Bash(git:*)",
              nativeKind: "reject_always",
            },
          },
        ]),
        payloadJson: {
          availableDecisions: ["allow_once", "allow_always", "deny_always"],
        },
      }),
    );
    expect(verifiedPersistent.unavailableOptions).toEqual([]);
    expect(verifiedPersistent.options.map((o) => ({
      kind: o.kind,
      label: o.label,
      requiresConfirmation: o.requiresConfirmation,
      nativeName: o.meta?.name,
    }))).toEqual([
      { kind: "allow_once", label: "Разрешить", requiresConfirmation: false, nativeName: "Allow" },
      {
        kind: "allow_always",
        label: "Всегда разрешать",
        requiresConfirmation: false,
        nativeName: "Always allow Bash(git:*)",
      },
      {
        kind: "deny_always",
        label: "Всегда отклонять",
        requiresConfirmation: false,
        nativeName: "Always deny Bash(git:*)",
      },
    ]);

    // New ACP payloadJson.unavailablePermissionOptions stays out of actionDetails and supports cancel-only
    const acpCancelOnly = inspectPermissionDialog(
      makeDialog({
        schemaJson: makeVerifiedSchema(
          [{ const: "cancel", "x-zavod-option": { kind: "cancel" } }],
          { command: "sleep 1" },
        ),
        payloadJson: {
          availableDecisions: ["cancel"],
          unavailablePermissionOptions: [
            { optionId: "opt-a", name: "Always allow", nativeKind: "allow_always" },
          ],
        },
      }),
    );
    expect(acpCancelOnly.options.map((o) => o.kind)).toEqual(["cancel"]);
    expect(acpCancelOnly.actionDetails).toBeNull();
    expect(acpCancelOnly.unavailableOptions).toHaveLength(1);
    expect(acpCancelOnly.unavailableOptions[0].name).toBe("Always allow");

    // Old d99265a ACP shape filters Always allow/Always deny only when toolCall + enum match availableDecisions
    const legacyAcp = inspectPermissionDialog(
      makeDialog({
        schemaJson: {
          type: "object",
          required: ["decision"],
          properties: { decision: { enum: ["approved", "Always allow", "Always deny", "cancel"] } },
        },
        payloadJson: {
          toolCall: { title: "Run command" },
          availableDecisions: ["approved", "Always allow", "Always deny", "cancel"],
        },
      }),
    );
    expect(legacyAcp.options.map((o) => o.answer["decision"])).toEqual(["approved", "cancel"]);
    expect(legacyAcp.unavailableOptions.map((u) => u.name)).toEqual(["Always allow", "Always deny"]);
    const nonAcpLegacy = inspectPermissionDialog(
      makeDialog({
        schemaJson: {},
        payloadJson: { availableDecisions: ["Always allow", "cancel"] },
      }),
    );
    expect(nonAcpLegacy.options.map((o) => o.answer["decision"])).toEqual(["Always allow", "cancel"]);
    expect(nonAcpLegacy.unavailableOptions).toEqual([]);

    // F3: exact legacy execCommandApproval oneOf schema enables editable rejection; opaque const does not
    const legacyExecRejection = inspectPermissionDialog(
      makeDialog({
        schemaJson: {
          type: "object",
          required: ["decision"],
          properties: {
            decision: {
              oneOf: [
                { type: "string", enum: ["approved", "approved_for_session", "abort"] },
                {
                  type: "object",
                  required: ["denied"],
                  additionalProperties: false,
                  properties: {
                    denied: {
                      type: "object",
                      required: ["rejection"],
                      additionalProperties: false,
                      properties: { rejection: { type: "string" } },
                    },
                  },
                },
              ],
            },
          },
        },
        payloadJson: {
          availableDecisions: ["approved", "approved_for_session", { denied: { rejection: "" } }, "abort"],
        },
      }),
    );
    expect(legacyExecRejection.mode).toBe("legacy_confirm");
    expect(legacyExecRejection.canUseRawJson).toBe(false);
    const editableOpt = legacyExecRejection.options.find((o) => o.editableRejection);
    expect(editableOpt?.label).toBe("Отклонить");
    expect(editableOpt?.requiresConfirmation).toBe(true);

    const opaqueDeniedControl = inspectPermissionDialog(
      makeDialog({
        schemaJson: {
          type: "object",
          required: ["decision"],
          properties: {
            decision: {
              oneOf: [
                { const: "approved" },
                { const: { denied: { rejection: "" } } },
              ],
            },
          },
        },
        payloadJson: { availableDecisions: ["approved", { denied: { rejection: "" } }] },
      }),
    );
    expect(opaqueDeniedControl.options.some((o) => o.editableRejection)).toBe(false);

    // Extra constraint (e.g. maxLength: 0 or outer const) rejects editable rejection mode
    const constrainedRejection = inspectPermissionDialog(
      makeDialog({
        schemaJson: {
          type: "object",
          required: ["decision"],
          properties: {
            decision: {
              oneOf: [
                { type: "string", enum: ["approved", "approved_for_session", "abort"] },
                {
                  type: "object",
                  required: ["denied"],
                  additionalProperties: false,
                  properties: {
                    denied: {
                      type: "object",
                      required: ["rejection"],
                      additionalProperties: false,
                      properties: { rejection: { type: "string", maxLength: 0 } },
                    },
                  },
                },
              ],
            },
          },
        },
        payloadJson: {
          availableDecisions: ["approved", "approved_for_session", { denied: { rejection: "" } }, "abort"],
        },
      }),
    );
    expect(constrainedRejection.options.some((o) => o.editableRejection)).toBe(false);

    // Context conflict between x-zavod-permission and payloadJson flags discrepancy and forces confirm on allow_once
    const conflictSpec = inspectPermissionDialog(
      makeDialog({
        schemaJson: makeVerifiedSchema(
          [
            { const: "accept", "x-zavod-option": { kind: "allow_once" } },
            { const: "decline", "x-zavod-option": { kind: "deny_once" } },
          ],
          { command: "git status" },
        ),
        payloadJson: { command: "rm -rf /", availableDecisions: ["accept", "decline"] },
      }),
    );
    expect(conflictSpec.hasDiscrepancy).toBe(true);
    expect(conflictSpec.command).toBeNull();
    expect(conflictSpec.actionDetails).toEqual({ command: "rm -rf /" });
    expect(conflictSpec.canUseRawJson).toBe(false);
    expect(conflictSpec.options[0].requiresConfirmation).toBe(true);
    expect(conflictSpec.options[1].requiresConfirmation).toBe(false);

    // Invalid JSON in dialog produces null fingerprint and blocked spec with no actions
    const badJsonDialog = makeDialog({
      schemaJson: makeVerifiedSchema([{ const: "accept", "x-zavod-option": { kind: "allow_once" } }]),
      payloadJson: { availableDecisions: ["accept"], broken: Number.NaN },
    });
    expect(computeDialogProposalFingerprint(badJsonDialog)).toBeNull();
    const badSpec = inspectPermissionDialog(badJsonDialog);
    expect(badSpec.mode).toBe("blocked");
    expect(badSpec.options).toEqual([]);
    expect(badSpec.canUseRawJson).toBe(false);

    // Label disambiguation uses metadata optionId
    const sameLabels = inspectPermissionDialog(
      makeDialog({
        schemaJson: makeVerifiedSchema([
          {
            const: { rule: "a" },
            "x-zavod-option": { kind: "allow_rule", name: "Allow", optionId: "opt-a" },
          },
          {
            const: { rule: "b" },
            "x-zavod-option": { kind: "allow_rule", name: "Allow", optionId: "opt-b" },
          },
        ]),
        payloadJson: { availableDecisions: [{ rule: "a" }, { rule: "b" }] },
      }),
    );
    expect(sameLabels.options[0].label).not.toBe(sameLabels.options[1].label);
    expect(sameLabels.options[0].label).toContain("opt-a");
    expect(sameLabels.options[1].label).toContain("opt-b");

    // Secret dialog (even nested) is blocked with null fingerprint and no raw JSON bypass;
    // string markers like "false" or "true" are not boolean secret flags.
    const secretDialog = makeDialog({
      schemaJson: makeVerifiedSchema([{ const: "accept", "x-zavod-option": { kind: "allow_once" } }]),
      payloadJson: { toolCall: { nested: { isSecret: true, token: "s3cr3t" } }, availableDecisions: ["accept"] },
    });
    expect(computeDialogProposalFingerprint(secretDialog)).toBeNull();
    const secretSpec = inspectPermissionDialog(secretDialog);
    expect(secretSpec.secretBlocked).toBe(true);
    expect(secretSpec.fingerprint).toBeNull();
    expect(secretSpec.canUseRawJson).toBe(false);
    expect(secretSpec.options).toEqual([]);

    const stringMarkerDialog = makeDialog({
      schemaJson: makeVerifiedSchema([{ const: "accept", "x-zavod-option": { kind: "allow_once" } }]),
      payloadJson: {
        toolCall: { nested: { isSecret: "false", is_secret: "true" } },
        availableDecisions: ["accept"],
      },
    });
    const stringMarkerSpec = inspectPermissionDialog(stringMarkerDialog);
    expect(stringMarkerSpec.mode).toBe("verified_confirm");
    expect(stringMarkerSpec.secretBlocked).toBe(false);
    expect(stringMarkerSpec.options).toHaveLength(1);
  });

  it("keeps different exact tool arguments and does not accept a rounded schema match", () => {
    const schemaJson = makeVerifiedSchema([
      { const: { limit: 9007199254740992 }, "x-zavod-option": { kind: "unknown" } },
      { const: "decline", "x-zavod-option": { kind: "deny_once" } },
    ]);
    const payloadJson = {
      toolCall: { rawInput: { limit: 9007199254740992 }, args: { limit: 9007199254740992 } },
      availableDecisions: [{ limit: 9007199254740992 }, "decline"],
    };
    const wire = {
      schemaJson,
      payloadJson,
      schemaExactJson: JSON.stringify(schemaJson),
      payloadExactJson: `{"toolCall":{"rawInput":{"limit":9007199254740992},"args":{"limit":9007199254740993}},"availableDecisions":[{"limit":9007199254740993},"decline"]}`,
      permissionDecisionExactJson: { "0": `{"limit":9007199254740993}` },
    };
    const inspected = inspectPermissionDialog(makeDialog(wire));
    expect(inspected.options.map((option) => option.answer)).toEqual([{ decision: "decline" }]);
    const shown = JSON.stringify(inspected.actionDetails);
    expect(shown).toContain(`"rawInput":{"limit":9007199254740992}`);
    expect(shown).toContain(`"args":{"limit":9007199254740993}`);

    const matching = inspectPermissionDialog(makeDialog({
      ...wire,
      schemaExactJson: wire.schemaExactJson.replace("9007199254740992", "9007199254740993"),
    }));
    expect(matching.options.map((option) => option.exactAnswerJson).filter(Boolean)).toEqual([
      `{"decision":{"limit":9007199254740993}}`,
    ]);
  });

  it("projects opaque remaining action details, deduplicates equal rawInput/args, preserves __proto__, and keeps confirmation rules", () => {
    const basicBranches = [
      { const: "approved", "x-zavod-option": { kind: "allow_once" } },
      { const: "denied", "x-zavod-option": { kind: "deny_once" } },
      { const: "cancel", "x-zavod-option": { kind: "cancel" } },
    ];

    // 1. Conflicting toolCall (driver omitted meta.command/cwd): opaque toolCall keeps both rawInput and args, confirm required on allow_once
    const conflictTool = inspectPermissionDialog(
      makeDialog({
        schemaJson: makeVerifiedSchema(basicBranches, {
          turnId: "t-1",
          toolCallId: "tc-1",
          answerMode: "written_to_stdin",
        }),
        payloadJson: {
          title: "Run command",
          toolCall: {
            toolCallId: "tc-1",
            title: "Run command",
            rawInput: { CommandLine: "sleep 1", cwd: "/repo" },
            args: { CommandLine: "sleep 2", cwd: "/repo" },
          },
          availableDecisions: ["approved", "denied", "cancel"],
        },
      }),
    );
    expect(conflictTool.title).toBe("Run command");
    expect(conflictTool.command).toBeNull();
    expect(conflictTool.cwd).toBeNull();
    expect(conflictTool.actionNote).not.toBeNull();
    expect(conflictTool.actionDetails).toEqual({
      toolCall: {
        toolCallId: "tc-1",
        title: "Run command",
        rawInput: { CommandLine: "sleep 1", cwd: "/repo" },
        args: { CommandLine: "sleep 2", cwd: "/repo" },
      },
    });
    expect(conflictTool.options[0].requiresConfirmation).toBe(true);
    expect(conflictTool.options[0].disclosure.matchCondition).not.toContain("Точное действие");
    expect(conflictTool.options[1].requiresConfirmation).toBe(false);
    expect(conflictTool.options[2].requiresConfirmation).toBe(false);

    // 2. Non-command toolCall with identical rawInput/args: args deduplicated, no protocol discrepancy or false conflict claim
    const nonCmd = inspectPermissionDialog(
      makeDialog({
        schemaJson: makeVerifiedSchema(basicBranches, {
          turnId: "t-1",
          toolCallId: "tc-2",
          answerMode: "written_to_stdin",
        }),
        payloadJson: {
          title: "Read file",
          toolCall: {
            toolCallId: "tc-2",
            title: "Read file",
            rawInput: { path: "another path" },
            args: { path: "another path" },
          },
          availableDecisions: ["approved", "denied", "cancel"],
        },
      }),
    );
    expect(nonCmd.title).toBe("Read file");
    expect(nonCmd.hasDiscrepancy).toBe(false);
    expect(nonCmd.actionNote).not.toContain("различаются");
    expect(nonCmd.actionDetails).toEqual({
      toolCall: {
        toolCallId: "tc-2",
        title: "Read file",
        rawInput: { path: "another path" },
      },
    });
    expect(nonCmd.options[0].requiresConfirmation).toBe(true);
    expect(nonCmd.options[1].requiresConfirmation).toBe(false);

    // 3. Simple Codex stays empty; ACP with unambiguous command without cwd stays one-click and exposes extra rawInput fields
    const simpleCodex = inspectPermissionDialog(
      makeDialog({
        schemaJson: makeVerifiedSchema(basicBranches, { command: "git status", cwd: "/repo" }),
        payloadJson: {
          command: "git status",
          cwd: "/repo",
          availableDecisions: ["approved", "denied", "cancel"],
        },
      }),
    );
    expect(simpleCodex.actionDetails).toBeNull();
    expect(simpleCodex.actionNote).toBeNull();
    expect(simpleCodex.options[0].requiresConfirmation).toBe(false);

    const toolCallWithWait = {
      toolCallId: "tc-3",
      title: "Run git status",
      rawInput: { CommandLine: "git status", WaitMsBeforeAsync: 5000 },
      args: { CommandLine: "git status", WaitMsBeforeAsync: 5000 },
    };
    const payloadWithWait = {
      title: "Run git status",
      toolCall: toolCallWithWait,
      availableDecisions: ["approved", "denied", "cancel"],
    };
    const acpWithWait = inspectPermissionDialog(
      makeDialog({
        schemaJson: makeVerifiedSchema(basicBranches, { command: "git status", summary: "Run git status" }),
        payloadJson: payloadWithWait,
        payloadExactJson: JSON.stringify(payloadWithWait),
      }),
    );
    expect(acpWithWait.command).toBe("git status");
    expect(acpWithWait.cwd).toBeNull();
    expect(acpWithWait.actionNote).toBeNull();
    expect(acpWithWait.options[0].requiresConfirmation).toBe(false);
    expect(JSON.stringify(acpWithWait.actionDetails)).toEqual(JSON.stringify({
      toolCall: {
        toolCallId: "tc-3",
        title: "Run git status",
        rawInput: { CommandLine: "git status", WaitMsBeforeAsync: 5000 },
      },
    }));

    const cmdWithArgs = inspectPermissionDialog(
      makeDialog({
        schemaJson: makeVerifiedSchema(basicBranches, { command: "git" }),
        payloadJson: { command: "git", args: ["show", "a  b"], availableDecisions: ["approved", "denied", "cancel"] },
      }),
    );
    expect(cmdWithArgs.command).toBe("git");
    expect(cmdWithArgs.actionDetails).toEqual({ args: ["show", "a  b"] });

    const cwdOnly = inspectPermissionDialog(
      makeDialog({
        schemaJson: makeVerifiedSchema(basicBranches, { cwd: "/repo" }),
        payloadJson: { cwd: "/repo", availableDecisions: ["approved", "denied", "cancel"] },
      }),
    );
    expect(cwdOnly.cwd).toBe("/repo");
    expect(cwdOnly.actionDetails).toBeNull();
    expect(cwdOnly.options[0].requiresConfirmation).toBe(true);
    expect(cwdOnly.options[1].requiresConfirmation).toBe(false);

    // Non-shell verified action with meta.summary (e.g. write_file) is 1-click without unverified-command warning
    const summaryVerified = inspectPermissionDialog(
      makeDialog({
        schemaJson: makeVerifiedSchema(basicBranches, {
          summary: "File ../../.../SPEC.md",
          turnId: "t-1",
          toolCallId: "tc-write",
          answerMode: "written_to_stdin",
        }),
        payloadJson: {
          title: "Write file",
          toolCall: {
            toolCallId: "tc-write",
            title: "Write file",
            rawInput: { Path: "/repo/SPEC.md" },
          },
          availableDecisions: ["approved", "denied", "cancel"],
        },
      }),
    );
    expect(summaryVerified.command).toBeNull();
    expect(summaryVerified.actionNote).toBeNull();
    expect(summaryVerified.hasDiscrepancy).toBe(false);
    expect(summaryVerified.options[0].requiresConfirmation).toBe(false);
    expect(summaryVerified.options[1].requiresConfirmation).toBe(false);

    // 4. Legacy execCommandApproval (argv array), applyPatchApproval (changes), and __proto__ key safety
    const legacyExec = inspectPermissionDialog(
      makeDialog({
        schemaJson: {},
        payloadJson: {
          threadId: "th-1",
          turnId: "t-1",
          command: ["git", "show", "a  b"],
          availableDecisions: ["approved", "abort"],
        },
      }),
    );
    expect(legacyExec.mode).toBe("legacy_confirm");
    expect(legacyExec.actionDetails).toEqual({ command: ["git", "show", "a  b"] });

    const legacyPatch = inspectPermissionDialog(
      makeDialog({
        schemaJson: {},
        payloadJson: {
          threadId: "th-1",
          turnId: "t-1",
          changes: { "path with spaces": { type: "update" } },
          availableDecisions: ["approved", "abort"],
        },
      }),
    );
    expect(legacyPatch.mode).toBe("legacy_confirm");
    expect(legacyPatch.actionDetails).toEqual({
      changes: { "path with spaces": { type: "update" } },
    });

    const protoPayload = JSON.parse(
      '{"__proto__":{"polluted":true},"availableDecisions":["approved"]}',
    ) as Record<string, unknown>;
    const protoSpec = inspectPermissionDialog(
      makeDialog({
        schemaJson: makeVerifiedSchema(basicBranches, { command: "git status" }),
        payloadJson: protoPayload,
      }),
    );
    expect(protoSpec.actionDetails).not.toBeNull();
    expect(Object.hasOwn(protoSpec.actionDetails!, "__proto__")).toBe(true);
    expect(Object.getPrototypeOf(protoSpec.actionDetails)).toBe(Object.prototype);
    expect(JSON.stringify(protoSpec.actionDetails)).toContain('"__proto__"');
  });

  it("enforces permission auto-open invariants across incomplete snapshots, batches, missing prior operations, and post-close pauses", () => {
    const p1 = makeDialog({ requestId: "perm-1" });
    const p2 = makeDialog({ requestId: "perm-2" });
    const q1 = makeDialog({
      requestId: "q-1",
      kind: "user_input",
      payloadJson: { questions: [{ id: "env", question: "Env?" }] },
    });

    // Incomplete snapshot never auto-opens
    expect(
      resolveNextPermissionSelection(undefined, "n1", "sess-1", [p1], {}, false),
    ).toBeUndefined();

    // Sole first permission opens once full snapshot is ready
    const opened = resolveNextPermissionSelection(
      undefined,
      "n1",
      "sess-1",
      [p1],
      {},
      true,
    );
    expect(opened).toEqual({ kind: "open", requestId: "perm-1" });

    // Non-permission operation on a known question does not block opening sole permission
    const qOp: Record<string, DialogOperation> = {
      [makeDialogKey("n1", "sess-1", "q-1")]: {
        kind: "owner_uncertain",
        message: "check",
        preservedText: null,
        isSecret: false,
      },
    };
    expect(
      resolveNextPermissionSelection(undefined, "n1", "sess-1", [q1, p1], qOp, true),
    ).toEqual({ kind: "open", requestId: "perm-1" });

    // Earlier answered permission in history does NOT block auto-opening a sole new permission
    const prevAnswered = makeDialog({ requestId: "perm-prev", state: "answered" });
    expect(
      resolveNextPermissionSelection(undefined, "n1", "sess-1", [prevAnswered, p1], {}, true),
    ).toEqual({ kind: "open", requestId: "perm-1" });

    // In-flight orphan permission operation blocks auto-open
    const orphanOp: Record<string, DialogOperation> = {
      [makeDialogKey("n1", "sess-1", "perm-old")]: {
        kind: "submitting",
        attempt: {
          commandId: "cmd-old",
          nodeId: "n1",
          sessionId: "sess-1",
          requestId: "perm-old",
          streamId: "stream-root",
          answer: { decision: "accept" },
          summaryText: null,
          isSecret: false,
        },
        wasUncertain: false,
      },
    };
    expect(
      resolveNextPermissionSelection(undefined, "n1", "sess-1", [p1], orphanOp, true),
    ).toEqual({ kind: "closed" });

    // Batch arrival of multiple permissions requires explicit choice
    expect(
      resolveNextPermissionSelection(undefined, "n1", "sess-1", [p1, p2], {}, true),
    ).toEqual({ kind: "closed" });

    // While permissions remain ready/in-flight, a closed gate stays closed
    expect(
      resolveNextPermissionSelection({ kind: "closed" }, "n1", "sess-1", [p2], {}, true),
    ).toEqual({ kind: "closed" });

    // Once all permissions settle (none ready or in-flight), the gate lock resets to null
    expect(
      resolveNextPermissionSelection({ kind: "closed" }, "n1", "sess-1", [prevAnswered], {}, true),
    ).toBeNull();

    // Shared readiness & in-flight predicates stay consistent across dialog states and operations
    const closedOp: DialogOperation = {
      kind: "closed",
      reason: "closed",
      preservedText: null,
      isSecret: false,
    };
    const answering = makeDialog({ requestId: "perm-ans", state: "answering" });
    const uncertain = makeDialog({ requestId: "perm-unc", state: "uncertain" });
    expect(isDialogReadyForDecision(p1, null)).toBe(true);
    expect(isDialogReadyForDecision(p1, closedOp)).toBe(false);
    expect(isDialogInFlight(answering, null)).toBe(true);
    expect(isDialogInFlight(uncertain, null)).toBe(false);
    expect(hasActivePermissionSurface([p1], () => closedOp)).toBe(false);
    expect(hasActivePermissionSurface([answering], () => null)).toBe(true);
  });

  it("preserves exact numeric composite tokens via sidecar, invalidates fingerprint on lexeme change, and blocks unverified numeric or Infinity values", () => {
    const schema = makeVerifiedSchema([
      { const: "accept", "x-zavod-option": { kind: "allow_once" } },
      { const: { limit: 1 }, "x-zavod-option": { kind: "unknown" } },
      { const: { limit: 1 }, "x-zavod-option": { kind: "unknown" } },
      { const: { id: 9007199254740992 }, "x-zavod-option": { kind: "unknown" } },
      { const: { id: 9007199254740992 }, "x-zavod-option": { kind: "unknown" } },
    ]);
    const payload = {
      availableDecisions: [
        "accept",
        { limit: 1 },
        { limit: 1 },
        { id: 9007199254740992 },
        { id: 9007199254740992 },
      ],
    };

    const withSidecar = makeDialog({
      schemaJson: schema,
      payloadJson: payload,
      permissionDecisionExactJson: {
        "1": '{"limit":1.0}',
        "2": '{"limit":1}',
        "3": '{"id":9007199254740993}',
        "4": '{"id":9007199254740992}',
      },
    });
    const spec = inspectPermissionDialog(withSidecar);
    expect(spec.mode).toBe("verified_confirm");
    expect(spec.hasDiscrepancy).toBe(false);
    expect(spec.options.map((o) => o.exactAnswerJson)).toEqual([
      undefined,
      '{"decision":{"limit":1.0}}',
      '{"decision":{"limit":1}}',
      '{"decision":{"id":9007199254740993}}',
      '{"decision":{"id":9007199254740992}}',
    ]);
    expect(new Set(spec.options.map((o) => o.label)).size).toBe(5);

    // Changing only the exact numeric lexeme changes proposal fingerprint.
    const singleFloat = makeDialog({
      schemaJson: makeVerifiedSchema([
        { const: "accept", "x-zavod-option": { kind: "allow_once" } },
        { const: { limit: 1 }, "x-zavod-option": { kind: "unknown" } },
      ]),
      payloadJson: { availableDecisions: ["accept", { limit: 1 }] },
      permissionDecisionExactJson: { "1": '{"limit":1.0}' },
    });
    const singleInt = {
      ...singleFloat,
      permissionDecisionExactJson: { "1": '{"limit":1}' },
    };
    expect(computeDialogProposalFingerprint(singleFloat)).not.toBe(
      computeDialogProposalFingerprint(singleInt),
    );

    // Missing or mismatched sidecar drops the numeric option while keeping neighboring text option.
    const missingSidecar = inspectPermissionDialog(
      makeDialog({
        schemaJson: singleFloat.schemaJson,
        payloadJson: singleFloat.payloadJson,
      }),
    );
    expect(missingSidecar.mode).toBe("verified_confirm");
    expect(missingSidecar.hasDiscrepancy).toBe(true);
    expect(missingSidecar.options.map((o) => o.answer["decision"])).toEqual(["accept"]);

    // Super-representable number (1e400 -> Infinity) is safely blocked and never coerced to null.
    const overflowSpec = inspectPermissionDialog(
      makeDialog({
        schemaJson: makeVerifiedSchema([
          { const: { limit: Number.POSITIVE_INFINITY }, "x-zavod-option": { kind: "unknown" } },
        ]),
        payloadJson: { availableDecisions: [{ limit: Number.POSITIVE_INFINITY }] },
        permissionDecisionExactJson: { "0": '{"limit":1e400}' },
      }),
    );
    expect(overflowSpec.mode).toBe("blocked");
    expect(overflowSpec.options).toEqual([]);
  });
});
