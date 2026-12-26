package subusage

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

const (
	defaultClaudeUsageURL = "https://api.anthropic.com/api/oauth/usage"
	defaultCodexUsageURL  = "https://chatgpt.com/backend-api/wham/usage"
	claudeOAuthBetaHeader = "oauth-2025-04-20"
	liveFetchTimeout      = 8 * time.Second
	maxLiveReplyBytes     = 1 << 20

	// Anthropic's /api/oauth/usage endpoint aggressively rate-limits repeated
	// polling (HTTP 429), so per-profile calls are throttled and back off on 429.
	claudeLiveCooldown   = 5 * time.Minute
	claudeRateLimitDelay = 10 * time.Minute
	codexLiveCooldown    = 60 * time.Second
)

var errRateLimited = errors.New("rate limited")

// LiveLimiter tracks per-account cooldowns and 429 backoffs so repeated clicks
// or page reloads never hammer upstream quota endpoints.
type LiveLimiter struct {
	mu      sync.Mutex
	nextAt  map[string]time.Time
	lastErr map[string]string
}

// NewLiveLimiter returns a ready-to-use per-account rate limiter.
func NewLiveLimiter() *LiveLimiter {
	return &LiveLimiter{
		nextAt:  make(map[string]time.Time),
		lastErr: make(map[string]string),
	}
}

func (l *LiveLimiter) allow(key string, now time.Time) (bool, string) {
	if l == nil {
		return true, ""
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if until, ok := l.nextAt[key]; ok && now.Before(until) {
		return false, l.lastErr[key]
	}
	return true, ""
}

func (l *LiveLimiter) record(key string, next time.Time, errHint string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.nextAt[key] = next
	l.lastErr[key] = errHint
}

// ---------------------------------------------------------------------------
// Claude live 0-token OAuth quota fetch
// ---------------------------------------------------------------------------

type claudeCredentialsJSON struct {
	ClaudeAIOAuth *struct {
		AccessToken string `json:"accessToken"`
	} `json:"claudeAiOauth"`
	AccessToken string `json:"accessToken"`
}

func readClaudeAccessToken(profileRoot, homeDir string) (string, error) {
	// 1. Check file-based credentials first (Linux / Windows / custom setups).
	for _, name := range []string{".credentials.json", "credentials.json"} {
		if raw, err := os.ReadFile(filepath.Join(profileRoot, name)); err == nil {
			if tok := extractClaudeToken(raw); tok != "" {
				return tok, nil
			}
		}
	}

	// 2. On macOS, Claude Code stores per-profile OAuth credentials in Keychain.
	// Custom CLAUDE_CONFIG_DIR profiles use "Claude Code-credentials-<sha256[:8]>";
	// only the default ~/.claude profile may fall back to "Claude Code-credentials".
	if runtime.GOOS == "darwin" {
		cleanRoot := filepath.Clean(profileRoot)
		sum := sha256.Sum256([]byte(cleanRoot))
		hash8 := hex.EncodeToString(sum[:])[:8]

		services := []string{"Claude Code-credentials-" + hash8}
		if homeDir != "" && cleanRoot == filepath.Clean(filepath.Join(homeDir, ".claude")) {
			services = append(services, "Claude Code-credentials")
		}
		for _, svc := range services {
			raw, err := readMacKeychainPassword(svc)
			if err != nil {
				continue
			}
			if tok := extractClaudeToken(raw); tok != "" {
				return tok, nil
			}
		}
	}
	return "", errors.New("no Claude OAuth credentials found for profile")
}

func readMacKeychainPassword(service string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "security", "find-generic-password", "-s", service, "-w")
	return cmd.Output()
}

func extractClaudeToken(raw []byte) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return ""
	}
	var parsed claudeCredentialsJSON
	if err := json.Unmarshal([]byte(trimmed), &parsed); err == nil {
		if parsed.ClaudeAIOAuth != nil && strings.TrimSpace(parsed.ClaudeAIOAuth.AccessToken) != "" {
			return strings.TrimSpace(parsed.ClaudeAIOAuth.AccessToken)
		}
		if strings.TrimSpace(parsed.AccessToken) != "" {
			return strings.TrimSpace(parsed.AccessToken)
		}
	}
	return ""
}

func fetchClaudeLiveUsage(
	ctx context.Context,
	hc *http.Client,
	endpoint string,
	token string,
	now time.Time,
) ([]Window, map[string]any, error) {
	if endpoint == "" {
		endpoint = defaultClaudeUsageURL
	}
	reqCtx, cancel := context.WithTimeout(ctx, liveFetchTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("anthropic-beta", claudeOAuthBetaHeader)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "claude-code/2.1.0")

	client := hc
	if client == nil {
		client = &http.Client{Timeout: liveFetchTimeout}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusTooManyRequests {
		return nil, nil, errRateLimited
	}
	if resp.StatusCode != http.StatusOK {
		return nil, nil, fmt.Errorf("claude usage HTTP %d", resp.StatusCode)
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxLiveReplyBytes))
	if err != nil {
		return nil, nil, err
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, nil, err
	}
	windows := parseClaudeRateLimitMap(body, now)
	if len(windows) == 0 {
		return nil, body, errors.New("no quota windows in Claude usage response")
	}
	return windows, body, nil
}

