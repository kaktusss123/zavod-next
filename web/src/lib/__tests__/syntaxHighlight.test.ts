import { describe, expect, it } from "vitest";
import {
  detectSyntaxLanguage,
  splitTokensWithMatches,
  tokenizeCodeLine,
} from "../syntaxHighlight.js";

describe("syntaxHighlight", () => {
  it("detects common repository file languages", () => {
    expect(detectSyntaxLanguage("src/stores/composer.ts")).toBe("ts");
    expect(detectSyntaxLanguage("src/App.svelte")).toBe("ts");
    expect(detectSyntaxLanguage("internal/api/server.go")).toBe("go");
    expect(detectSyntaxLanguage("scripts/check.py")).toBe("py");
    expect(detectSyntaxLanguage("package.json")).toBe("json");
    expect(detectSyntaxLanguage("unknown.bin")).toBe("plain");
  });

  it("tokenizes TypeScript lines losslessly", () => {
    const line = 'export const count: MyType = 42; // keep "ok"';
    const tokens = tokenizeCodeLine(line, "ts");
    expect(tokens.map((t) => t.text).join("")).toBe(line);
    expect(tokens.some((t) => t.kind === "keyword" && t.text === "export")).toBe(true);
    expect(tokens.some((t) => t.kind === "type" && t.text === "MyType")).toBe(true);
    expect(tokens.some((t) => t.kind === "number" && t.text === "42")).toBe(true);
    expect(tokens.some((t) => t.kind === "comment" && t.text.includes("// keep"))).toBe(true);
  });

  it("handles Go raw backtick strings with trailing backslash without bleeding", () => {
    const line = 'const raw = `C:\\` // comment';
    const tokens = tokenizeCodeLine(line, "go");
    expect(tokens.map((t) => t.text).join("")).toBe(line);
    expect(tokens.some((t) => t.kind === "string" && t.text === "`C:\\`")).toBe(true);
    expect(tokens.some((t) => t.kind === "comment" && t.text === "// comment")).toBe(true);
  });

  it("tokenizes JSON keys as properties and values by type", () => {
    const line = '  "enabled": true,';
    const tokens = tokenizeCodeLine(line, "json");
    expect(tokens.map((t) => t.text).join("")).toBe(line);
    expect(tokens.some((t) => t.kind === "property" && t.text === '"enabled"')).toBe(true);
    expect(tokens.some((t) => t.kind === "keyword" && t.text === "true")).toBe(true);
  });

  it("splits syntax tokens cleanly around in-file search match spans", () => {
    const line = 'const draft = "draftKey";';
    const tokens = tokenizeCodeLine(line, "ts");
    const segments = splitTokensWithMatches(tokens, [
      { start: 6, end: 11, matchIdx: 0 },
      { start: 15, end: 20, matchIdx: 1 },
    ]);
    expect(segments.map((s) => s.text).join("")).toBe(line);
    expect(segments.filter((s) => s.matchIdx === 0).map((s) => s.text).join("")).toBe("draft");
    expect(segments.filter((s) => s.matchIdx === 1).map((s) => s.text).join("")).toBe("draft");
  });
});
