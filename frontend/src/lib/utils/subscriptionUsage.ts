import { agentColor, agentInk } from "./agents.js";

export interface SubscriptionQuotaWindow {
  id: string;
  label: string;
  group?: string;
  window_kind: "5h" | "weekly" | string;
  used_percent?: number | null;
  resets_at?: string;
  expired?: boolean;
}

export interface SubscriptionQuotaAccount {
  id: string;
  agent: string;
  program: string;
  account: string;
  profile?: string;
  plan?: string;
  source: string;
  status: "ok" | "awaiting_data" | "stale" | "error" | string;
  status_hint?: string;
  updated_at?: string;
  windows: SubscriptionQuotaWindow[];
}

export interface SubscriptionUsageSnapshot {
  collected_at: string;
  accounts: SubscriptionQuotaAccount[];
}

export type QuotaSeverity = "low" | "medium" | "high" | "expired" | "unknown";

export function quotaSeverity(
  usedPercent: number | null | undefined,
  expired?: boolean,
): QuotaSeverity {
  if (expired) return "expired";
  if (usedPercent == null || !Number.isFinite(usedPercent)) return "unknown";
  if (usedPercent >= 90) return "high";
  if (usedPercent >= 70) return "medium";
  return "low";
}

/**
 * Calmed usage-bar fill: stays cohesive with the provider's brand color for
 * normal usage and only shifts subtly toward warning red when nearing the cap.
 */
export function usageBarFill(
  severity: QuotaSeverity,
  providerAccent: string,
): string {
  switch (severity) {
    case "high":
      return "color-mix(in srgb, var(--accent-red) 78%, var(--bg-surface))";
    case "expired":
      return "var(--text-muted)";
    case "unknown":
      return "var(--border-muted)";
    default:
      return `color-mix(in srgb, ${providerAccent} 72%, var(--bg-surface))`;
  }
}

export function severityInk(severity: QuotaSeverity): string {
  switch (severity) {
    case "high":
      return "var(--accent-red)";
    case "expired":
      return "var(--text-muted)";
    default:
      return "var(--text-primary)";
  }
}

export function formatQuotaPercent(value: number | null | undefined): string {
  if (value == null || !Number.isFinite(value)) return "—";
  const rounded = Math.round(value * 10) / 10;
  return Number.isInteger(rounded) ? `${rounded}%` : `${rounded.toFixed(1)}%`;
}

export function clampBarWidth(value: number | null | undefined): number {
  if (value == null || !Number.isFinite(value)) return 0;
  return Math.max(0, Math.min(100, value));
}

export interface FormattedReset {
  countdown: string;
  clock: string;
  expired: boolean;
}

export function formatResetInfo(
  resetsAt: string | undefined,
  nowMs: number = Date.now(),
  locale?: string,
): FormattedReset | null {
  if (!resetsAt) return null;
  const resetMs = Date.parse(resetsAt);
  if (!Number.isFinite(resetMs)) return null;

  const resetDate = new Date(resetMs);
  const nowDate = new Date(nowMs);
  const diffMs = resetMs - nowMs;

  const sameDay =
    resetDate.getFullYear() === nowDate.getFullYear() &&
    resetDate.getMonth() === nowDate.getMonth() &&
    resetDate.getDate() === nowDate.getDate();

  const timeStr = new Intl.DateTimeFormat(locale, {
    hour: "2-digit",
    minute: "2-digit",
    hour12: false,
  }).format(resetDate);

  const clock = sameDay
    ? timeStr
    : `${new Intl.DateTimeFormat(locale, {
        weekday: "short",
        day: "numeric",
        month: "short",
      }).format(resetDate)} ${timeStr}`;

  if (diffMs <= 0) {
    return {
      countdown: "Reset",
      clock,
      expired: true,
    };
  }

  const totalMinutes = Math.max(1, Math.round(diffMs / 60_000));
  const days = Math.floor(totalMinutes / (60 * 24));
  const hours = Math.floor((totalMinutes % (60 * 24)) / 60);
  const minutes = totalMinutes % 60;

  let countdown: string;
  if (days > 0) {
    countdown = hours > 0 ? `${days}d ${hours}h` : `${days}d`;
  } else if (hours > 0) {
    countdown = minutes > 0 ? `${hours}h ${minutes}m` : `${hours}h`;
  } else {
    countdown = `${minutes}m`;
  }

  return {
    countdown: `in ${countdown}`,
    clock,
    expired: false,
  };
}

export function formatUpdatedRelative(
  updatedAt: string | undefined,
  nowMs: number = Date.now(),
): string {
  if (!updatedAt) return "";
  const ms = Date.parse(updatedAt);
  if (!Number.isFinite(ms)) return "";
  const diffSec = Math.max(0, Math.round((nowMs - ms) / 1000));
  if (diffSec < 60) return "just now";
  const mins = Math.floor(diffSec / 60);
  if (mins < 60) return `${mins}m ago`;
  const hours = Math.floor(mins / 60);
  if (hours < 24) return `${hours}h ago`;
  const days = Math.floor(hours / 24);
  return `${days}d ago`;
}

export interface WindowGroup {
  name: string;
  windows: SubscriptionQuotaWindow[];
}

export interface BrandColorTokens {
  accent: string;
  ink: string;
  bar: string;
}

/**
 * Returns brand-aligned theme tokens for each AI provider so cards read
 * immediately by AI family (Claude warm terracotta/orange, Codex OpenAI green,
 * Antigravity Google Gemini blue-to-violet), falling back to the agent's
 * standard AgentsView palette token.
 */
export function providerBrandColors(agent: string): BrandColorTokens {
  switch (agent) {
    case "claude":
    case "claude-ai":
    case "cowork":
      return {
        accent: "var(--accent-orange)",
        ink: "var(--accent-orange-ink, var(--accent-orange))",
        bar: "linear-gradient(90deg, var(--accent-coral), var(--accent-orange))",
      };
    case "codex":
    case "codex-cloud":
    case "chatgpt":
      return {
        accent: "var(--accent-green)",
        ink: "var(--accent-green-ink, var(--accent-green))",
        bar: "linear-gradient(90deg, var(--accent-teal), var(--accent-green))",
      };
    case "antigravity":
    case "antigravity-cli":
    case "gemini":
    case "gemini-apps":
      return {
        accent: "var(--accent-blue)",
        ink: "var(--accent-blue)",
        bar: "linear-gradient(90deg, var(--accent-blue), var(--accent-violet))",
      };
    default: {
      const color = agentColor(agent);
      return {
        accent: color,
        ink: agentInk(agent),
        bar: color,
      };
    }
  }
}

export function groupQuotaWindows(
  windows: readonly SubscriptionQuotaWindow[],
): WindowGroup[] {
  const groups: WindowGroup[] = [];
  const byName = new Map<string, WindowGroup>();
  for (const w of windows) {
    const key = w.group?.trim() ?? "";
    let existing = byName.get(key);
    if (!existing) {
      existing = { name: key, windows: [] };
      byName.set(key, existing);
      groups.push(existing);
    }
    existing.windows.push(w);
  }
  return groups;
}
