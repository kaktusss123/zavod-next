import { describe, expect, it } from "vitest";
import {
  formatLaunchCommand,
  formatLaunchEnv,
  parseLaunchCommand,
  parseLaunchEnv,
} from "../harnessLaunch.js";

describe("parseLaunchCommand and formatLaunchCommand", () => {
  it("returns empty argv for empty or whitespace-only input", () => {
    expect(parseLaunchCommand("")).toEqual({ ok: true, argv: [] });
    expect(parseLaunchCommand("   \t\n  ")).toEqual({ ok: true, argv: [] });
  });

  it("splits plain, single-quoted, double-quoted, and backslash-escaped arguments", () => {
    expect(parseLaunchCommand("proxychains4 -q agy")).toEqual({
      ok: true,
      argv: ["proxychains4", "-q", "agy"],
    });

    expect(
      parseLaunchCommand("'/opt/my tools/wrapper' 'keep \"quotes\" and \\slash'"),
    ).toEqual({
      ok: true,
      argv: ["/opt/my tools/wrapper", 'keep "quotes" and \\slash'],
    });

    expect(
      parseLaunchCommand(
        '"/opt/my tools/wrapper" "a\\"b\\\\c" "it\'s fine" --cfg="/tmp/a b/c.json"',
      ),
    ).toEqual({
      ok: true,
      argv: [
        "/opt/my tools/wrapper",
        'a"b\\c',
        "it's fine",
        "--cfg=/tmp/a b/c.json",
      ],
    });

    expect(
      parseLaunchCommand("/usr/local/my\\ bin/codex --flag=hello\\ world"),
    ).toEqual({
      ok: true,
      argv: ["/usr/local/my bin/codex", "--flag=hello world"],
    });
  });

  it("rejects unclosed quotes, trailing backslash, NUL bytes, and > 64 args", () => {
    expect(parseLaunchCommand("proxychains4 'unclosed")).toEqual({
      ok: false,
      error: "Незакрытая кавычка в команде запуска.",
    });
    expect(parseLaunchCommand('proxychains4 "unclosed')).toEqual({
      ok: false,
      error: "Незакрытая кавычка в команде запуска.",
    });
    expect(parseLaunchCommand('proxychains4 "escaped quote\\"')).toEqual({
      ok: false,
      error: "Незакрытая кавычка в команде запуска.",
    });

    const trailingEscape = parseLaunchCommand("proxychains4 \\");
    expect(trailingEscape.ok).toBe(false);

    const nulByte = parseLaunchCommand("agy\0--flag");
    expect(nulByte.ok).toBe(false);

    const maxAllowed = Array.from({ length: 64 }, (_, i) => `arg${i}`).join(" ");
    const ok64 = parseLaunchCommand(maxAllowed);
    expect(ok64.ok).toBe(true);
    if (ok64.ok) expect(ok64.argv).toHaveLength(64);

    const tooMany = Array.from({ length: 65 }, (_, i) => `arg${i}`).join(" ");
    const err65 = parseLaunchCommand(tooMany);
    expect(err65.ok).toBe(false);
  });

  it("formats cleanly and round-trips losslessly with parseLaunchCommand", () => {
    expect(formatLaunchCommand([])).toBe("");
    expect(formatLaunchCommand(["proxychains4", "-q", "agy"])).toBe(
      "proxychains4 -q agy",
    );

    const cases: string[][] = [
      ["/path/with spaces/agy", "--profile=work"],
      ["wrapper", "it's a 'test'", 'quote "here"', 'both \' and " and \\slash'],
      ["C:\\Program Files\\Tool\\run.exe", "plain\\backslash"],
      ["wrapper", "", "after-empty"],
      ["env", "MSG=line1\nline2", "TAB=a\tb"],
      ["/путь/с пробелом/среда", "--name=тест"],
    ];

    for (const argv of cases) {
      const formatted = formatLaunchCommand(argv);
      const reparsed = parseLaunchCommand(formatted);
      expect(reparsed).toEqual({ ok: true, argv });
    }

    const emptyExec = parseLaunchCommand('"" agy');
    expect(emptyExec.ok).toBe(false);
    const wsExec = parseLaunchCommand('"   " agy');
    expect(wsExec.ok).toBe(false);
  });
});