// persistClaudeLiveDrop saves ONLY the sanitized quota payload (never tokens)
// under <profile>/agentsview/usage-live.json so future page loads stay fast
// without re-calling Anthropic's rate-limited endpoint.
func persistClaudeLiveDrop(profileRoot string, rateLimits map[string]any, now time.Time) {
	if profileRoot == "" || len(rateLimits) == 0 {
		return
	}
	dir := filepath.Join(profileRoot, "agentsview")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	payload := map[string]any{
		"rate_limits": rateLimits,
		"at":          now.UTC().UnixMilli(),
		"source":      "oauth-usage",
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return
	}
	target := filepath.Join(dir, "usage-live.json")
	tmp := target + ".tmp"
	if err := os.WriteFile(tmp, encoded, 0o600); err != nil {
		return
	}
	_ = os.Rename(tmp, target)
}

// ---------------------------------------------------------------------------
// Codex live 0-token ChatGPT wham/usage fetch
// ---------------------------------------------------------------------------

type codexFullAuthFile struct {
	Tokens *struct {
		AccessToken string `json:"access_token"`
		AccountID   string `json:"account_id"`
	} `json:"tokens"`
}

type codexWhamUsageResponse struct {
	PlanType  string `json:"plan_type"`
	RateLimit *struct {
		PrimaryWindow   *codexWhamWindow `json:"primary_window"`
		SecondaryWindow *codexWhamWindow `json:"secondary_window"`
	} `json:"rate_limit"`
}

type codexWhamWindow struct {
	UsedPercent        *float64 `json:"used_percent"`
	LimitWindowSeconds int      `json:"limit_window_seconds"`
	ResetAt            any      `json:"reset_at"`
}

func readCodexAccessCredentials(codexHome string) (accessToken, accountID string, err error) {
	raw, err := os.ReadFile(filepath.Join(codexHome, "auth.json"))
	if err != nil {
		return "", "", err
	}
	var auth codexFullAuthFile
	if err := json.Unmarshal(raw, &auth); err != nil || auth.Tokens == nil {
		return "", "", errors.New("no Codex OAuth tokens in auth.json")
	}
	tok := strings.TrimSpace(auth.Tokens.AccessToken)
	if tok == "" {
		return "", "", errors.New("empty Codex access token")
	}
	return tok, strings.TrimSpace(auth.Tokens.AccountID), nil
}

func fetchCodexLiveUsage(
	ctx context.Context,
	hc *http.Client,
	endpoint string,
	accessToken string,
	accountID string,
	now time.Time,
) ([]Window, string, error) {
	if endpoint == "" {
		endpoint = defaultCodexUsageURL
	}
	reqCtx, cancel := context.WithTimeout(ctx, liveFetchTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "agentsview")
	if accountID != "" {
		req.Header.Set("ChatGPT-Account-Id", accountID)
	}

	client := hc
	if client == nil {
		client = &http.Client{Timeout: liveFetchTimeout}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusTooManyRequests {
		return nil, "", errRateLimited
	}
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("codex usage HTTP %d", resp.StatusCode)
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxLiveReplyBytes))
	if err != nil {
		return nil, "", err
	}
	var body codexWhamUsageResponse
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, "", err
	}
	if body.RateLimit == nil {
		return nil, titlePlan(body.PlanType), errors.New("missing rate_limit in Codex usage response")
	}

	rl := &codexRateLimits{PlanType: body.PlanType}
	if pw := body.RateLimit.PrimaryWindow; pw != nil {
		rl.Primary = &codexRateWindow{
			UsedPercent:   pw.UsedPercent,
			WindowMinutes: pw.LimitWindowSeconds / 60,
			ResetsAt:      pw.ResetAt,
		}
	}
	if sw := body.RateLimit.SecondaryWindow; sw != nil {
		rl.Secondary = &codexRateWindow{
			UsedPercent:   sw.UsedPercent,
			WindowMinutes: sw.LimitWindowSeconds / 60,
			ResetsAt:      sw.ResetAt,
		}
	}
	windows := codexWindowsFromRateLimits(rl, now)
	if len(windows) == 0 {
		return nil, titlePlan(body.PlanType), errors.New("no quota windows in Codex usage response")
	}
	return windows, titlePlan(body.PlanType), nil
}
