import { flushSync, mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Schemas } from "../../gen/client.js";
import JiraIssuePicker from "../feed/JiraIssuePicker.svelte";
import { flushAll } from "./shellFixtures.js";

type Issue = Schemas["JiraIssue"];
type Result = Schemas["JiraLookupResult"];

const JIRA_SITE = "https://jira.example.org";

function makeIssue(overrides: Partial<Issue> & Pick<Issue, "key" | "title">): Issue {
  return {
    url: `${JIRA_SITE}/browse/${overrides.key}`,
    status: "В работе",
    statusCategory: "indeterminate",
    ...overrides,
  };
}

async function flush() {
  await flushAll();
  await new Promise((r) => setTimeout(r, 0));
  await flushAll();
}

describe("JiraIssuePicker search UX", () => {
  let target: HTMLDivElement;

  beforeEach(() => {
    target = document.createElement("div");
    document.body.appendChild(target);
  });

  afterEach(() => {
    target.remove();
    vi.useRealTimers();
  });

  it("filters loaded personal tasks immediately while server search is in flight and splits results into mine and others", async () => {
    const mineOpen: Issue[] = [
      makeIssue({ key: "EVODP-13570", title: "[Metastore] Автоматический скраппер", status: "Открыт", statusCategory: "new", mine: true }),
      makeIssue({ key: "EVODP-11442", title: "[Trino] BE.Плагин для AI functions", mine: true }),
      makeIssue({ key: "PROFFCOMM-742", title: "Согласовать квоты AI шлюза", mine: true }),
    ];

    let resolveRemote!: (res: Result) => void;
    const lookupJiraIssues = vi
      .fn()
      .mockResolvedValueOnce({ issues: mineOpen, truncated: false })
      .mockReturnValueOnce(new Promise<Result>((resolve) => { resolveRemote = resolve; }));

    const onSelectTask = vi.fn();
    const comp = mount(JiraIssuePicker, {
      target,
      props: {
        nodeId: "node-1",
        mode: "session-task",
        api: {
          status: vi.fn().mockResolvedValue({
            connections: [
              {
                product: "jira",
                edition: "datacenter",
                baseUrl: JIRA_SITE,
                cloudId: "",
                email: "",
                account: "Alex",
                scope: ["*"],
              },
            ],
          }),
          lookupJiraIssues,
        },
        onSelectTask,
      },
    });
    await flush();

    const input = target.querySelector<HTMLInputElement>('[aria-label="Поиск задачи Jira"]')!;
    input.value = "ai";
    input.dispatchEvent(new Event("input", { bubbles: true }));
    flushSync();

    // Immediately keeps matching personal tasks visible before server replies.
    const localRows = Array.from(target.querySelectorAll<HTMLButtonElement>(".jpRow"));
    expect(localRows.map((r) => r.textContent)).toEqual(
      expect.arrayContaining([
        expect.stringContaining("EVODP-11442"),
        expect.stringContaining("PROFFCOMM-742"),
      ]),
    );
    expect(target.textContent).not.toContain("EVODP-13570");
    expect(target.querySelectorAll("mark.jpMatch").length).toBeGreaterThan(0);

    // Submit triggers server search immediately without waiting for debounce.
    input.form!.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
    await flush();
    expect(lookupJiraIssues).toHaveBeenCalledTimes(2);
    expect(lookupJiraIssues.mock.calls[1][1].query).toBe("ai");

    // Server replies with mine + others (omitting `mine` on non-mine items, matching HTTP wire format).
    resolveRemote({
      issues: [
        mineOpen[1],
        makeIssue({ key: "EV07D-2728", title: "TerraForm 2.1 AI adoption", status: "Backlog", statusCategory: "new", assignee: "M. Orlov" }),
      ],
      truncated: false,
    });
    await flush();

    // Trailing whitespace keeps settled server results without re-querying Jira.
    input.value = "ai ";
    input.dispatchEvent(new Event("input", { bubbles: true }));
    flushSync();
    expect(lookupJiraIssues).toHaveBeenCalledTimes(2);

    const mineSection = target.querySelector('[data-section="mine"]')!;
    const othersSection = target.querySelector('[data-section="others"]')!;
    expect(mineSection.textContent).toContain("Мои задачи");
    expect(mineSection.textContent).toContain("EVODP-11442");
    expect(othersSection.textContent).toContain("Другие в Jira");
    expect(othersSection.textContent).toContain("EV07D-2728");
    expect(othersSection.textContent).toContain("M. Orlov");

    // Single Enter selects the active first row in session-task mode.
    input.form!.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
    await flush();
    expect(onSelectTask).toHaveBeenCalledWith({
      key: "EVODP-11442",
      title: "[Trino] BE.Плагин для AI functions",
      url: `${JIRA_SITE}/browse/EVODP-11442`,
      source: "jira",
    });

    unmount(comp);
  });

  it("matches numeric issue suffix locally, shows helpful empty state across multiple projects, and clears query on Escape", async () => {
    const mineOpen: Issue[] = [
      makeIssue({ key: "EVODP-11442", title: "[Trino] BE.Плагин для AI functions", mine: true }),
      makeIssue({ key: "PROFFCOMM-742", title: "Another project task", mine: true }),
    ];

    const lookupJiraIssues = vi
      .fn()
      .mockResolvedValueOnce({ issues: mineOpen, truncated: false })
      .mockResolvedValueOnce({ issues: [], truncated: false });

    const comp = mount(JiraIssuePicker, {
      target,
      props: {
        nodeId: "node-1",
        mode: "session-task",
        api: {
          status: vi.fn().mockResolvedValue({
            connections: [
              {
                product: "jira",
                edition: "datacenter",
                baseUrl: JIRA_SITE,
                cloudId: "",
                email: "",
                account: "Alex",
                scope: ["*"],
              },
            ],
          }),
          lookupJiraIssues,
        },
        onSelectTask: vi.fn(),
      },
    });
    await flush();

    const input = target.querySelector<HTMLInputElement>('[aria-label="Поиск задачи Jira"]')!;

    // Typing digits matches EVODP-11442 locally at 0ms.
    input.value = "11442";
    input.dispatchEvent(new Event("input", { bubbles: true }));
    flushSync();
    expect(target.querySelectorAll(".jpRow")).toHaveLength(1);
    expect(target.textContent).toContain("EVODP-11442");

    // Typing unknown digits and submitting shows multi-project numeric guidance.
    input.value = "99999";
    input.dispatchEvent(new Event("input", { bubbles: true }));
    input.form!.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
    await flush();
    expect(target.textContent).toContain("По номеру «99999» задач не найдено");
    expect(target.textContent).toContain("EVODP, PROFFCOMM");
    expect(target.textContent).toContain("TEAM-99999");

    // Escape clears query first and restores my open issues without propagating.
    const esc = new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true });
    const parentSpy = vi.fn();
    target.addEventListener("keydown", parentSpy);
    input.dispatchEvent(esc);
    await flush();
    expect(input.value).toBe("");
    expect(parentSpy).not.toHaveBeenCalled();
    expect(target.textContent).toContain("Мои открытые задачи");

    unmount(comp);
  });
});
