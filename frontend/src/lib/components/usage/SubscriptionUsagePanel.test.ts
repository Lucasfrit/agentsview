import { afterEach, describe, expect, it } from "vite-plus/test";
import { mount, tick, unmount } from "svelte";
import SubscriptionUsagePanel from "./SubscriptionUsagePanel.svelte";
import type { SubscriptionUsageSnapshot } from "../../utils/subscriptionUsage.js";

let component: ReturnType<typeof mount> | undefined;

afterEach(() => {
  if (component) {
    unmount(component);
    component = undefined;
  }
  document.body.innerHTML = "";
});

describe("SubscriptionUsagePanel", () => {
  it("renders per-account cards with AI color attributes, 5h/weekly bars, and reset times", async () => {
    const snap: SubscriptionUsageSnapshot = {
      collected_at: new Date().toISOString(),
      accounts: [
        {
          id: "claude:~/.claude",
          agent: "claude",
          program: "Claude Code",
          account: "alice@example.com",
          profile: "~/.claude",
          plan: "Pro",
          source: "statusline",
          status: "ok",
          updated_at: new Date().toISOString(),
          windows: [
            {
              id: "5h",
              label: "5h Limit",
              window_kind: "5h",
              used_percent: 42,
              resets_at: new Date(Date.now() + 2 * 3600_000).toISOString(),
            },
            {
              id: "weekly",
              label: "Weekly Limit",
              window_kind: "weekly",
              used_percent: 88,
              resets_at: new Date(Date.now() + 72 * 3600_000).toISOString(),
            },
          ],
        },
        {
          id: "codex:~/.codex",
          agent: "codex",
          program: "Codex",
          account: "dev@example.com",
          profile: "~/.codex",
          plan: "Plus",
          source: "rollout",
          status: "ok",
          windows: [
            {
              id: "5h",
              label: "5h Limit",
              window_kind: "5h",
              used_percent: 65,
              resets_at: new Date(Date.now() + 3 * 3600_000).toISOString(),
            },
          ],
        },
      ],
    };

    const target = document.createElement("div");
    document.body.appendChild(target);
    component = mount(SubscriptionUsagePanel, {
      target,
      props: { initialSnapshot: snap },
    });
    await tick();

    expect(target.textContent).toContain("Subscription Quotas");
    expect(target.textContent).toContain("2 accounts");
    expect(target.textContent).toContain("Claude Code");
    expect(target.textContent).toContain("alice@example.com");
    expect(target.textContent).toContain("42%");
    expect(target.textContent).toContain("88%");
    expect(target.textContent).toContain("Codex");
    expect(target.textContent).toContain("dev@example.com");
    expect(target.textContent).toContain("Resets in");

    const cards = target.querySelectorAll(".sub-card");
    expect(cards).toHaveLength(2);
    expect(cards[0]?.getAttribute("data-agent")).toBe("claude");
    expect(cards[1]?.getAttribute("data-agent")).toBe("codex");
  });
});
