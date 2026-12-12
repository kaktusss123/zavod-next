import type { TokenUsage } from "./xray.js";

/**
 * Per-1M-token USD reference rates used to estimate session and subagent cost
 * when a harness reports token counts without an authoritative `costUsd`.
 */
export interface ModelPricingEntry {
  readonly id: string;
  readonly label: string;
  /** USD per 1M uncached input tokens. */
  readonly inputPerMillion: number;
  /** USD per 1M output tokens. */
  readonly outputPerMillion: number;
  /** USD per 1M cache-read input tokens. */
  readonly cacheReadPerMillion: number;
  /** USD per 1M cache-write input tokens (defaults to inputPerMillion when omitted). */
  readonly cacheWritePerMillion?: number;
}

interface PricingRule {
  readonly match: (normalizedModelId: string) => boolean;
  readonly entry: ModelPricingEntry;
}

const PRICING_RULES: readonly PricingRule[] = [
  // Anthropic Claude (most specific variants first)
  {
    match: (m) =>
      /(?:claude[-_.]?)?(?:(?:4[-_.][5-9]|[5-9](?:[-_.]\d+)?)[-_.]?opus|opus[-_.]?(?:4[-_.][5-9]|[5-9]))/.test(
        m,
      ),
    entry: {
      id: "claude-opus-4.5+",
      label: "Claude Opus",
      inputPerMillion: 5.0,
      outputPerMillion: 25.0,
      cacheReadPerMillion: 0.5,
      cacheWritePerMillion: 6.25,
    },
  },
  {
    match: (m) =>
      /(?:claude[-_.]?(?:\d+(?:[-_.]\d+)?[-_.]?)?opus|\bopus[-_.]?[34]\b)/.test(m),
    entry: {
      id: "claude-opus",
      label: "Claude Opus",
      inputPerMillion: 15.0,
      outputPerMillion: 75.0,
      cacheReadPerMillion: 1.5,
      cacheWritePerMillion: 18.75,
    },
  },
  {
    match: (m) =>
      /(?:claude[-_.]?(?:\d+(?:[-_.]\d+)?[-_.]?)?sonnet|\bsonnet[-_.]?[345])/.test(m),
    entry: {
      id: "claude-sonnet",
      label: "Claude Sonnet",
      inputPerMillion: 3.0,
      outputPerMillion: 15.0,
      cacheReadPerMillion: 0.3,
      cacheWritePerMillion: 3.75,
    },
  },
  {
    match: (m) => /claude[-_.]?3[-_.]?5[-_.]?haiku/.test(m),
    entry: {
      id: "claude-3.5-haiku",
      label: "Claude 3.5 Haiku",
      inputPerMillion: 0.8,
      outputPerMillion: 4.0,
      cacheReadPerMillion: 0.08,
      cacheWritePerMillion: 1.0,
    },
  },
  {
    match: (m) =>
      /(?:claude[-_.]?(?:\d+(?:[-_.]\d+)?[-_.]?)?haiku|\bhaiku[-_.]?[345])/.test(m),
    entry: {
      id: "claude-haiku",
      label: "Claude Haiku",
      inputPerMillion: 1.0,
      outputPerMillion: 5.0,
      cacheReadPerMillion: 0.1,
      cacheWritePerMillion: 1.25,
    },
  },

  // Google Gemini
  {
    match: (m) => /gemini.*flash[-_.]?lite/.test(m) || m === "flash_lite" || m === "flash-lite",
    entry: {
      id: "gemini-flash-lite",
      label: "Gemini Flash-Lite",
      inputPerMillion: 0.1,
      outputPerMillion: 0.4,
      cacheReadPerMillion: 0.025,
      cacheWritePerMillion: 0.1,
    },
  },
  {
    match: (m) => /gemini.*flash/.test(m) || m === "flash",
    entry: {
      id: "gemini-flash",
      label: "Gemini Flash",
      inputPerMillion: 0.3,
      outputPerMillion: 2.5,
      cacheReadPerMillion: 0.075,
      cacheWritePerMillion: 0.3,
    },
  },
  {
    match: (m) => /gemini.*(?:pro|neon)/.test(m) || m === "neon",
    entry: {
      id: "gemini-pro",
      label: "Gemini Pro",
      inputPerMillion: 1.25,
      outputPerMillion: 10.0,
      cacheReadPerMillion: 0.3125,
      cacheWritePerMillion: 1.25,
    },
  },

  // OpenAI / Codex (match versioned nano/mini variants BEFORE generic rules)
  {
    match: (m) => /^gpt-5\.4[-_.]?nano\b/.test(m),
    entry: {
      id: "gpt-5.4-nano",
      label: "GPT-5.4 Nano",
      inputPerMillion: 0.2,
      outputPerMillion: 1.25,
      cacheReadPerMillion: 0.02,
    },
  },
  {
    match: (m) => /^gpt-5\.4[-_.]?mini\b/.test(m),
    entry: {
      id: "gpt-5.4-mini",
      label: "GPT-5.4 Mini",
      inputPerMillion: 0.75,
      outputPerMillion: 4.5,
      cacheReadPerMillion: 0.075,
    },
  },
  {
    match: (m) =>
      /^gpt-[56](?:\.\d+)?(?:[-_.]?codex)?[-_.]?nano\b/.test(m) ||
      /^gpt-4\.1[-_.]?nano\b/.test(m),
    entry: {
      id: "gpt-nano",
      label: "GPT Nano",
      inputPerMillion: 0.05,
      outputPerMillion: 0.4,
      cacheReadPerMillion: 0.005,
    },
  },
  {
    match: (m) => /^gpt-[56](?:\.\d+)?(?:[-_.]?codex)?[-_.]?mini\b/.test(m),
    entry: {
      id: "gpt-5-mini",
      label: "GPT-5 Mini",
      inputPerMillion: 0.25,
      outputPerMillion: 2.0,
      cacheReadPerMillion: 0.025,
    },
  },
  {
    match: (m) => /^gpt-6(?:\.\d+)?/.test(m),
    entry: {
      id: "gpt-6",
      label: "GPT-6",
      inputPerMillion: 2.5,
      outputPerMillion: 15.0,
      cacheReadPerMillion: 0.25,
    },
  },
  {
    match: (m) => /^gpt-5\.5\b/.test(m),
    entry: {
      id: "gpt-5.5",
      label: "GPT-5.5",
      inputPerMillion: 5.0,
      outputPerMillion: 30.0,
      cacheReadPerMillion: 0.5,
    },
  },
  {
    match: (m) => /^gpt-5\.4\b/.test(m),
    entry: {
      id: "gpt-5.4",
      label: "GPT-5.4",
      inputPerMillion: 2.5,
      outputPerMillion: 15.0,
      cacheReadPerMillion: 0.25,
    },
  },
  {
    match: (m) => /^gpt-5\.[1-9]/.test(m) || /^gpt-5.*codex/.test(m),
    entry: {
      id: "gpt-5-codex",
      label: "GPT-5 Codex",
      inputPerMillion: 1.75,
      outputPerMillion: 14.0,
      cacheReadPerMillion: 0.175,
    },
  },
  {
    match: (m) => /^gpt-5\b/.test(m),
    entry: {
      id: "gpt-5",
      label: "GPT-5",
      inputPerMillion: 1.25,
      outputPerMillion: 10.0,
      cacheReadPerMillion: 0.125,
    },
  },
  {
    match: (m) => /^gpt-4o[-_.]?mini\b/.test(m),
    entry: {
      id: "gpt-4o-mini",
      label: "GPT-4o Mini",
      inputPerMillion: 0.15,
      outputPerMillion: 0.6,
      cacheReadPerMillion: 0.075,
    },
  },
  {
    match: (m) => /^gpt-4\.1[-_.]?mini\b/.test(m),
    entry: {
      id: "gpt-4.1-mini",
      label: "GPT-4.1 Mini",
      inputPerMillion: 0.4,
      outputPerMillion: 1.6,
      cacheReadPerMillion: 0.1,
    },
  },
  {
    match: (m) => /^gpt-4\.1\b/.test(m),
    entry: {
      id: "gpt-4.1",
      label: "GPT-4.1",
      inputPerMillion: 2.0,
      outputPerMillion: 8.0,
      cacheReadPerMillion: 0.5,
    },
  },
  {
    match: (m) => /^gpt-4o\b/.test(m),
    entry: {
      id: "gpt-4o",
      label: "GPT-4o",
      inputPerMillion: 2.5,
      outputPerMillion: 10.0,
      cacheReadPerMillion: 1.25,
    },
  },
  {
    match: (m) => /^o3[-_.]?pro\b/.test(m),
    entry: {
      id: "o3-pro",
      label: "o3-pro",
      inputPerMillion: 20.0,
      outputPerMillion: 80.0,
      cacheReadPerMillion: 5.0,
    },
  },
  {
    match: (m) => /^o[34][-_.]?mini\b/.test(m),
    entry: {
      id: "o-mini",
      label: "o4-mini",
      inputPerMillion: 1.1,
      outputPerMillion: 4.4,
      cacheReadPerMillion: 0.275,
    },
  },
  {
    match: (m) => /^o3\b/.test(m),
    entry: {
      id: "o3",
      label: "o3",
      inputPerMillion: 2.0,
      outputPerMillion: 8.0,
      cacheReadPerMillion: 0.5,
    },
  },

  // DeepSeek & Opencode
  {
    match: (m) => /deepseek[-_.]?(?:r1|reasoner)/.test(m),
    entry: {
      id: "deepseek-r1",
      label: "DeepSeek R1",
      inputPerMillion: 0.55,
      outputPerMillion: 2.19,
      cacheReadPerMillion: 0.14,
    },
  },
  {
    match: (m) => /deepseek/.test(m),
    entry: {
      id: "deepseek",
      label: "DeepSeek",
      inputPerMillion: 0.27,
      outputPerMillion: 1.1,
      cacheReadPerMillion: 0.07,
    },
  },
  {
    match: (m) => /muse[-_.]?spark/.test(m),
    entry: {
      id: "muse-spark",
      label: "Muse Spark",
      inputPerMillion: 0.4,
      outputPerMillion: 1.6,
      cacheReadPerMillion: 0.1,
    },
  },
];

