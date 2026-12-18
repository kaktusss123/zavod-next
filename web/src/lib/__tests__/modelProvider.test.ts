import { describe, expect, it } from "vitest";
import {
  extractProviderOrder,
  groupModelsByProvider,
  matchesModelSearch,
  resolveModelProvider,
  type CatalogModel,
} from "../modelProvider.js";

describe("modelProvider", () => {
  it("resolves explicit provider first and falls back to leading slash only for legacy Pi models", () => {
    expect(
      resolveModelProvider(
        { id: "openrouter/openai/gpt-6-astra", provider: "openrouter" },
        "pi",
      ),
    ).toBe("openrouter");

    // Legacy Pi node without explicit provider field falls back to prefix before first slash
    expect(
      resolveModelProvider(
        { id: "openrouter/openai/gpt-6-astra" },
        "pi",
      ),
    ).toBe("openrouter");
    expect(resolveModelProvider("openai-codex/gpt-5.4", "pi")).toBe("openai-codex");

    // Non-Pi harnesses never synthesize a provider from slashes in IDs
    expect(
      resolveModelProvider({ id: "models/gemini-2.5-pro" }, "agy"),
    ).toBeNull();
    expect(resolveModelProvider("org/gpt-5.4", "codex")).toBeNull();

    // Malformed or slashless Pi IDs return null
    expect(resolveModelProvider("/broken", "pi")).toBeNull();
    expect(resolveModelProvider("broken/", "pi")).toBeNull();
    expect(resolveModelProvider("plain", "pi")).toBeNull();
  });

  it("extracts unique provider order and groups models preserving catalog order", () => {
    const models: CatalogModel[] = [
      { id: "zai/glm-5.3-flash", displayName: "GLM-5.3-Flash", provider: "zai" },
      { id: "openai-codex/gpt-6-astra", displayName: "GPT-6 Astra", provider: "openai-codex" },
      { id: "openai/gpt-6-astra", displayName: "GPT-6 Astra", provider: "openai" },
      { id: "openai-codex/gpt-5.4", displayName: "GPT-5.4", provider: "openai-codex" },
    ];

    expect(extractProviderOrder(models, "pi")).toEqual(["zai", "openai-codex", "openai"]);

    const groups = groupModelsByProvider(models, "pi");
    expect(groups.map((g) => [g.provider, g.models.map((m) => m.id)])).toEqual([
      ["zai", ["zai/glm-5.3-flash"]],
      ["openai-codex", ["openai-codex/gpt-6-astra", "openai-codex/gpt-5.4"]],
      ["openai", ["openai/gpt-6-astra"]],
    ]);
  });

  it("supports multi-token search across provider, displayName, and model id", () => {
    const astraCodex: CatalogModel = {
      id: "openai-codex/gpt-6-astra",
      displayName: "GPT-6 Astra",
      provider: "openai-codex",
    };
    const astraOpenRouter: CatalogModel = {
      id: "openrouter/openai/gpt-6-astra",
      displayName: "GPT-6 Astra",
      provider: "openrouter",
    };

    expect(matchesModelSearch(astraCodex, "codex astra", "pi")).toBe(true);
    expect(matchesModelSearch(astraOpenRouter, "codex astra", "pi")).toBe(false);
    expect(matchesModelSearch(astraOpenRouter, "openrouter gpt-6", "pi")).toBe(true);
    expect(matchesModelSearch(astraCodex, "   ", "pi")).toBe(true);
  });
});
