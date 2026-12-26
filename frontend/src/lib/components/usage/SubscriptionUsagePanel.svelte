<script lang="ts">
  import { Card } from "@kenn-io/kit-ui";
  import { onDestroy, onMount } from "svelte";
  import { fetchSubscriptionUsage } from "../../api/client.js";
  import { isAbortError } from "../../api/runtime.js";
  import {
    clampBarWidth,
    formatQuotaPercent,
    formatResetInfo,
    formatUpdatedRelative,
    groupQuotaWindows,
    providerBrandColors,
    quotaSeverity,
    severityInk,
    usageBarFill,
    type SubscriptionUsageSnapshot,
  } from "../../utils/subscriptionUsage.js";

  interface Props {
    initialSnapshot?: SubscriptionUsageSnapshot | null;
  }

  let { initialSnapshot = null }: Props = $props();

  let fetchedSnapshot = $state<SubscriptionUsageSnapshot | null>(null);
  const snapshot = $derived(fetchedSnapshot ?? initialSnapshot);
  let loading = $state(false);
  let nowMs = $state(Date.now());
  let abortController: AbortController | null = null;
  let tickTimer: ReturnType<typeof setInterval> | null = null;

  async function load(refresh = false): Promise<void> {
    if (initialSnapshot && !refresh) {
      return;
    }
    abortController?.abort();
    const controller = new AbortController();
    abortController = controller;
    loading = true;
    try {
      const data = await fetchSubscriptionUsage({
        refresh,
        signal: controller.signal,
      });
      if (!controller.signal.aborted) {
        fetchedSnapshot = data;
        nowMs = Date.now();
      }
    } catch (err) {
      if (!isAbortError(err)) {
        // Older servers without /api/v1/usage/subscriptions stay quiet.
      }
    } finally {
      if (abortController === controller) {
        loading = false;
      }
    }
  }

  onMount(() => {
    if (!initialSnapshot) {
      void load(false);
    }
    tickTimer = setInterval(() => {
      nowMs = Date.now();
    }, 30_000);
  });

  onDestroy(() => {
    abortController?.abort();
    if (tickTimer) clearInterval(tickTimer);
  });

  const accounts = $derived(snapshot?.accounts ?? []);
  const collectedRel = $derived(
    formatUpdatedRelative(snapshot?.collected_at, nowMs),
  );

  function shortWindowLabel(kind: string, fallback: string): string {
    if (kind === "5h") return "5h";
    if (kind === "weekly") return "Weekly";
    return fallback;
  }
</script>