function isNonNegFinite(v: unknown): v is number {
  return typeof v === "number" && Number.isFinite(v) && v >= 0;
}

/**
 * Normalizes a raw model identifier by stripping provider prefixes (e.g.
 * `anthropic/`, `openrouter/anthropic/`, `google/`, `openai/`, `opencode-go/`)
 * and lowercasing. Returns empty string for explicitly `:free` tier models so
 * free models are never billed at paid rates.
 */
export function normalizeModelIdForPricing(rawModelId: string | null | undefined): string {
  if (!rawModelId) return "";
  const trimmed = rawModelId.trim().toLowerCase();
  if (!trimmed) return "";
  const slashIdx = trimmed.lastIndexOf("/");
  const base = slashIdx >= 0 ? trimmed.slice(slashIdx + 1) : trimmed;
  const colonIdx = base.indexOf(":");
  if (colonIdx >= 0) {
    const suffix = base.slice(colonIdx + 1).trim();
    if (suffix === "free") return "";
    return base.slice(0, colonIdx).trim();
  }
  return base.trim();
}

export function lookupModelPricing(modelId: string | null | undefined): ModelPricingEntry | null {
  const normalized = normalizeModelIdForPricing(modelId);
  if (!normalized) return null;
  for (const rule of PRICING_RULES) {
    if (rule.match(normalized)) {
      return rule.entry;
    }
  }
  return null;
}

