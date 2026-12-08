import { describe, expect, it } from "vitest";
import type { Dialog } from "../../gen/client.js";
import {
  buildConfirmAnswer,
  buildDefaultRawDialogAnswer,
  buildPermissionsAnswer,
  buildUserInputAnswer,
  classifyDialog,
  extractConfirmDecisions,
  extractPermissionsRequest,
  extractUserInputQuestions,
  inspectUserInputDialog,
  isUserInputSecretBlocked,
  parseRawDialogAnswer,
  SECRET_INPUT_BLOCKED_MESSAGE,
  validateUserInputAnswers,
} from "../dialogs.js";
import { inspectMCPElicitation, readMCPElicitationForm } from "../mcp-elicitation.js";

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

describe("dialogs helpers", () => {
  describe("user_input dialogs", () => {
    it("extracts non-secret questions and builds exact { answers: { [id]: { answers: [value] } } } payload", () => {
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
              id: "note",
              header: "Release note",
              question: "Provide a short deploy note",
            },
          ],
        },
      });

      expect(classifyDialog(dialog)).toBe("user_input");
      expect(isUserInputSecretBlocked(dialog)).toBe(false);

      const spec = inspectUserInputDialog(dialog);
      expect(spec.secretBlocked).toBe(false);
      expect(spec.blockedReason).toBeUndefined();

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
      expect(questions[2].isSecret).toBe(false);

      // Missing answers fail validation
      expect(
        validateUserInputAnswers(questions, {
          env: { selected: "staging" },
        }),
      ).not.toBeNull();

      const values = {
        env: { selected: "staging", useOther: false },
        region: { selected: "us-east-1", useOther: true, otherText: "ap-south-1" },
        note: { otherText: "hotfix rollout" },
      };

      expect(validateUserInputAnswers(questions, values)).toBeNull();

      const answer = buildUserInputAnswer(questions, values);
      expect(answer).toEqual({
        answers: {
          env: { answers: ["staging"] },
          region: { answers: ["ap-south-1"] },
          note: { answers: ["hotfix rollout"] },
        },
      });
      expect("value" in answer).toBe(false);
      expect("text" in answer).toBe(false);
    });

    it("blocks user_input dialogs containing any isSecret question from plaintext submission", () => {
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
              header: "Environment",
              question: "Which environment?",
              options: [{ label: "staging" }],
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
      expect(isUserInputSecretBlocked(dialog)).toBe(true);

      const spec = inspectUserInputDialog(dialog);
      expect(spec.secretBlocked).toBe(true);
      expect(spec.blockedReason).toBe(SECRET_INPUT_BLOCKED_MESSAGE);
      expect(spec.questions[1].isSecret).toBe(true);

      const values = {
        env: { selected: "staging" },
        token: { otherText: "s3cr3t-token" },
      };
      expect(validateUserInputAnswers(spec.questions, values)).toBe(
        "Secret questions require a protected input surface",
      );
      expect(() => buildUserInputAnswer(spec.questions, values)).toThrow(
        "Secret questions require a protected input surface",
      );
      expect(buildDefaultRawDialogAnswer(dialog)).toEqual({});
    });

    it("enforces conservative isSecret and is_secret flags on payload and questions without blocking unrelated metadata", () => {
      const payloadFlag = makeDialog({
        kind: "user_input",
        payloadJson: { prompt: "Token", is_secret: true, questions: [] },
      });
      const partialQuestion = makeDialog({
        kind: "user_input",
        payloadJson: { questions: [{ isSecret: "false" }] },
      });
      const snakeStringFlag = makeDialog({
        kind: "user_input",
        payloadJson: { questions: [{ id: "k", is_secret: "0" }] },
      });
      const malformedQuestionObj = makeDialog({
        kind: "user_input",
        payloadJson: { questions: { id: "tok", isSecret: true } as unknown },
      });
      const normalWithMetadata = makeDialog({
        kind: "user_input",
        schemaJson: { properties: { note: { format: "password", writeOnly: true } } },
        payloadJson: {
          meta: { secret: "non-flag-metadata" },
          questions: [{ id: "env", question: "Environment?", options: [{ label: "staging" }] }],
        },
      });

      expect(isUserInputSecretBlocked(payloadFlag)).toBe(true);
      expect(isUserInputSecretBlocked(partialQuestion)).toBe(true);
      expect(isUserInputSecretBlocked(snakeStringFlag)).toBe(true);
      expect(isUserInputSecretBlocked(malformedQuestionObj)).toBe(true);
      expect(isUserInputSecretBlocked(normalWithMetadata)).toBe(false);
    });

    it("handles Object.prototype property names as question IDs and preserves exact whitespace", () => {
      const dialog = makeDialog({
        kind: "user_input",
        payloadJson: {
          questions: [
            { id: "constructor", header: "Ctor", question: "Constructor?" },
            { id: "__proto__", header: "Proto", question: "Proto?" },
            { id: "toString", header: "Str", question: "ToString?" },
          ],
        },
      });
      const questions = extractUserInputQuestions(dialog);

      expect(validateUserInputAnswers(questions, {})).toContain("Ctor");
      expect(
        validateUserInputAnswers(questions, {
          constructor: { otherText: "  \n\t " },
          ["__proto__"]: { otherText: "ok" },
          toString: { otherText: "ok" },
        }),
      ).toContain("Ctor");

      const defaultRaw = buildDefaultRawDialogAnswer(dialog) as {
        answers: Record<string, { answers: string[] }>;
      };
      expect(Object.getPrototypeOf(defaultRaw.answers)).toBe(Object.prototype);
      expect(Object.hasOwn(defaultRaw.answers, "__proto__")).toBe(true);
      expect(defaultRaw.answers["__proto__"]).toEqual({ answers: [] });

      const values = {
        constructor: { otherText: "  ctor value  \n" },
        ["__proto__"]: { otherText: "  proto value\n  " },
        toString: { otherText: "\ttoString value " },
      };
      expect(validateUserInputAnswers(questions, values)).toBeNull();

      const answer = buildUserInputAnswer(questions, values);
      expect(Object.getPrototypeOf(answer.answers)).toBe(Object.prototype);
      expect(Object.hasOwn(answer.answers, "__proto__")).toBe(true);
      expect(answer.answers["constructor"]).toEqual({ answers: ["  ctor value  \n"] });
      expect(answer.answers["__proto__"]).toEqual({ answers: ["  proto value\n  "] });
      expect(answer.answers["toString"]).toEqual({ answers: ["\ttoString value "] });
      expect(({} as Record<string, unknown>)["answers"]).toBeUndefined();

      const parsed = parseRawDialogAnswer(JSON.stringify(answer));
      expect(parsed.ok).toBe(true);
      if (parsed.ok) {
        const parsedAnswers = parsed.value["answers"] as Record<string, { answers: string[] }>;
        expect(Object.hasOwn(parsedAnswers, "__proto__")).toBe(true);
        expect(parsedAnswers["__proto__"]).toEqual({ answers: ["  proto value\n  "] });
      }
    });
  });

  describe("permissions dialogs", () => {
    it("builds allow_turn, allow_session, and deny answers strictly as { permissions, scope }", () => {
      const requested = {
        fileSystem: {
          entries: [
            { access: "read", path: { type: "path", path: "/workspace/app" } },
            { access: "deny", path: { type: "glob_pattern", pattern: "/workspace/app/**/.env" } },
          ],
          globScanMaxDepth: 3,
        },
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

    it("recognizes, labels, and preserves legacy ReviewDecision variants from availableDecisions and schemaJson", () => {
      const deniedDecision = {
        denied: {
          rejection: "Command not permitted in production",
        },
      };

      const fromPayload = makeDialog({
        kind: "confirm",
        payloadJson: {
          command: "rm -rf build",
          availableDecisions: [
            "approved",
            "approved_for_session",
            deniedDecision,
            "abort",
          ],
        },
      });

      const payloadOptions = extractConfirmDecisions(fromPayload);
      expect(payloadOptions.map((o) => o.label)).toEqual([
        "Allow once",
        "Allow for session",
        "Deny",
        "Abort",
      ]);
      expect(payloadOptions[2].description).toBe(
        "Command not permitted in production",
      );
      expect(payloadOptions.map((o) => o.value)).toEqual([
        "approved",
        "approved_for_session",
        deniedDecision,
        "abort",
      ]);
      expect(buildConfirmAnswer(payloadOptions[0].value)).toEqual({
        decision: "approved",
      });
      expect(buildConfirmAnswer(payloadOptions[1].value)).toEqual({
        decision: "approved_for_session",
      });
      expect(buildConfirmAnswer(payloadOptions[2].value)).toEqual({
        decision: deniedDecision,
      });
      expect(buildConfirmAnswer(payloadOptions[3].value)).toEqual({
        decision: "abort",
      });

      // Also works when supplied solely via schemaJson.properties.decision.enum
      const fromSchema = makeDialog({
        kind: "confirm",
        schemaJson: {
          type: "object",
          required: ["decision"],
          properties: {
            decision: {
              enum: [
                "approved",
                "approved_for_session",
                deniedDecision,
                "abort",
              ],
            },
          },
        },
        payloadJson: { command: "git push" },
      });

      const schemaOptions = extractConfirmDecisions(fromSchema);
      expect(schemaOptions.map((o) => o.label)).toEqual([
        "Allow once",
        "Allow for session",
        "Deny",
        "Abort",
      ]);
      expect(schemaOptions.map((o) => buildConfirmAnswer(o.value))).toEqual([
        { decision: "approved" },
        { decision: "approved_for_session" },
        { decision: deniedDecision },
        { decision: "abort" },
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

  it("shows all native file decisions and preserves a command's explicit allowlist", () => {
    const file = makeDialog({
      payloadJson: { itemId: "patch", availableDecisions: ["accept", "acceptForSession", "decline", "cancel"] },
    });
    expect(extractConfirmDecisions(file).map((option) => option.label)).toEqual([
      "Accept", "Accept for session", "Decline", "Cancel",
    ]);
    const limited = makeDialog({
      payloadJson: { itemId: "command", availableDecisions: ["cancel", "accept"] },
    });
    expect(extractConfirmDecisions(limited).map((option) => option.value)).toEqual(["cancel", "accept"]);
    const empty = makeDialog({
      payloadJson: { itemId: "command", availableDecisions: [] },
      schemaJson: { properties: { decision: { enum: ["accept"] } } },
    });
    expect(extractConfirmDecisions(empty)).toEqual([]);
    expect(buildDefaultRawDialogAnswer(empty)).toEqual({});
  });

  it("builds typed form content from controls, preserving choice values and false", () => {
    const dialog = makeDialog({
      kind: "mcp_elicitation",
      payloadJson: {
        serverName: "tracker",
        mode: "form",
        requestedSchema: {
          type: "object",
          properties: {
            name: { type: "string", title: "Project name", minLength: 2 },
            count: { type: "integer", minimum: 1 },
            notify: { type: "boolean" },
            color: { type: "string", oneOf: [{ const: "#00f", title: "Blue" }] },
            labels: { type: "array", items: { type: "string", enum: ["one", "two"] }, minItems: 1 },
            optional: { type: "string" },
          },
          required: ["name", "count", "labels"],
        },
      },
    });
    expect(classifyDialog(dialog)).toBe("mcp_elicitation");
    const flow = inspectMCPElicitation(dialog);
    expect(flow.mode).toBe("form");
    if (flow.mode !== "form") throw new Error("expected form");
    expect(flow.serverName).toBe("tracker");
    expect(flow.fields.find((field) => field.name === "color")?.options).toEqual([
      { label: "Blue", value: "#00f" },
    ]);

    const data = new FormData();
    expect(readMCPElicitationForm(flow.fields, data)).toEqual({ error: "Project name is required." });
    data.set("name", "Docs");
    data.set("count", "1.5");
    expect(readMCPElicitationForm(flow.fields, data)).toHaveProperty("error");
    data.set("count", "2");
    data.set("notify", "false");
    data.set("color", "0");
    data.append("labels", "1");
    data.append("optional", "");
    expect(readMCPElicitationForm(flow.fields, data)).toEqual({
      content: { name: "Docs", count: 2, notify: false, color: "#00f", labels: ["two"] },
    });
  });

  it("recognizes legacy MCP dialogs and exposes a checked URL and host without fields", () => {
    const payloadJson = {
      mode: "url", serverName: "tracker", url: "https://tracker.example/sign-in",
    };
    const dialog = makeDialog({ kind: "confirm", payloadJson });
    expect(classifyDialog(dialog)).toBe("mcp_elicitation");
    expect(inspectMCPElicitation(dialog)).toEqual({
      mode: "url", serverName: "tracker", host: "tracker.example", href: payloadJson.url,
    });
    expect(buildDefaultRawDialogAnswer(dialog)).toEqual({ action: "decline" });
    expect(inspectMCPElicitation(makeDialog({ payloadJson: { ...payloadJson, url: "file:///tmp/report" } }))).toEqual({
      mode: "unsupported", serverName: "tracker",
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
