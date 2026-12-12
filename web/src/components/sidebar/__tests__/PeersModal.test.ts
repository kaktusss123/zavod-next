import { flushSync, mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type {
  CreatePeerInviteResponse,
  OutboundPeerInfo,
  PeersListResponse,
  ZavodApi,
} from "../../../lib/api.js";
import PeersModal from "../PeersModal.svelte";

function makePeersResponse(
  overrides: Partial<PeersListResponse> = {},
): PeersListResponse {
  return {
    localNode: {
      nodeId: "node-local-12345678",
      name: "work-mac",
      role: "local",
    },
    inbound: [
      {
        peerId: "peer-inbound-abcdef12",
        name: "build-box",
        online: true,
        lastSeenAt: "2026-12-04T01:30:00Z",
      },
    ],
    outbound: [
      {
        id: "out-entry-homelab-1",
        peerId: "node-local-12345678",
        hubNodeId: "hub-homelab-98765432",
        name: "homelab",
        hubUrl: "http://homelab:7420",
        online: false,
        lastError: "dial tcp: connection refused",
      },
    ],
    ...overrides,
  };
}

function createMockApi(overrides: Partial<ZavodApi> = {}): ZavodApi {
  const unimplemented = async () => {
    throw new Error("Unexpected API call");
  };
  return {
    listNodes: unimplemented,
    listKnownProjects: unimplemented,
    getSessionUpload: unimplemented,
    putSessionUpload: unimplemented,
    createSession: unimplemented,
    patchSession: unimplemented,
    deleteSession: unimplemented,
    submitInput: unimplemented,
    steerSession: unimplemented,
    updateQueuedMessageVersion: unimplemented,
    deleteQueuedMessageVersion: unimplemented,
    resumeQueueGuarded: unimplemented,
    stopSession: unimplemented,
    restartSession: unimplemented,
    respondDialog: unimplemented,
    attachProject: unimplemented,
    detachProject: unimplemented,
    inspectWorkspace: unimplemented,
    getLocalDiff: unimplemented,
    readSessionFile: unimplemented,
    listPeers: vi.fn<ZavodApi["listPeers"]>().mockResolvedValue(makePeersResponse()),
    createPeerInvite: unimplemented,
    connectPeer: unimplemented,
    removePeer: unimplemented,
    ...overrides,
  };
}

async function flushPromises(): Promise<void> {
  flushSync();
  await new Promise((resolve) => setTimeout(resolve, 0));
  flushSync();
}

function findButtonByText(text: string): HTMLButtonElement {
  const buttons = Array.from(document.body.querySelectorAll("button"));
  const found = buttons.find((btn) => btn.textContent?.trim() === text);
  if (!found) {
    throw new Error(`Button with text "${text}" not found`);
  }
  return found;
}

function setInput(id: string, value: string): void {
  const input = document.querySelector<HTMLInputElement>(`#${id}`)!;
  input.value = value;
  input.dispatchEvent(new Event("input", { bubbles: true }));
  flushSync();
}

describe("PeersModal", () => {
  let host: HTMLDivElement;

  beforeEach(() => {
    host = document.createElement("div");
    document.body.appendChild(host);
  });

  afterEach(() => {
    host.remove();
    vi.restoreAllMocks();
  });

  it("loads and renders local node, outbound error warning, and inbound peers on open", async () => {
    const listPeers = vi
      .fn<ZavodApi["listPeers"]>()
      .mockResolvedValue(makePeersResponse());
    const api = createMockApi({ listPeers });

    const component = mount(PeersModal, {
      target: host,
      props: {
        open: true,
        api,
        onClose: vi.fn(),
        onPeersChanged: vi.fn(),
      },
    });

    try {
      await flushPromises();

      expect(listPeers).toHaveBeenCalledTimes(1);
      expect(document.body.textContent).toContain("This node: work-mac (node-loc)");
      expect(document.body.textContent).toContain("homelab");
      expect(document.body.textContent).toContain("http://homelab:7420");
      expect(document.body.textContent).toContain("dial tcp: connection refused");
      expect(document.body.textContent).toContain("build-box");
    } finally {
      unmount(component);
    }
  });

  it("auto-fills URL and token on quick-paste of zavod://join code and connects", async () => {
    const initial = makePeersResponse({ inbound: [], outbound: [] });
    const connectedPeer: OutboundPeerInfo = {
      id: "hub-homelab-1",
      peerId: "node-local-12345678",
      hubNodeId: "hub-homelab-1",
      name: "homelab",
      hubUrl: "http://homelab:7420",
      online: true,
      lastError: "",
    };
    const afterConnect = makePeersResponse({
      inbound: [],
      outbound: [connectedPeer],
    });

    const listPeers = vi
      .fn<ZavodApi["listPeers"]>()
      .mockResolvedValueOnce(initial)
      .mockResolvedValueOnce(afterConnect);
    const connectPeer = vi
      .fn<ZavodApi["connectPeer"]>()
      .mockResolvedValue(connectedPeer);
    const onPeersChanged = vi.fn();

    const api = createMockApi({ listPeers, connectPeer });

    const component = mount(PeersModal, {
      target: host,
      props: {
        open: true,
        api,
        onClose: vi.fn(),
        onPeersChanged,
      },
    });

    try {
      await flushPromises();

      const urlInput = document.body.querySelector<HTMLInputElement>("#peer-connect-url");
      const tokenInput = document.body.querySelector<HTMLInputElement>("#peer-connect-token");
      expect(urlInput).not.toBeNull();
      expect(tokenInput).not.toBeNull();

      // Simulate pasting a zavod://join?... invite into the token field
      const pasteEvent = new Event("paste", {
        bubbles: true,
        cancelable: true,
      }) as ClipboardEvent;
      Object.defineProperty(pasteEvent, "clipboardData", {
        value: {
          getData: () =>
            "zavod://join?url=http%3A%2F%2Fhomelab%3A7420%2F&token=one-time-tok",
        },
      });
      tokenInput!.dispatchEvent(pasteEvent);
      flushSync();

      expect(pasteEvent.defaultPrevented).toBe(true);
      expect(urlInput!.value).toBe("http://homelab:7420");
      expect(tokenInput!.value).toBe("one-time-tok");

      const form = urlInput!.closest("form")!;
      form.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
      await flushPromises();

      expect(connectPeer).toHaveBeenCalledWith({
        hubUrl: "http://homelab:7420",
        token: "one-time-tok",
      });
      expect(listPeers).toHaveBeenCalledTimes(2);
      expect(onPeersChanged).toHaveBeenCalledTimes(1);
      expect(urlInput!.value).toBe("");
      expect(tokenInput!.value).toBe("");
      expect(document.body.textContent).toContain("Connected to homelab.");
    } finally {
      unmount(component);
    }
  });

  it("retains a pasted peer key through edits and blocks malformed or insecure direct invites", async () => {
    const pin = "a2".repeat(32);
    const connectPeer = vi.fn<ZavodApi["connectPeer"]>().mockRejectedValue(new Error("offline"));
    const component = mount(PeersModal, {
      target: host, props: { open: true, api: createMockApi({ connectPeer }), onClose: vi.fn() },
    });
    try {
      await flushPromises();
      const submit = () => document.querySelector("#peers-panel-connect form")!
        .dispatchEvent(new Event("submit", { cancelable: true }));
      const code = "zavod://join?url=https://node:7444&token=once&pin=";
      for (const malformed of [code, code + "bad", code + pin + "&pin=" + pin,
        "zavod peer join --hub https://node:7444 --token once --pin"]) {
        setInput("peer-connect-token", malformed);
        submit();
        expect(document.querySelector('[role="alert"]')?.textContent).toContain("fingerprint");
      }
      setInput("peer-connect-token", code + pin);
      setInput("peer-connect-url", "http://127.0.0.1:7444");
      submit();
      expect(connectPeer).not.toHaveBeenCalled();
      setInput("peer-connect-url", "https://node.local:7444");
      setInput("peer-connect-token", "updated");
      submit();
      await flushPromises();
      expect(connectPeer).toHaveBeenCalledWith({ hubUrl: "https://node.local:7444", token: "updated", pin });
      setInput("peer-connect-url", "zavod://join?url=https://normal&token=next");
      submit();
      await flushPromises();
      expect(connectPeer).toHaveBeenLastCalledWith({ hubUrl: "https://normal", token: "next" });
    } finally {
      unmount(component);
    }
  });

  it("uses the direct listener by default and offers ordinary HTTPS separately", async () => {
    const pin = "7c".repeat(32);
    const direct = { url: "https://192.168.1.4:7444", pin };
    const publicUrl = "https://home.example";
    const api = createMockApi({
      listPeers: async () => makePeersResponse({ direct, publicUrl }),
      createPeerInvite: async ({ name }) => ({
        id: "invite", name, token: "once", expiresAt: "2026-12-04T03:00:00Z",
      }),
    });
    const component = mount(PeersModal, {
      target: host, props: { open: true, api, onClose: vi.fn() },
    });
    try {
      await flushPromises();
      document.querySelector<HTMLButtonElement>("#peers-tab-invite")!.click();
      flushSync();
      const url = document.querySelector<HTMLInputElement>("#peer-invite-url")!;
      expect(url.value).toBe(direct.url);
      setInput("peer-invite-name", "laptop");
      setInput("peer-invite-url", "https://node.local:7444");
      findButtonByText("Generate invite").click();
      await flushPromises();
      const code = () => document.querySelector('[data-testid="generated-invite-code"]')?.textContent?.trim();
      expect(code()).toBe(`zavod://join?url=https%3A%2F%2Fnode.local%3A7444&token=once&pin=${pin}`);
      findButtonByText("CLI fallback command").click();
      flushSync();
      expect(document.querySelector('[data-testid="generated-cli-command"]')?.textContent).toContain(`--pin ${pin}`);
      document.querySelector<HTMLInputElement>("#peer-invite-direct")!.click();
      flushSync();
      expect(url.value).toBe(publicUrl);
      setInput("peer-invite-name", "desk");
      findButtonByText("Generate invite").click();
      await flushPromises();
      expect(code()).toBe("zavod://join?url=https%3A%2F%2Fhome.example&token=once");
    } finally {
      unmount(component);
    }
  });

  it("generates an invite code and CLI fallback command in the invite tab", async () => {
    const inviteRes: CreatePeerInviteResponse = {
      id: "inv-42",
      name: "laptop",
      token: "zpi_secret_99",
      expiresAt: "2026-12-04T03:00:00Z",
    };
    const createPeerInvite = vi
      .fn<ZavodApi["createPeerInvite"]>()
      .mockResolvedValue(inviteRes);
    const api = createMockApi({ createPeerInvite });

    const component = mount(PeersModal, {
      target: host,
      props: {
        open: true,
        api,
        onClose: vi.fn(),
      },
    });

    try {
      await flushPromises();

      const inviteTab = document.body.querySelector<HTMLButtonElement>("#peers-tab-invite");
      expect(inviteTab).not.toBeNull();
      inviteTab!.click();
      flushSync();

      const nameInput = document.body.querySelector<HTMLInputElement>("#peer-invite-name");
      const urlInput = document.body.querySelector<HTMLInputElement>("#peer-invite-url");
      expect(nameInput).not.toBeNull();
      expect(urlInput).not.toBeNull();

      nameInput!.value = "laptop";
      nameInput!.dispatchEvent(new Event("input", { bubbles: true }));
      expect(urlInput!.value).toBe("");
      expect(document.body.textContent).toContain("--peer-listen");
      setInput("peer-invite-url", "http://homelab.ts.net:7420/");
      expect(findButtonByText("Generate invite").disabled).toBe(true);
      urlInput!.value = "https://homelab.ts.net:7420/";
      urlInput!.dispatchEvent(new Event("input", { bubbles: true }));
      flushSync();

      const form = nameInput!.closest("form")!;
      form.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
      await flushPromises();

      expect(createPeerInvite).toHaveBeenCalledWith({ name: "laptop" });

      const codeEl = document.body.querySelector('[data-testid="generated-invite-code"]');
      expect(codeEl?.textContent?.trim()).toBe(
        "zavod://join?url=https%3A%2F%2Fhomelab.ts.net%3A7420&token=zpi_secret_99",
      );

      // Expand CLI fallback
      findButtonByText("CLI fallback command").click();
      flushSync();

      const cliEl = document.body.querySelector('[data-testid="generated-cli-command"]');
      expect(cliEl?.textContent?.trim()).toBe(
        "zavod peer join --hub https://homelab.ts.net:7420 --token zpi_secret_99 --name laptop",
      );
    } finally {
      unmount(component);
    }
  });

  it("supports two-step Disconnect for outbound and Revoke for inbound peers", async () => {
    const initial = makePeersResponse();
    const afterOutbound = makePeersResponse({ outbound: [] });
    const afterInbound = makePeersResponse({ outbound: [], inbound: [] });

    const listPeers = vi
      .fn<ZavodApi["listPeers"]>()
      .mockResolvedValueOnce(initial)
      .mockResolvedValueOnce(afterOutbound)
      .mockResolvedValueOnce(afterInbound);
    const removePeer = vi
      .fn<ZavodApi["removePeer"]>()
      .mockResolvedValue({ ok: true });
    const onPeersChanged = vi.fn();

    const api = createMockApi({ listPeers, removePeer });

    const component = mount(PeersModal, {
      target: host,
      props: {
        open: true,
        api,
        onClose: vi.fn(),
        onPeersChanged,
      },
    });

    try {
      await flushPromises();

      // Outbound: click Disconnect -> Confirm -> calls removePeer(peer.id, "outbound")
      findButtonByText("Disconnect").click();
      flushSync();
      expect(removePeer).not.toHaveBeenCalled();

      findButtonByText("Confirm").click();
      await flushPromises();

      expect(removePeer).toHaveBeenNthCalledWith(
        1,
        "out-entry-homelab-1",
        "outbound",
      );
      expect(onPeersChanged).toHaveBeenCalledTimes(1);

      // Inbound: click Revoke -> Confirm -> calls removePeer(peerId, "inbound")
      findButtonByText("Revoke").click();
      flushSync();

      findButtonByText("Confirm").click();
      await flushPromises();

      expect(removePeer).toHaveBeenNthCalledWith(
        2,
        "peer-inbound-abcdef12",
        "inbound",
      );
      expect(onPeersChanged).toHaveBeenCalledTimes(2);
      expect(document.body.textContent).toContain("No peers connected or paired yet.");
    } finally {
      unmount(component);
    }
  });

  it("parses pasted CLI join command in Peer URL and shows error banner on connect failure", async () => {
    const connectPeer = vi
      .fn<ZavodApi["connectPeer"]>()
      .mockRejectedValue(new Error("invalid or expired invite token"));
    const api = createMockApi({ connectPeer });

    const component = mount(PeersModal, {
      target: host,
      props: {
        open: true,
        api,
        onClose: vi.fn(),
      },
    });

    try {
      await flushPromises();

      const urlInput = document.body.querySelector<HTMLInputElement>("#peer-connect-url")!;
      const tokenInput = document.body.querySelector<HTMLInputElement>("#peer-connect-token")!;

      const pasteEvent = new Event("paste", {
        bubbles: true,
        cancelable: true,
      }) as ClipboardEvent;
      Object.defineProperty(pasteEvent, "clipboardData", {
        value: {
          getData: () =>
            "zavod peer join --hub http://100.64.0.2:7420 --token cli_tok_1 --name mac",
        },
      });
      urlInput.dispatchEvent(pasteEvent);
      flushSync();

      expect(urlInput.value).toBe("http://100.64.0.2:7420");
      expect(tokenInput.value).toBe("cli_tok_1");

      urlInput.closest("form")!.dispatchEvent(
        new Event("submit", { bubbles: true, cancelable: true }),
      );
      await flushPromises();

      expect(connectPeer).toHaveBeenCalledWith({
        hubUrl: "http://100.64.0.2:7420",
        token: "cli_tok_1",
      });
      const alert = document.body.querySelector('[role="alert"]');
      expect(alert?.textContent).toContain("invalid or expired invite token");
    } finally {
      unmount(component);
    }
  });

  it("shows background-connecting status when connectPeer returns online: false", async () => {
    const initial = makePeersResponse({ inbound: [], outbound: [] });
    const pendingPeer: OutboundPeerInfo = {
      id: "hub-pending-1",
      peerId: "node-local-12345678",
      hubNodeId: "hub-pending-1",
      name: "homelab",
      hubUrl: "http://homelab:7420",
      online: false,
      lastError: "dial tcp: connection refused",
    };
    const listPeers = vi
      .fn<ZavodApi["listPeers"]>()
      .mockResolvedValueOnce(initial)
      .mockResolvedValueOnce(makePeersResponse({ inbound: [], outbound: [pendingPeer] }));
    const connectPeer = vi
      .fn<ZavodApi["connectPeer"]>()
      .mockResolvedValue(pendingPeer);
    const api = createMockApi({ listPeers, connectPeer });

    const component = mount(PeersModal, {
      target: host,
      props: {
        open: true,
        api,
        onClose: vi.fn(),
      },
    });

    try {
      await flushPromises();

      const urlInput = document.body.querySelector<HTMLInputElement>("#peer-connect-url")!;
      const tokenInput = document.body.querySelector<HTMLInputElement>("#peer-connect-token")!;
      urlInput.value = "http://homelab:7420";
      urlInput.dispatchEvent(new Event("input", { bubbles: true }));
      tokenInput.value = "tok-1";
      tokenInput.dispatchEvent(new Event("input", { bubbles: true }));
      flushSync();

      urlInput.closest("form")!.dispatchEvent(
        new Event("submit", { bubbles: true, cancelable: true }),
      );
      await flushPromises();

      expect(document.body.textContent).toContain(
        "Paired with homelab; connecting in background (dial tcp: connection refused).",
      );
      expect(document.body.textContent).not.toContain("Connected to homelab.");
    } finally {
      unmount(component);
    }
  });

  it("appends execCommand copy fallback textarea inside Dialog.Content container", async () => {
    const inviteRes: CreatePeerInviteResponse = {
      id: "inv-copy",
      name: "laptop",
      token: "tok-copy",
      expiresAt: "2026-12-04T03:00:00Z",
    };
    const createPeerInvite = vi
      .fn<ZavodApi["createPeerInvite"]>()
      .mockResolvedValue(inviteRes);
    const api = createMockApi({ createPeerInvite });

    // Force fallback path by removing navigator.clipboard.
    const originalClipboard = navigator.clipboard;
    Object.defineProperty(navigator, "clipboard", {
      value: undefined,
      configurable: true,
    });

    let textareaParentRole: string | null = null;
    const execCommandMock = vi.fn().mockImplementation(() => {
      const ta = document.body.querySelector("textarea");
      textareaParentRole = ta?.parentElement?.getAttribute("role") ?? null;
      return true;
    });
    const originalExecCommand = document.execCommand;
    document.execCommand = execCommandMock;

    const component = mount(PeersModal, {
      target: host,
      props: {
        open: true,
        api,
        onClose: vi.fn(),
      },
    });

    try {
      await flushPromises();
      document.body.querySelector<HTMLButtonElement>("#peers-tab-invite")!.click();
      flushSync();

      const nameInput = document.body.querySelector<HTMLInputElement>("#peer-invite-name")!;
      setInput("peer-invite-url", "http://127.0.0.1:7420");
      expect(document.body.textContent).toContain("same machine");
      nameInput.value = "laptop";
      nameInput.dispatchEvent(new Event("input", { bubbles: true }));
      flushSync();

      nameInput.closest("form")!.dispatchEvent(
        new Event("submit", { bubbles: true, cancelable: true }),
      );
      await flushPromises();

      findButtonByText("Copy").click();
      await flushPromises();

      expect(execCommandMock).toHaveBeenCalledWith("copy");
      expect(textareaParentRole).toBe("dialog");
      expect(document.body.textContent).toContain("Copied!");
    } finally {
      unmount(component);
      document.execCommand = originalExecCommand;
      Object.defineProperty(navigator, "clipboard", {
        value: originalClipboard,
        configurable: true,
      });
    }
  });

  it("moves initial focus inside the dialog without opening a tooltip while peers are loading", async () => {
    const bgButton = document.createElement("button");
    bgButton.type = "button";
    host.appendChild(bgButton);
    bgButton.focus();

    let finishList!: (res: PeersListResponse) => void;
    const api = createMockApi({
      listPeers: vi.fn<ZavodApi["listPeers"]>(() => new Promise((r) => { finishList = r; })),
    });
    const component = mount(PeersModal, {
      target: host,
      props: { open: true, api, onClose: vi.fn() },
    });

    try {
      await flushPromises();
      const dialog = document.body.querySelector<HTMLElement>('[role="dialog"]')!;
      expect(dialog.contains(document.activeElement)).toBe(true);
      expect(document.body.querySelector('[role="tooltip"]')).toBeNull();

      finishList(makePeersResponse());
      await flushPromises();
      expect(dialog.contains(document.activeElement)).toBe(true);
      expect(document.body.querySelector('[role="tooltip"]')).toBeNull();
    } finally {
      unmount(component);
    }
  });
});