export interface BillableTokenSplit {
  readonly uncachedInputTokens: number;
  readonly cacheReadTokens: number;
  readonly cacheWriteTokens: number;
  readonly outputTokens: number;
}

/**
 * Resolves non-overlapping billable token counts while avoiding cache double-counting.
 * OpenAI/Codex reports `inputTokens` inclusive of `cacheReadTokens`, whereas
 * Anthropic/Pi/Agy report `inputTokens` disjoint from cache tokens. When
 * `totalTokens` is present, we cross-check both interpretations directly.
 */
export function resolveBillableTokenSplit(
  usage: Pick<
    TokenUsage,
    "inputTokens" | "outputTokens" | "cacheReadTokens" | "cacheWriteTokens" | "totalTokens"
  >,
  harness?: string | null,
): BillableTokenSplit {
  const rawInput = isNonNegFinite(usage.inputTokens) ? usage.inputTokens : 0;
  const outputTokens = isNonNegFinite(usage.outputTokens) ? usage.outputTokens : 0;
  const cacheReadTokens = isNonNegFinite(usage.cacheReadTokens) ? usage.cacheReadTokens : 0;
  const cacheWriteTokens = isNonNegFinite(usage.cacheWriteTokens) ? usage.cacheWriteTokens : 0;

  let uncachedInputTokens = rawInput;
  if (cacheReadTokens > 0 && rawInput >= cacheReadTokens) {
    if (isNonNegFinite(usage.totalTokens) && usage.totalTokens > 0) {
      const diffInclusive = Math.abs(rawInput + outputTokens - usage.totalTokens);
      const diffDisjoint = Math.abs(
        rawInput + outputTokens + cacheReadTokens + cacheWriteTokens - usage.totalTokens,
      );
      if (diffInclusive < diffDisjoint) {
        uncachedInputTokens = rawInput - cacheReadTokens;
      }
    } else if (harness?.trim().toLowerCase() === "codex") {
      uncachedInputTokens = rawInput - cacheReadTokens;
    }
  }

  return {
    uncachedInputTokens,
    cacheReadTokens,
    cacheWriteTokens,
    outputTokens,
  };
}

