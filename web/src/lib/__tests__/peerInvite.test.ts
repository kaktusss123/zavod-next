import { describe, expect, it } from "vitest";
import {
  formatInviteCode,
  formatJoinCliCommand,
  parseInviteInput,
} from "../peerInvite.js";

describe("peerInvite helpers", () => {
  it("round-trips a direct peer key in both invite formats", () => {
    const hubUrl = "https://192.168.1.4:7444";
    const pin = "4c".repeat(32);
    const expected = { hubUrl, token: "one-use", pin };
    expect(parseInviteInput(formatInviteCode(hubUrl, "one-use", pin))).toEqual(expected);
    expect(parseInviteInput(formatJoinCliCommand(hubUrl, "one-use", "mac", pin))).toEqual(expected);
    expect(parseInviteInput(`zavod peer join --pin=${pin} --token one-use --hub ${hubUrl}`)).toEqual(expected);
  });

  it("preserves the pin when pasting a join command with the installed binary name", () => {
    const hubUrl = "https://192.168.1.4:7444";
    const pin = "4c".repeat(32);
    const args = `peer join --hub ${hubUrl} --token one-use --pin ${pin}`;
    expect(parseInviteInput(`~/.local/bin/zavod-next ${args}`)).toEqual({ hubUrl, token: "one-use", pin });
    expect(parseInviteInput(`zavod-next-update ${args}`)).toBeNull();
  });

  it("round-trips zavod://join invite codes and normalizes trailing slashes", () => {
    const code = formatInviteCode("  http://homelab:7420///  ", "  zpi_tok+123/==  ");
    expect(code).toBe(
      "zavod://join?url=http%3A%2F%2Fhomelab%3A7420&token=zpi_tok%2B123%2F%3D%3D",
    );

    expect(parseInviteInput(code)).toEqual({
      hubUrl: "http://homelab:7420",
      token: "zpi_tok+123/==",
    });
  });

  it("parses zavod://join URIs case-insensitively with surrounding whitespace", () => {
    const parsed = parseInviteInput(
      "  \n  ZAVOD://JOIN?url=https%3A%2F%2Fhub.ts.net%2F&token=secret-42 \t ",
    );
    expect(parsed).toEqual({
      hubUrl: "https://hub.ts.net",
      token: "secret-42",
    });
  });

  it("parses CLI join commands printed by zavod peer invite", () => {
    expect(
      parseInviteInput(
        "zavod peer join --hub http://homelab:7420/ --token abc123 --name work-mac",
      ),
    ).toEqual({
      hubUrl: "http://homelab:7420",
      token: "abc123",
    });

    expect(
      parseInviteInput(
        '  /usr/local/bin/zavod peer join --token="tok_xyz" --hub=\'https://hub.example:7420/\'  ',
      ),
    ).toEqual({
      hubUrl: "https://hub.example:7420",
      token: "tok_xyz",
    });

    expect(
      parseInviteInput(
        "Join command:\n  zavod peer join -hub http://100.64.0.1:7420 -token t_999 -name laptop",
      ),
    ).toEqual({
      hubUrl: "http://100.64.0.1:7420",
      token: "t_999",
    });
  });

  it("parses hyphen-prefixed base64url tokens in CLI join commands without misclassifying flags", () => {
    expect(
      parseInviteInput(
        "zavod peer join --hub http://homelab:7420 --token -abc_def-123 --name work-mac",
      ),
    ).toEqual({
      hubUrl: "http://homelab:7420",
      token: "-abc_def-123",
    });

    expect(
      parseInviteInput(
        "zavod peer join --hub http://homelab:7420 --token --doubleDashTok_9 --name work-mac",
      ),
    ).toEqual({
      hubUrl: "http://homelab:7420",
      token: "--doubleDashTok_9",
    });

    // Missing token followed by a known flag must NOT consume the known flag as token.
    expect(
      parseInviteInput(
        "zavod peer join --token --name work-mac --hub http://homelab:7420",
      ),
    ).toEqual({
      hubUrl: "http://homelab:7420",
    });
  });

  it("ignores <hub-url> placeholder in CLI paste while preserving token", () => {
    expect(
      parseInviteInput(
        "zavod peer join --hub <hub-url> --token only_token_123 --name laptop",
      ),
    ).toEqual({
      token: "only_token_123",
    });
  });

  it("returns null for plain URLs, plain tokens, and malformed invite strings", () => {
    expect(parseInviteInput("")).toBeNull();
    expect(parseInviteInput("   ")).toBeNull();
    expect(parseInviteInput("http://homelab:7420")).toBeNull();
    expect(parseInviteInput("https://hub.example/api/peers")).toBeNull();
    expect(parseInviteInput("zpi_plain_token_only")).toBeNull();
    expect(parseInviteInput("zavod://join")).toBeNull();
    expect(parseInviteInput("zavod://join?foo=bar")).toBeNull();
    expect(parseInviteInput("zavod://other?url=http://a&token=b")).toBeNull();
    expect(parseInviteInput("zavod peer join --name only-name")).toBeNull();
  });

  it("formats CLI fallback commands cleanly with optional shell quoting", () => {
    expect(
      formatJoinCliCommand("http://homelab:7420/", "abc123", "work-mac"),
    ).toBe("zavod peer join --hub http://homelab:7420 --token abc123 --name work-mac");

    expect(formatJoinCliCommand("http://homelab:7420", "abc123")).toBe(
      "zavod peer join --hub http://homelab:7420 --token abc123",
    );

    expect(
      formatJoinCliCommand("https://hub.example/", "tok 1", "Work's Mac"),
    ).toBe(
      "zavod peer join --hub https://hub.example --token 'tok 1' --name 'Work'\\''s Mac'",
    );
  });
});
