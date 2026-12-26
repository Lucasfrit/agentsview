import { describe, expect, it } from "vite-plus/test";
import {
  formatQuotaPercent,
  formatResetInfo,
  formatUpdatedRelative,
  groupQuotaWindows,
  providerBrandColors,
  quotaSeverity,
} from "./subscriptionUsage.js";

describe("subscriptionUsage helpers", () => {
  it("classifies severity thresholds and expired windows", () => {
    expect(quotaSeverity(12)).toBe("low");
    expect(quotaSeverity(69.9)).toBe("low");
    expect(quotaSeverity(70)).toBe("medium");
    expect(quotaSeverity(89.9)).toBe("medium");
    expect(quotaSeverity(90)).toBe("high");
    expect(quotaSeverity(100)).toBe("high");
    expect(quotaSeverity(92, true)).toBe("expired");
    expect(quotaSeverity(null)).toBe("unknown");
  });

  it("formats percentages cleanly", () => {
    expect(formatQuotaPercent(60)).toBe("60%");
    expect(formatQuotaPercent(3.84)).toBe("3.8%");
    expect(formatQuotaPercent(0)).toBe("0%");
    expect(formatQuotaPercent(null)).toBe("—");
  });

  it("formats same-day, multi-day, and expired reset windows", () => {
    const now = Date.parse("2026-12-26T12:00:00Z");
    const inTwoHours = formatResetInfo("2026-12-26T14:35:00Z", now, "en-GB");
    expect(inTwoHours?.expired).toBe(false);
    expect(inTwoHours?.countdown).toBe("in 2h 35m");

    const inThreeDays = formatResetInfo("2026-12-29T14:00:00Z", now, "en-GB");
    expect(inThreeDays?.expired).toBe(false);
    expect(inThreeDays?.countdown).toBe("in 3d 2h");

    const past = formatResetInfo("2026-12-26T11:00:00Z", now, "en-GB");
    expect(past?.expired).toBe(true);
    expect(past?.countdown).toBe("Reset");
  });

  it("formats relative updated timestamps", () => {
    const now = Date.parse("2026-12-26T12:00:00Z");
    expect(formatUpdatedRelative("2026-12-26T11:59:30Z", now)).toBe("just now");
    expect(formatUpdatedRelative("2026-12-26T11:45:00Z", now)).toBe("15m ago");
    expect(formatUpdatedRelative("2026-12-26T09:00:00Z", now)).toBe("3h ago");
  });

  it("groups Antigravity windows by model pool while keeping flat windows together", () => {
    const grouped = groupQuotaWindows([
      { id: "gemini-5h", label: "5h Limit", group: "Gemini Models", window_kind: "5h", used_percent: 4 },
      { id: "gemini-weekly", label: "Weekly Limit", group: "Gemini Models", window_kind: "weekly", used_percent: 16 },
      { id: "3p-5h", label: "5h Limit", group: "Claude and GPT models", window_kind: "5h", used_percent: 10 },
    ]);
    expect(grouped).toHaveLength(2);
    expect(grouped[0]?.name).toBe("Gemini Models");
    expect(grouped[0]?.windows).toHaveLength(2);
    expect(grouped[1]?.name).toBe("Claude and GPT models");
  });

  it("maps distinct brand color tokens per AI provider", () => {
    expect(providerBrandColors("claude").accent).toBe("var(--accent-orange)");
    expect(providerBrandColors("codex").accent).toBe("var(--accent-green)");
    expect(providerBrandColors("antigravity").accent).toBe("var(--accent-blue)");
    expect(providerBrandColors("antigravity").bar).toContain("--accent-violet");
  });
});