describe("parseLaunchEnv and formatLaunchEnv", () => {
  it("parses KEY=VALUE lines, comments, blank lines, export prefix, outer quotes, and '=' inside values", () => {
    const raw = [
      "",
      "  # proxy settings from ~/.zshrc",
      'export HTTPS_PROXY="http://proxy.local:8080?user=a&pass=b=c"',
      "export   HTTP_PROXY='http://proxy.local:8080'",
      "NO_PROXY=localhost,127.0.0.1,.internal",
      "TOKEN=YWJjMTIz==",
      'ESCAPED="hello \\"world\\" \\\\path"',
      'RAW_JSON={"a":"b","c":"d"}',
      'MULTI_QUOTES="a" "b"',
      "EMPTY=",
      'EMPTY_QUOTED=""',
      "export=literal-export-key",
    ].join("\r\n");

    expect(parseLaunchEnv(raw)).toEqual({
      ok: true,
      env: {
        HTTPS_PROXY: "http://proxy.local:8080?user=a&pass=b=c",
        HTTP_PROXY: "http://proxy.local:8080",
        NO_PROXY: "localhost,127.0.0.1,.internal",
        TOKEN: "YWJjMTIz==",
        ESCAPED: 'hello "world" \\path',
        RAW_JSON: '{"a":"b","c":"d"}',
        MULTI_QUOTES: '"a" "b"',
        EMPTY: "",
        EMPTY_QUOTED: "",
        export: "literal-export-key",
      },
    });
  });

  it("rejects missing '=', empty or whitespace keys, reserved keys, NUL bytes, and > 128 variables with line numbers", () => {
    const noEq = parseLaunchEnv("HTTPS_PROXY=http://a\nBROKEN_LINE");
    expect(noEq.ok).toBe(false);
    if (!noEq.ok) expect(noEq.error).toContain("Строка 2");

    const emptyKey = parseLaunchEnv("\n\n=value");
    expect(emptyKey.ok).toBe(false);
    if (!emptyKey.ok) expect(emptyKey.error).toContain("Строка 3");

    const spacedKey = parseLaunchEnv("BAD KEY=1");
    expect(spacedKey.ok).toBe(false);
    if (!spacedKey.ok) expect(spacedKey.error).toContain("Строка 1");

    const trailingSpaceKey = parseLaunchEnv("BAD_KEY =1");
    expect(trailingSpaceKey.ok).toBe(false);
    if (!trailingSpaceKey.ok) expect(trailingSpaceKey.error).toContain("Строка 1");

    const reserved1 = parseLaunchEnv("FOO=1\nZAVOD_WATCHDOG_MODE=off");
    expect(reserved1.ok).toBe(false);
    if (!reserved1.ok) {
      expect(reserved1.error).toContain("Строка 2");
      expect(reserved1.error).toContain("ZAVOD_WATCHDOG_MODE");
    }

    const reservedLower = parseLaunchEnv("zavod_watchdog_mode=1");
    expect(reservedLower.ok).toBe(false);
    const reservedMixed = parseLaunchEnv("Zavod_Parent_Watchdog_FD=3");
    expect(reservedMixed.ok).toBe(false);

    // Values literally wrapped in matching quotes round-trip losslessly.
    const quotedVals = {
      DOUBLE_QUOTED: '"hello"',
      SINGLE_QUOTED: "'world'",
      BOTH_QUOTES: `'"mixed"'`,
      PLAIN: "http://127.0.0.1:8080",
    };
    const formatted = formatLaunchEnv(quotedVals);
    expect(formatted).toContain("PLAIN=http://127.0.0.1:8080");
    expect(parseLaunchEnv(formatted)).toEqual({ ok: true, env: quotedVals });

    const reserved2 = parseLaunchEnv("export ZAVOD_PARENT_WATCHDOG_FD=9");
    expect(reserved2.ok).toBe(false);
    if (!reserved2.ok) {
      expect(reserved2.error).toContain("Строка 1");
      expect(reserved2.error).toContain("ZAVOD_PARENT_WATCHDOG_FD");
    }

    const nulErr = parseLaunchEnv("FOO=bar\0baz");
    expect(nulErr.ok).toBe(false);
    if (!nulErr.ok) expect(nulErr.error).toContain("Строка 1");

    // 128 distinct variables (plus duplicate override) is valid
    const lines128 = Array.from({ length: 128 }, (_, i) => `VAR_${i}=val_${i}`);
    lines128.push("VAR_0=updated");
    const ok128 = parseLaunchEnv(lines128.join("\n"));
    expect(ok128.ok).toBe(true);
    if (ok128.ok) {
      expect(Object.keys(ok128.env)).toHaveLength(128);
      expect(ok128.env.VAR_0).toBe("updated");
    }

    const lines129 = Array.from({ length: 129 }, (_, i) => `VAR_${i}=val_${i}`);
    const err129 = parseLaunchEnv(lines129.join("\n"));
    expect(err129.ok).toBe(false);
    if (!err129.ok) expect(err129.error).toContain("Строка 129");
  });

  it("formats env alphabetically as plain KEY=VALUE lines and round-trips cleanly", () => {
    expect(formatLaunchEnv({})).toBe("");
    const env = {
      NO_PROXY: "localhost,127.0.0.1",
      ALL_PROXY: "socks5h://127.0.0.1:1080",
      HTTPS_PROXY: "http://proxy:8080?a=1",
    };
    const formatted = formatLaunchEnv(env);
    expect(formatted).toBe(
      [
        "ALL_PROXY=socks5h://127.0.0.1:1080",
        "HTTPS_PROXY=http://proxy:8080?a=1",
        "NO_PROXY=localhost,127.0.0.1",
      ].join("\n"),
    );
    expect(parseLaunchEnv(formatted)).toEqual({ ok: true, env });
  });
});