export interface EstimatedModelCost {
  readonly costUsd: number;
  readonly pricing: ModelPricingEntry;
}

/**
 * Estimates USD cost for a single usage record from the reference pricing table.
 * Returns null if the model is unknown or no billable token counts exist.
 */
export function estimateModelCostUsd(
  modelId: string | null | undefined,
  usage: Pick<
    TokenUsage,
    "inputTokens" | "outputTokens" | "cacheReadTokens" | "cacheWriteTokens" | "totalTokens"
  >,
  harness?: string | null,
): EstimatedModelCost | null {
  const pricing = lookupModelPricing(modelId);
  if (!pricing) return null;

  const hasAnyTokenField =
    isNonNegFinite(usage.inputTokens) ||
    isNonNegFinite(usage.outputTokens) ||
    isNonNegFinite(usage.cacheReadTokens) ||
    isNonNegFinite(usage.cacheWriteTokens);
  if (!hasAnyTokenField) return null;

  const split = resolveBillableTokenSplit(usage, harness);
  const cacheWriteRate = pricing.cacheWritePerMillion ?? pricing.inputPerMillion;
  const costUsd =
    (split.uncachedInputTokens * pricing.inputPerMillion +
      split.cacheReadTokens * pricing.cacheReadPerMillion +
      split.cacheWriteTokens * cacheWriteRate +
      split.outputTokens * pricing.outputPerMillion) /
    1_000_000;

  if (!Number.isFinite(costUsd) || costUsd < 0) return null;
  return { costUsd, pricing };
}

function formatRate(rate: number): string {
  if (rate >= 1) return Number.isInteger(rate) ? `$${rate}` : `$${rate.toFixed(2).replace(/0$/, "")}`;
  return `$${rate.toFixed(3).replace(/0+$/, "")}`;
}

export function formatPricingRatesSummary(entry: ModelPricingEntry): string {
  const parts = [
    `вход ${formatRate(entry.inputPerMillion)}`,
    `кэш ${formatRate(entry.cacheReadPerMillion)}`,
    `выход ${formatRate(entry.outputPerMillion)}`,
  ];
  return `${entry.label}: ${parts.join(" · ")} за 1M`;
}
