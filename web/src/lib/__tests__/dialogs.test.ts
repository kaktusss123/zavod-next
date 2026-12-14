import { describe, expect, it } from "vitest";
import type { Dialog } from "../../gen/client.js";
import {
  extractUserInputAnswerLines,
  isAddressedQuestionDialog,
} from "../dialogAnswers.js";
import {
  buildConfirmAnswer,
  buildDefaultRawDialogAnswer,
  buildPermissionsAnswer,
  buildUserInputAnswer,
  classifyDialog,
  extractConfirmDecisions,
  extractDialogPrompt,
  extractPermissionsRequest,
  extractUserInputQuestions,
  inspectUserInputDialog,
  isUserInputSecretBlocked,
  parseRawDialogAnswer,
  SECRET_INPUT_BLOCKED_MESSAGE,
  validateUserInputAnswers,
} from "../dialogs.js";
import {
  inspectMCPElicitation,
  isAgentQuestionElicitation,
  readMCPElicitationForm,
} from "../mcp-elicitation.js";
import { isPermissionDialog } from "../permissionDialogs.js";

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

    it("preserves multiSelect on user_input questions and combines checked options with otherText", () => {
      const dialog = makeDialog({
        kind: "user_input",
        schemaJson: { type: "object" },
        payloadJson: {
          title: "Which checks?",
          questions: [
            {
              id: "value",
              header: "Checks",
              question: "Which checks?",
              options: [
                { label: "Unit", description: "Fast unit suite" },
                { label: "Race", description: "Go race detector" },
              ],
              isOther: true,
              multiSelect: true,
            },
          ],
        },
      });

      const questions = extractUserInputQuestions(dialog);
      expect(questions).toHaveLength(1);
      expect(questions[0].multiSelect).toBe(true);
      expect(questions[0].isOther).toBe(true);

      const values = {
        value: { selectedValues: ["Unit", "Race"], otherText: "Smoke check" },
      };
      expect(validateUserInputAnswers(questions, values)).toBeNull();
      expect(buildUserInputAnswer(questions, values)).toEqual({
        answers: {
          value: { answers: ["Unit", "Race", "Smoke check"] },
        },
      });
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

  describe("Antigravity ask_question mcp_elicitation routing", () => {
    it("routes Antigravity single-choice, multi-select, and free-text forms into QuestionDock while leaving third-party MCP forms untouched", () => {
      const agyDialog = makeDialog({
        kind: "mcp_elicitation",
        payloadJson: {
          message: "The agent has 2 questions.",
          mode: "form",
          serverName: "Antigravity",
          requestedSchema: {
            type: "object",
            properties: {
              q1: {
                type: "string",
                title: "Есть ли тикет для этой задачи?",
                oneOf: [
                  { const: "1", title: "(Recommended) Ticketless" },
                  { const: "2", title: "Указать тикет вручную" },
                ],
              },
              q1_other: {
                type: "string",
                title: "Other",
                description: "Optional free-form answer",
              },
              q2: {
                type: "array",
                title: "Какие проверки запустить?",
                items: {
                  anyOf: [
                    { const: "a", title: "Unit tests" },
                    { const: "b", title: "Lint" },
                  ],
                },
              },
              q2_other: {
                type: "string",
                title: "Other",
              },
              q3: {
                type: "string",
                title: "Дополнительный комментарий",
              },
            },
          },
        },
      });

      expect(isAgentQuestionElicitation(agyDialog)).toBe(true);
      expect(isAddressedQuestionDialog(agyDialog)).toBe(true);
      expect(isPermissionDialog(agyDialog)).toBe(false);
      expect(extractDialogPrompt(agyDialog)).toBe("Вопросы агента (3)");

      const spec = inspectUserInputDialog(agyDialog);
      expect(spec.answerFormat).toBe("mcp_elicitation");
      expect(spec.secretBlocked).toBe(false);
      expect(spec.questions).toHaveLength(3);
      expect(spec.questions[0]).toMatchObject({
        id: "q1",
        question: "Есть ли тикет для этой задачи?",
        isOther: true,
        elicitationFieldName: "q1",
        otherFieldName: "q1_other",
        options: [
          { label: "(Recommended) Ticketless", value: "1" },
          { label: "Указать тикет вручную", value: "2" },
        ],
      });
      expect(spec.questions[1]).toMatchObject({
        id: "q2",
        multiSelect: true,
        isOther: true,
        elicitationFieldName: "q2",
        otherFieldName: "q2_other",
      });
      expect(spec.questions[2]).toMatchObject({
        id: "q3",
        options: [],
        isOther: false,
        elicitationFieldName: "q3",
      });

      // Option selection uses wire const values; Other uses *_other and omits enum field
      const optionAnswer = buildUserInputAnswer(
        spec.questions,
        {
          q1: { selected: "(Recommended) Ticketless", useOther: false },
          q2: { selectedValues: ["Unit tests", "Lint"] },
          q3: { otherText: "Готово" },
        },
        "mcp_elicitation",
      );
      expect(optionAnswer).toEqual({
        action: "accept",
        content: { q1: "1", q2: ["a", "b"], q3: "Готово" },
      });

      const otherAnswer = buildUserInputAnswer(
        spec.questions,
        {
          q1: { selected: "(Recommended) Ticketless", useOther: true, otherText: "PROJ-42" },
          q2: { selectedValues: [], otherText: "Manual smoke" },
          q3: { otherText: "Ок" },
        },
        "mcp_elicitation",
      );
      expect(otherAnswer).toEqual({
        action: "accept",
        content: { q1_other: "PROJ-42", q2_other: "Manual smoke", q3: "Ок" },
      });

      // extractUserInputAnswerLines maps const values back to human titles and handles cancel/decline
      expect(extractUserInputAnswerLines({ ...agyDialog, answerJson: optionAnswer })).toEqual([
        {
          id: "q1",
          label: "Есть ли тикет для этой задачи?",
          question: "Есть ли тикет для этой задачи?",
          value: "(Recommended) Ticketless",
          isSecret: false,
        },
        {
          id: "q2",
          label: "Какие проверки запустить?",
          question: "Какие проверки запустить?",
          value: "Unit tests, Lint",
          isSecret: false,
        },
        {
          id: "q3",
          label: "Дополнительный комментарий",
          question: "Дополнительный комментарий",
          value: "Готово",
          isSecret: false,
        },
      ]);
      expect(extractUserInputAnswerLines({ ...agyDialog, answerJson: otherAnswer })[0].value).toBe(
        "PROJ-42",
      );
      expect(
        extractUserInputAnswerLines({ ...agyDialog, answerJson: { action: "cancel" } }),
      ).toEqual([
        { id: "__action__", label: "Решение", question: "Решение", value: "Отменено", isSecret: false },
      ]);
      expect(
        extractUserInputAnswerLines({ ...agyDialog, answerJson: { action: "decline" } }),
      ).toEqual([
        { id: "__action__", label: "Решение", question: "Решение", value: "Отклонено", isSecret: false },
      ]);

      // Third-party MCP server, URL mode, and boolean/numeric Antigravity forms stay in MCPElicitationForm
      const thirdParty = makeDialog({
        kind: "mcp_elicitation",
        payloadJson: {
          serverName: "tracker",
          mode: "form",
          requestedSchema: {
            type: "object",
            properties: { q1: { type: "string", title: "Ticket?" } },
          },
        },
      });
      const urlMode = makeDialog({
        kind: "mcp_elicitation",
        payloadJson: {
          serverName: "Antigravity",
          mode: "url",
          url: "https://example.com/auth",
        },
      });
      const typedForm = makeDialog({
        kind: "mcp_elicitation",
        payloadJson: {
          serverName: "Antigravity",
          mode: "form",
          requestedSchema: {
            type: "object",
            properties: { confirm: { type: "boolean", title: "Confirm?" } },
          },
        },
      });
      expect(isAgentQuestionElicitation(thirdParty)).toBe(false);
      expect(isAddressedQuestionDialog(thirdParty)).toBe(false);
      expect(isAgentQuestionElicitation(urlMode)).toBe(false);
      expect(isAgentQuestionElicitation(typedForm)).toBe(false);

      // Required paired fields, *_other on free-text, format/min/max bounds, and duplicate option titles fall back to MCPElicitationForm
      const constrainedCases = [
        makeDialog({
          kind: "mcp_elicitation",
          payloadJson: {
            serverName: "Antigravity",
            mode: "form",
            requestedSchema: {
              type: "object",
              required: ["q1"],
              properties: {
                q1: { type: "string", title: "Pick", oneOf: [{ const: "1", title: "A" }] },
                q1_other: { type: "string", title: "Other" },
              },
            },
          },
        }),
        makeDialog({
          kind: "mcp_elicitation",
          payloadJson: {
            serverName: "Antigravity",
            mode: "form",
            requestedSchema: {
              type: "object",
              required: ["q1_other"],
              properties: {
                q1: { type: "string", title: "Pick", oneOf: [{ const: "1", title: "A" }] },
                q1_other: { type: "string", title: "Other" },
              },
            },
          },
        }),
        makeDialog({
          kind: "mcp_elicitation",
          payloadJson: {
            serverName: "Antigravity",
            mode: "form",
            requestedSchema: {
              type: "object",
              properties: {
                q1: { type: "string", title: "Free text" },
                q1_other: { type: "string", title: "Other" },
              },
            },
          },
        }),
        makeDialog({
          kind: "mcp_elicitation",
          payloadJson: {
            serverName: "Antigravity",
            mode: "form",
            requestedSchema: {
              type: "object",
              properties: {
                email: { type: "string", title: "Email", format: "email" },
              },
            },
          },
        }),
        makeDialog({
          kind: "mcp_elicitation",
          payloadJson: {
            serverName: "Antigravity",
            mode: "form",
            requestedSchema: {
              type: "object",
              properties: {
                note: { type: "string", title: "Note", minLength: 5 },
              },
            },
          },
        }),
        makeDialog({
          kind: "mcp_elicitation",
          payloadJson: {
            serverName: "Antigravity",
            mode: "form",
            requestedSchema: {
              type: "object",
              properties: {
                q1: {
                  type: "string",
                  title: "Dup",
                  oneOf: [
                    { const: "1", title: "Same" },
                    { const: "2", title: "Same" },
                  ],
                },
              },
            },
          },
        }),
      ];
      for (const candidate of constrainedCases) {
        expect(isAgentQuestionElicitation(candidate)).toBe(false);
        expect(isAddressedQuestionDialog(candidate)).toBe(false);
      }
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
