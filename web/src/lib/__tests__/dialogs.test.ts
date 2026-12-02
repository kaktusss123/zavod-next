import { describe, expect, it } from "vitest";
import type { Dialog } from "../../gen/client.js";
import {
  buildConfirmAnswer,
  buildPermissionsAnswer,
  buildUserInputAnswer,
  classifyDialog,
  extractConfirmDecisions,
  extractPermissionsRequest,
  extractUserInputQuestions,
  parseRawDialogAnswer,
  validateUserInputAnswers,
} from "../dialogs.js";

function makeDialog(overrides: Partial<Dialog>): Dialog {
  return {
    requestId: "req-1",
    sessionId: "sess-1",
    streamId: "root",
    kind: "confirm",
    schemaJson: {},
    payloadJson: {},
    state: "pending",
    createdAt: "2026-01-01T00:00:00Z",
    ...overrides,
  };
}

describe("dialogs helpers (F7)", () => {
  describe("user_input dialogs", () => {
    it("extracts questions and builds exact { answers: { [id]: { answers: [value] } } } payload", () => {
      const dialog = makeDialog({
        kind: "user_input",
        schemaJson: {
          type: "object",
          required: ["answers"],
          properties: { answers: { type: "object" } },
        },
        payloadJson: {
          questions: [
            {
              id: "env",
              header: "Target environment",
              question: "Which environment should we deploy to?",
              options: [
                { label: "staging", description: "Pre-production cluster" },
                { label: "prod", description: "Live customer traffic" },
              ],
            },
            {
              id: "region",
              header: "Region",
              question: "Pick a region or enter custom",
              options: [{ label: "us-east-1" }, { label: "eu-west-1" }],
              isOther: true,
            },
            {
              id: "token",
              header: "API Token",
              question: "Provide deploy token",
              isSecret: true,
            },
          ],
        },
      });

      expect(classifyDialog(dialog)).toBe("user_input");

      const questions = extractUserInputQuestions(dialog);
      expect(questions).toHaveLength(3);
      expect(questions[0]).toMatchObject({
        id: "env",
        header: "Target environment",
        options: [
          { label: "staging", description: "Pre-production cluster" },
          { label: "prod", description: "Live customer traffic" },
        ],
        isOther: false,
        isSecret: false,
      });
      expect(questions[1].isOther).toBe(true);
      expect(questions[2].isSecret).toBe(true);

      // Missing answers fail validation
      expect(
        validateUserInputAnswers(questions, {
          env: { selected: "staging" },
        }),
      ).not.toBeNull();

      const values = {
        env: { selected: "staging", useOther: false },
        region: { selected: "us-east-1", useOther: true, otherText: "ap-south-1" },
        token: { otherText: "s3cr3t-token" },
      };

      expect(validateUserInputAnswers(questions, values)).toBeNull();

      const answer = buildUserInputAnswer(questions, values);
      expect(answer).toEqual({
        answers: {
          env: { answers: ["staging"] },
          region: { answers: ["ap-south-1"] },
          token: { answers: ["s3cr3t-token"] },
        },
      });
      expect("value" in answer).toBe(false);
      expect("text" in answer).toBe(false);
    });
  });

  describe("permissions dialogs", () => {
    it("builds allow_turn, allow_session, and deny answers strictly as { permissions, scope }", () => {
      const requested = {
        fileSystem: { write: ["/workspace/app"] },
        network: { enabled: true },
      };
      const dialog = makeDialog({
        kind: "permissions",
        schemaJson: {
          type: "object",
          properties: {
            permissions: { type: "object" },
            scope: { type: "string", enum: ["turn", "session"] },
          },
        },
        payloadJson: {
          reason: "Needs write access to update config",
          permissions: requested,
        },
      });

      expect(classifyDialog(dialog)).toBe("permissions");

      const req = extractPermissionsRequest(dialog);
      expect(req.reason).toBe("Needs write access to update config");
      expect(req.permissions).toEqual(requested);

      const allowTurn = buildPermissionsAnswer(req.permissions, "allow_turn");
      expect(allowTurn).toEqual({
        permissions: requested,
        scope: "turn",
      });
      expect("approved" in allowTurn).toBe(false);
      expect("decision" in allowTurn).toBe(false);

      const allowSession = buildPermissionsAnswer(req.permissions, "allow_session");
      expect(allowSession).toEqual({
        permissions: requested,
        scope: "session",
      });

      const deny = buildPermissionsAnswer(req.permissions, "deny");
      expect(deny).toEqual({
        permissions: {},
        scope: "turn",
      });
      expect("approved" in deny).toBe(false);
      expect("decision" in deny).toBe(false);
    });
  });

  describe("confirm / approval dialogs", () => {
    it("reads availableDecisions including acceptForSession and policy amendment objects", () => {
      const execPolicyDecision = {
        acceptWithExecpolicyAmendment: {
          execpolicy_amendment: ["git", "status"],
        },
      };
      const netPolicyDecision = {
        applyNetworkPolicyAmendment: {
          network_policy_amendment: {
            action: "allow",
            host: "registry.npmjs.org",
          },
        },
      };

      const dialog = makeDialog({
        kind: "confirm",
        payloadJson: {
          command: "git status",
          availableDecisions: [
            "accept",
            "acceptForSession",
            execPolicyDecision,
            netPolicyDecision,
            "decline",
            "cancel",
          ],
        },
      });

      expect(classifyDialog(dialog)).toBe("confirm");

      const options = extractConfirmDecisions(dialog);
      expect(options.map((o) => o.value)).toEqual([
        "accept",
        "acceptForSession",
        execPolicyDecision,
        netPolicyDecision,
        "decline",
        "cancel",
      ]);

      expect(options[0].label).toBe("Accept");
      expect(options[1].label).toBe("Accept for session");
      expect(options[2].label).toContain("git status");
      expect(options[3].label).toContain("registry.npmjs.org");
      expect(options[4].label).toBe("Decline");
      expect(options[5].label).toBe("Cancel");

      // Exact decision values sent without "approve"/"deny" or extra fields
      expect(buildConfirmAnswer(options[0].value)).toEqual({ decision: "accept" });
      expect(buildConfirmAnswer(options[1].value)).toEqual({
        decision: "acceptForSession",
      });
      expect(buildConfirmAnswer(options[2].value)).toEqual({
        decision: execPolicyDecision,
      });
      expect(buildConfirmAnswer(options[3].value)).toEqual({
        decision: netPolicyDecision,
      });
      expect(buildConfirmAnswer(options[4].value)).toEqual({ decision: "decline" });
    });

    it("falls back to schemaJson.properties.decision.enum when availableDecisions is absent", () => {
      const dialog = makeDialog({
        kind: "confirm",
        schemaJson: {
          type: "object",
          properties: {
            decision: {
              type: "string",
              enum: ["accept", "acceptForSession", "decline", "cancel"],
            },
          },
        },
        payloadJson: { message: "Run npm test?" },
      });

      const options = extractConfirmDecisions(dialog);
      expect(options.map((o) => o.value)).toEqual([
        "accept",
        "acceptForSession",
        "decline",
        "cancel",
      ]);
    });

    it("falls back to [accept, decline] when neither availableDecisions nor schema enum exists", () => {
      const dialog = makeDialog({
        kind: "confirm",
        schemaJson: {},
        payloadJson: { message: "Proceed?" },
      });

      const options = extractConfirmDecisions(dialog);
      expect(options.map((o) => o.value)).toEqual(["accept", "decline"]);
    });
  });

  describe("raw JSON fallback", () => {
    it("parses JSON objects and rejects non-objects or invalid syntax", () => {
      expect(parseRawDialogAnswer('{"decision":"accept"}')).toEqual({
        ok: true,
        value: { decision: "accept" },
      });
      expect(parseRawDialogAnswer("[1,2,3]").ok).toBe(false);
      expect(parseRawDialogAnswer("not-json").ok).toBe(false);
    });
  });
});