{#if accounts.length > 0}
  <Card level="default" padding="none" class="subscription-panel">
    <div class="sub-panel-head">
      <div class="sub-panel-heading">
        <h2 class="sub-title">Subscription Quotas</h2>
        <span class="sub-count">
          {accounts.length} {accounts.length === 1 ? "account" : "accounts"}
        </span>
      </div>

      <div class="sub-panel-controls">
        {#if collectedRel}
          <span class="sub-updated" title={snapshot?.collected_at ?? ""}>
            Updated {collectedRel}
          </span>
        {/if}

        <button
          type="button"
          class="sub-refresh-btn"
          disabled={loading}
          onclick={() => void load(true)}
          title="Fetch live 5h & weekly quotas across all accounts (0 tokens)"
        >
          <svg
            width="13"
            height="13"
            viewBox="0 0 24 24"
            fill="none"
            stroke="currentColor"
            stroke-width="2"
            stroke-linecap="round"
            stroke-linejoin="round"
            aria-hidden="true"
          >
            <path d="M21 12a9 9 0 1 1-2.64-6.36" />
            <polyline points="21 3 21 9 15 9" />
          </svg>
          {loading ? "Fetching…" : "Fetch live"}
        </button>
      </div>
    </div>

    <div class="sub-grid">
      {#each accounts as acct (acct.id)}
        {@const brand = providerBrandColors(acct.agent)}
        {@const groups = groupQuotaWindows(acct.windows)}
        {@const updatedRel = formatUpdatedRelative(acct.updated_at, nowMs)}
        <article
          class="sub-card"
          style:--ai-color={brand.accent}
          style:--ai-ink={brand.ink}
          style:--ai-bar={brand.bar}
          data-agent={acct.agent}
        >
          <div class="sub-card-accent" aria-hidden="true"></div>
          <div class="sub-card-top">
            <div class="sub-program-row">
              <span class="program-pill">
                <span class="program-dot"></span>
                {acct.program}
              </span>
              {#if acct.plan}
                <span class="plan-chip">{acct.plan}</span>
              {/if}
              {#if updatedRel}
                <span class="acct-updated" title={acct.updated_at ?? ""}>
                  {updatedRel}
                </span>
              {/if}
            </div>

            <div class="acct-identity">
              <span class="acct-email" title={acct.account}>{acct.account}</span>
              {#if acct.profile && acct.profile !== acct.account}
                <span class="acct-profile">{acct.profile}</span>
              {/if}
            </div>
          </div>

          <div class="sub-card-body">
            {#if acct.windows.length === 0}
              <div class="sub-empty">
                <div class="empty-top-row">
                  <span class="empty-badge">
                    {acct.status === "error" ? "Unavailable" : "Awaiting data"}
                  </span>
                  <button
                    type="button"
                    class="sub-card-fetch-btn"
                    disabled={loading}
                    onclick={() => void load(true)}
                  >
                    {loading ? "Fetching…" : "Fetch live (0 tokens)"}
                  </button>
                </div>
                {#if acct.status_hint}
                  <p class="empty-hint">{acct.status_hint}</p>
                {/if}
              </div>
            {:else}
              {#each groups as grp (grp.name)}
                <div class="window-group">
                  {#if grp.name}
                    <div class="group-title">{grp.name}</div>
                  {/if}

                  {#each grp.windows as win (win.id)}
                    {@const reset = formatResetInfo(win.resets_at, nowMs)}
                    {@const isExpired = Boolean(win.expired || reset?.expired)}
                    {@const sev = quotaSeverity(win.used_percent, isExpired)}
                    {@const barColor = usageBarFill(sev, brand.accent)}
                    {@const pctInk = severityInk(sev)}
                    {@const displayPct = isExpired ? 0 : clampBarWidth(win.used_percent)}
                    <div class="window-row" class:expired={isExpired}>
                      <div class="window-meta">
                        <span class="window-label">
                          {shortWindowLabel(win.window_kind, win.label)}
                        </span>

                        <span class="window-reset">
                          {#if reset}
                            {#if isExpired}
                              <span class="reset-badge expired">Reset · {reset.clock}</span>
                            {:else}
                              <span class="reset-countdown">Resets {reset.countdown}</span>
                              <span class="reset-sep" aria-hidden="true">·</span>
                              <span class="reset-clock">{reset.clock}</span>
                            {/if}
                          {:else if win.used_percent === 0}
                            <span class="reset-idle">Full quota</span>
                          {/if}
                        </span>

                        <span
                          class="window-pct"
                          style:color={pctInk}
                          title={
                            win.used_percent != null
                              ? `${formatQuotaPercent(win.used_percent)} used (${formatQuotaPercent(Math.max(0, 100 - win.used_percent))} remaining)`
                              : ""
                          }
                        >
                          {isExpired ? "Reset" : formatQuotaPercent(win.used_percent)}
                        </span>
                      </div>

                      <div
                        class="bar-track"
                        role="progressbar"
                        aria-label={`${acct.program} ${acct.account} ${win.label}`}
                        aria-valuenow={Math.round(displayPct)}
                        aria-valuemin={0}
                        aria-valuemax={100}
                      >
                        <div
                          class="bar-fill"
                          style:width={`${displayPct}%`}
                          style:background={barColor}
                        ></div>
                      </div>
                    </div>
                  {/each}
                </div>
              {/each}
            {/if}
          </div>
        </article>
      {/each}
    </div>
  </Card>
{/if}

<style>
  :global(.subscription-panel) {
    padding: 14px 16px;
    width: 100%;
  }

  .sub-panel-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 12px;
    flex-wrap: wrap;
    margin-bottom: 12px;
  }

  .sub-panel-heading {
    display: flex;
    align-items: center;
    gap: 8px;
  }

  .sub-title {
    font-size: 13px;
    font-weight: 650;
    color: var(--text-primary);
    letter-spacing: -0.01em;
  }

  .sub-count {
    font-size: 11px;
    font-weight: 500;
    color: var(--text-muted);
    background: var(--bg-inset);
    border: 1px solid var(--border-muted);
    border-radius: 999px;
    padding: 1px 8px;
  }

  .sub-panel-controls {
    display: flex;
    align-items: center;
    gap: 12px;
    flex-wrap: wrap;
  }

  .sub-updated {
    font-size: 11px;
    color: var(--text-muted);
    font-variant-numeric: tabular-nums;
  }

  .sub-refresh-btn {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    font-size: 11px;
    font-weight: 500;
    color: var(--text-secondary);
    background: var(--bg-inset);
    border: 1px solid var(--border-muted);
    border-radius: var(--radius-sm, 6px);
    padding: 3px 9px;
    cursor: pointer;
    transition: background 0.12s, color 0.12s, border-color 0.12s;
  }

  .sub-refresh-btn:hover:not(:disabled) {
    color: var(--text-primary);
    border-color: var(--border-default, var(--border-muted));
  }

  .sub-refresh-btn:disabled {
    opacity: var(--opacity-disabled);
    cursor: default;
  }

  .sub-grid {
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(330px, 1fr));
    gap: 12px;
    align-items: start;
  }

  .sub-card {
    display: flex;
    flex-direction: column;
    background: var(--bg-surface);
    border: 1px solid var(--border-muted);
    border-radius: var(--radius-md, 8px);
    overflow: hidden;
    min-width: 0;
  }

  .sub-card-accent {
    height: 3px;
    width: 100%;
    background: var(--ai-bar);
    flex-shrink: 0;
  }

  .sub-card-top {
    padding: 10px 12px 9px;
    background: color-mix(in srgb, var(--ai-color) 6%, var(--bg-surface));
    border-bottom: 1px solid var(--border-muted);
    display: flex;
    flex-direction: column;
    gap: 6px;
  }

  .sub-program-row {
    display: flex;
    align-items: center;
    gap: 6px;
    min-width: 0;
  }

  .program-pill {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    font-size: 11px;
    font-weight: 650;
    color: var(--ai-ink);
    background: color-mix(in srgb, var(--ai-color) 14%, transparent);
    border: 1px solid color-mix(in srgb, var(--ai-color) 28%, transparent);
    border-radius: 999px;
    padding: 1px 8px 1px 6px;
    white-space: nowrap;
  }

  .program-dot {
    width: 7px;
    height: 7px;
    border-radius: 999px;
    background: var(--ai-color);
    flex-shrink: 0;
  }

  .plan-chip {
    font-size: 10px;
    font-weight: 600;
    color: var(--text-secondary);
    background: var(--bg-inset);
    border: 1px solid var(--border-muted);
    border-radius: 4px;
    padding: 1px 5px;
    text-transform: uppercase;
    letter-spacing: 0.03em;
  }

  .acct-updated {
    margin-left: auto;
    font-size: 10.5px;
    color: var(--text-muted);
    font-variant-numeric: tabular-nums;
    white-space: nowrap;
  }

  .acct-identity {
    display: flex;
    align-items: baseline;
    justify-content: space-between;
    gap: 8px;
    min-width: 0;
  }

  .acct-email {
    font-size: 12.5px;
    font-weight: 600;
    color: var(--text-primary);
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .acct-profile {
    font-size: 10.5px;
    font-family: var(--font-mono, monospace);
    color: var(--text-muted);
    white-space: nowrap;
    flex-shrink: 0;
  }

  .sub-card-body {
    padding: 10px 12px 12px;
    display: flex;
    flex-direction: column;
    gap: 12px;
    flex: 1;
  }

  .window-group {
    display: flex;
    flex-direction: column;
    gap: 8px;
  }

  .window-group + .window-group {
    padding-top: 8px;
    border-top: 1px dashed var(--border-muted);
  }

  .group-title {
    font-size: 10.5px;
    font-weight: 650;
    text-transform: uppercase;
    letter-spacing: 0.04em;
    color: var(--text-muted);
  }

  .window-row {
    display: flex;
    flex-direction: column;
    gap: 4px;
  }

  .window-meta {
    display: grid;
    grid-template-columns: auto 1fr auto;
    align-items: baseline;
    gap: 6px;
    font-size: 11.5px;
  }

  .window-label {
    font-weight: 600;
    color: var(--text-secondary);
    min-width: 44px;
  }

  .window-reset {
    font-size: 11px;
    color: var(--text-muted);
    text-align: right;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    font-variant-numeric: tabular-nums;
  }

  .reset-countdown {
    color: var(--text-secondary);
    font-weight: 500;
  }

  .reset-sep {
    margin: 0 3px;
    opacity: 0.5;
  }

  .reset-clock {
    color: var(--text-muted);
  }

  .reset-idle {
    color: var(--text-muted);
    opacity: 0.85;
  }

  .reset-badge.expired {
    color: var(--text-muted);
    font-style: italic;
  }

  .window-pct {
    font-size: 12px;
    font-weight: 700;
    font-variant-numeric: tabular-nums;
    min-width: 38px;
    text-align: right;
  }

  .bar-track {
    height: 7px;
    border-radius: 999px;
    background: var(--bg-inset);
    border: 1px solid color-mix(in srgb, var(--border-muted) 70%, transparent);
    overflow: hidden;
  }

  .window-row.expired .bar-track {
    border-style: dashed;
  }

  .bar-fill {
    height: 100%;
    border-radius: 999px;
    transition: width 0.25s ease, background-color 0.2s ease;
  }

  .sub-empty {
    display: flex;
    flex-direction: column;
    align-items: flex-start;
    gap: 6px;
    padding: 6px 0 2px;
  }

  .empty-top-row {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    width: 100%;
  }

  .sub-card-fetch-btn {
    font-size: 11px;
    font-weight: 500;
    color: var(--ai-ink);
    background: color-mix(in srgb, var(--ai-color) 10%, transparent);
    border: 1px solid color-mix(in srgb, var(--ai-color) 25%, transparent);
    border-radius: var(--radius-sm, 6px);
    padding: 2px 8px;
    cursor: pointer;
  }

  .sub-card-fetch-btn:hover:not(:disabled) {
    background: color-mix(in srgb, var(--ai-color) 18%, transparent);
  }

  .sub-card-fetch-btn:disabled {
    opacity: var(--opacity-disabled);
    cursor: default;
  }

  .empty-badge {
    font-size: 11px;
    font-weight: 600;
    color: var(--text-secondary);
    background: var(--bg-inset);
    border: 1px solid var(--border-muted);
    border-radius: 999px;
    padding: 2px 8px;
  }

  .empty-hint {
    font-size: 11.5px;
    color: var(--text-muted);
    line-height: 1.4;
  }
</style>
