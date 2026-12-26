// Package subusage collects per-subscription 5-hour and weekly quota usage
// across locally configured AI coding agent profiles (Claude Code, Codex, and
// Antigravity CLI). All collection is read-only and avoids printing or storing
// credentials.
package subusage

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.kenn.io/agentsview/internal/config"
	"go.kenn.io/agentsview/internal/parser"
)

// Window represents one rate-limit window (typically 5-hour or weekly) for a
// subscription account or model pool.
type Window struct {
	ID          string   `json:"id"`
	Label       string   `json:"label"`
	Group       string   `json:"group,omitempty"`
	WindowKind  string   `json:"window_kind"`
	UsedPercent *float64 `json:"used_percent,omitempty"`
	ResetsAt    string   `json:"resets_at,omitempty"`
	Expired     bool     `json:"expired,omitempty"`
}

// Account represents one discovered subscription/profile and its quota windows.
type Account struct {
	ID         string   `json:"id"`
	Agent      string   `json:"agent"`
	Program    string   `json:"program"`
	Account    string   `json:"account"`
	Profile    string   `json:"profile,omitempty"`
	Plan       string   `json:"plan,omitempty"`
	Source     string   `json:"source"`
	Status     string   `json:"status"`
	StatusHint string   `json:"status_hint,omitempty"`
	UpdatedAt  string   `json:"updated_at,omitempty"`
	Windows    []Window `json:"windows"`
}

// Snapshot is the response payload returned for subscription quota usage.
type Snapshot struct {
	CollectedAt string    `json:"collected_at"`
	Accounts    []Account `json:"accounts"`
}

// Options overrides runtime discovery for tests and controls live 0-token fetching.
type Options struct {
	HomeDir        string
	Now            func() time.Time
	AgyBinary      string
	RunAgy         func(ctx context.Context, binary string) ([]byte, error)
	AgyTimeout     time.Duration
	Live           bool
	Limiter        *LiveLimiter
	HTTPClient     *http.Client
	ClaudeUsageURL string
	CodexUsageURL  string
	// ClaudeTokenFn overrides local Keychain/.credentials.json lookup in tests.
	ClaudeTokenFn func(profileRoot, homeDir string) (string, error)
}

// Collect discovers configured agent profiles and returns their latest
// 5-hour and weekly quota usage snapshots.
func Collect(ctx context.Context, cfg config.Config, opts Options) Snapshot {
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn().UTC()

	homeDir := opts.HomeDir
	if homeDir == "" {
		homeDir, _ = os.UserHomeDir()
	}

	disabled := make(map[parser.AgentType]bool, len(cfg.DisabledAgents))
	for _, a := range cfg.DisabledAgents {
		disabled[a] = true
	}

	var (
		wg            sync.WaitGroup
		claudeAccts   []Account
		codexAccts    []Account
		antigravAccts []Account
	)

	if !disabled[parser.AgentClaude] {
		wg.Add(1)
		go func() {
			defer wg.Done()
			claudeAccts = collectClaude(ctx, cfg.AgentDirs[parser.AgentClaude], homeDir, now, opts)
		}()
	}

	if !disabled[parser.AgentCodex] {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codexAccts = collectCodex(ctx, cfg.AgentDirs[parser.AgentCodex], homeDir, now, opts)
		}()
	}

	if !(disabled[parser.AgentAntigravity] && disabled[parser.AgentAntigravityCLI]) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			antigravAccts = collectAntigravity(ctx, homeDir, now, opts)
		}()
	}

	wg.Wait()

	accounts := make([]Account, 0, len(claudeAccts)+len(codexAccts)+len(antigravAccts))
	accounts = append(accounts, claudeAccts...)
	accounts = append(accounts, codexAccts...)
	accounts = append(accounts, antigravAccts...)

	return Snapshot{
		CollectedAt: now.Format(time.RFC3339),
		Accounts:    accounts,
	}
}

func shortenHome(p, homeDir string) string {
	clean := filepath.Clean(p)
	if homeDir == "" {
		return clean
	}
	cleanHome := filepath.Clean(homeDir)
	if clean == cleanHome {
		return "~"
	}
	prefix := cleanHome + string(filepath.Separator)
	if strings.HasPrefix(clean, prefix) {
		return "~/" + filepath.ToSlash(strings.TrimPrefix(clean, prefix))
	}
	return clean
}

func clampPercent(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	if v < 0 {
		v = 0
	}
	if v > 100 {
		v = 100
	}
	return math.Round(v*10) / 10
}

func parseFlexibleTime(raw any) (time.Time, bool) {
	switch v := raw.(type) {
	case nil:
		return time.Time{}, false
	case string:
		s := strings.TrimSpace(v)
		if s == "" {
			return time.Time{}, false
		}
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			return t.UTC(), true
		}
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			return t.UTC(), true
		}
		if n, err := strconv.ParseFloat(s, 64); err == nil {
			return unixFloatToTime(n)
		}
		return time.Time{}, false
	case float64:
		return unixFloatToTime(v)
	case int64:
		return unixFloatToTime(float64(v))
	case json.Number:
		if n, err := v.Float64(); err == nil {
			return unixFloatToTime(n)
		}
		return time.Time{}, false
	default:
		return time.Time{}, false
	}
}

func unixFloatToTime(n float64) (time.Time, bool) {
	if math.IsNaN(n) || math.IsInf(n, 0) || n <= 0 {
		return time.Time{}, false
	}
	if n >= 1e12 {
		return time.UnixMilli(int64(math.Round(n))).UTC(), true
	}
	sec := int64(n)
	nsec := int64(math.Round((n - float64(sec)) * 1e9))
	return time.Unix(sec, nsec).UTC(), true
}

func titlePlan(plan string) string {
	s := strings.TrimSpace(plan)
	if s == "" {
		return ""
	}
	switch strings.ToLower(s) {
	case "plus":
		return "Plus"
	case "pro":
		return "Pro"
	case "max":
		return "Max"
	case "team":
		return "Team"
	case "enterprise":
		return "Enterprise"
	case "free":
		return "Free"
	case "stripe_subscription":
		return "Subscription"
	default:
		if len(s) == 1 {
			return strings.ToUpper(s)
		}
		return strings.ToUpper(s[:1]) + s[1:]
	}
}

// ---------------------------------------------------------------------------
// Claude Code collector
// ---------------------------------------------------------------------------

type claudeConfigJSON struct {
	OAuthAccount *struct {
		EmailAddress     string `json:"emailAddress"`
		OrganizationName string `json:"organizationName"`
		BillingType      string `json:"billingType"`
	} `json:"oauthAccount"`
}

type claudeDropFile struct {
	RateLimits map[string]any `json:"rate_limits"`
	At         any            `json:"at"`
}

func collectClaude(ctx context.Context, dirs []string, homeDir string, now time.Time, opts Options) []Account {
	roots := claudeProfileRoots(dirs, homeDir)
	if len(roots) == 0 {
		return nil
	}

	tokenFn := opts.ClaudeTokenFn
	if tokenFn == nil {
		tokenFn = readClaudeAccessToken
	}

	out := make([]Account, len(roots))
	var wg sync.WaitGroup
	for i, root := range roots {
		wg.Add(1)
		go func(idx int, profileRoot string) {
			defer wg.Done()
			if _, err := os.Stat(profileRoot); err != nil {
				return
			}
			email, plan := readClaudeAccountMeta(profileRoot, homeDir)
			shortProfile := shortenHome(profileRoot, homeDir)
			label := email
			if label == "" {
				label = shortProfile
			}

			acct := Account{
				ID:      "claude:" + shortProfile,
				Agent:   string(parser.AgentClaude),
				Program: "Claude Code",
				Account: label,
				Profile: shortProfile,
				Plan:    plan,
				Source:  "statusline",
				Status:  "awaiting_data",
				Windows: []Window{},
			}

			// 1. Read any local statusLine or cached live drop first.
			windows, updatedAt, ok := readClaudeRateLimits(profileRoot, now)
			if ok {
				acct.Windows = windows
				if !updatedAt.IsZero() {
					acct.UpdatedAt = updatedAt.Format(time.RFC3339)
				}
				acct.Status = "ok"
				if allWindowsExpired(windows) {
					acct.Status = "stale"
					acct.StatusHint = "Window reset; click Fetch live to refresh (0 tokens)."
				}
			}

			// 2. On explicit live fetch (0 tokens), query /api/oauth/usage with
			// per-profile cooldown and 429 backoff.
			if opts.Live {
				allowed, prevHint := opts.Limiter.allow(acct.ID, now)
				if !allowed {
					if acct.Status != "ok" && prevHint != "" {
						acct.StatusHint = prevHint
					}
				} else if tok, err := tokenFn(profileRoot, homeDir); err == nil && tok != "" {
					liveWins, rawRL, err := fetchClaudeLiveUsage(ctx, opts.HTTPClient, opts.ClaudeUsageURL, tok, now)
					if err == nil && len(liveWins) > 0 {
						acct.Windows = liveWins
						acct.UpdatedAt = now.Format(time.RFC3339)
						acct.Source = "oauth-usage"
						acct.Status = "ok"
						acct.StatusHint = ""
						persistClaudeLiveDrop(profileRoot, rawRL, now)
						opts.Limiter.record(acct.ID, now.Add(claudeLiveCooldown), "")
					} else if errors.Is(err, errRateLimited) {
						hint := "Anthropic usage API rate-limited; try again in a few minutes."
						opts.Limiter.record(acct.ID, now.Add(claudeRateLimitDelay), hint)
						if acct.Status != "ok" {
							acct.StatusHint = hint
						}
					} else if err != nil {
						opts.Limiter.record(acct.ID, now.Add(claudeLiveCooldown), "")
						if acct.Status != "ok" {
							acct.StatusHint = "Could not fetch live Claude quota; run an interactive Claude turn or retry later."
						}
					}
				}
			}

			if acct.Status == "awaiting_data" && acct.StatusHint == "" {
				acct.StatusHint = "Click Fetch live (0 tokens) or run a Claude Code turn."
			}

			out[idx] = acct
		}(i, root)
	}
	wg.Wait()

	filtered := make([]Account, 0, len(out))
	for _, a := range out {
		if a.ID != "" {
			filtered = append(filtered, a)
		}
	}
	return filtered
}

func allWindowsExpired(windows []Window) bool {
	if len(windows) == 0 {
		return false
	}
	for _, w := range windows {
		if !w.Expired {
			return false
		}
	}
	return true
}

func claudeProfileRoots(dirs []string, homeDir string) []string {
	candidates := make([]string, 0, len(dirs)+1)
	for _, d := range dirs {
		d = strings.TrimSpace(d)
		if d == "" || strings.Contains(d, "://") {
			continue
		}
		clean := filepath.Clean(d)
		if filepath.Base(clean) == "projects" {
			clean = filepath.Dir(clean)
		}
		candidates = append(candidates, clean)
	}
	if len(candidates) == 0 && homeDir != "" {
		candidates = append(candidates, filepath.Join(homeDir, ".claude"))
	}

	seen := make(map[string]bool, len(candidates))
	roots := make([]string, 0, len(candidates))
	for _, r := range candidates {
		if !seen[r] {
			seen[r] = true
			roots = append(roots, r)
		}
	}
	return roots
}

func readClaudeAccountMeta(profileRoot, homeDir string) (email, plan string) {
	paths := []string{filepath.Join(profileRoot, ".claude.json")}
	if homeDir != "" && filepath.Clean(profileRoot) == filepath.Clean(filepath.Join(homeDir, ".claude")) {
		paths = append(paths, filepath.Join(homeDir, ".claude.json"))
	}
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var cfg claudeConfigJSON
		if err := json.Unmarshal(raw, &cfg); err != nil || cfg.OAuthAccount == nil {
			continue
		}
		if e := strings.TrimSpace(cfg.OAuthAccount.EmailAddress); e != "" {
			email = e
		}
		if b := titlePlan(cfg.OAuthAccount.BillingType); b != "" {
			plan = b
		}
		if email != "" {
			return email, plan
		}
	}
	return email, plan
}

func readClaudeRateLimits(profileRoot string, now time.Time) ([]Window, time.Time, bool) {
	var candidates []string
	for _, subdir := range []string{"agentsview", "unsnooze"} {
		matches, _ := filepath.Glob(filepath.Join(profileRoot, subdir, "usage-*.json"))
		candidates = append(candidates, matches...)
	}
	direct := filepath.Join(profileRoot, "usage-limits.json")
	if _, err := os.Stat(direct); err == nil {
		candidates = append(candidates, direct)
	}
	if len(candidates) == 0 {
		return nil, time.Time{}, false
	}

	var (
		bestWindows []Window
		bestTime    time.Time
		found       bool
	)

	for _, path := range candidates {
		info, err := os.Stat(path)
		if err != nil || info.IsDir() || info.Size() == 0 || info.Size() > 1<<20 {
			continue
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var drop claudeDropFile
		if err := json.Unmarshal(raw, &drop); err != nil {
			continue
		}
		rl := drop.RateLimits
		if len(rl) == 0 {
			// Support bare rate_limits objects as well.
			var bare map[string]any
			if err := json.Unmarshal(raw, &bare); err == nil {
				rl = bare
			}
		}
		windows := parseClaudeRateLimitMap(rl, now)
		if len(windows) == 0 {
			continue
		}
		ts, ok := parseFlexibleTime(drop.At)
		if !ok {
			ts = info.ModTime().UTC()
		}
		if !found || ts.After(bestTime) {
			found = true
			bestTime = ts
			bestWindows = windows
		}
	}
	return bestWindows, bestTime, found
}

func parseClaudeRateLimitMap(rl map[string]any, now time.Time) []Window {
	if len(rl) == 0 {
		return nil
	}
	var out []Window
	if w, ok := parseClaudeWindow(firstMap(rl, "five_hour", "fiveHour"), "5h", "5h Limit", "5h", now); ok {
		out = append(out, w)
	}
	if w, ok := parseClaudeWindow(firstMap(rl, "seven_day", "sevenDay"), "weekly", "Weekly Limit", "weekly", now); ok {
		out = append(out, w)
	}
	return out
}

func firstMap(m map[string]any, keys ...string) map[string]any {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			if sub, ok := v.(map[string]any); ok {
				return sub
			}
		}
	}
	return nil
}

func parseClaudeWindow(m map[string]any, id, label, kind string, now time.Time) (Window, bool) {
	if len(m) == 0 {
		return Window{}, false
	}
	var pct *float64
	for _, k := range []string{"used_percentage", "usedPercentage", "used_percent", "usedPercent", "utilization"} {
		if raw, ok := m[k]; ok && raw != nil {
			switch v := raw.(type) {
			case float64:
				val := clampPercent(v)
				pct = &val
			case json.Number:
				if f, err := v.Float64(); err == nil {
					val := clampPercent(f)
					pct = &val
				}
			}
			if pct != nil {
				break
			}
		}
	}
	var resetsAt string
	var expired bool
	for _, k := range []string{"resets_at", "resetsAt", "reset_time", "resetTime"} {
		if raw, ok := m[k]; ok && raw != nil {
			if t, ok := parseFlexibleTime(raw); ok {
				resetsAt = t.Format(time.RFC3339)
				expired = !t.After(now)
				break
			}
		}
	}
	if pct == nil && resetsAt == "" {
		return Window{}, false
	}
	return Window{
		ID:          id,
		Label:       label,
		WindowKind:  kind,
		UsedPercent: pct,
		ResetsAt:    resetsAt,
		Expired:     expired,
	}, true
}

// ---------------------------------------------------------------------------
// Codex collector
// ---------------------------------------------------------------------------

type codexAuthFile struct {
	Tokens *struct {
		IDToken string `json:"id_token"`
	} `json:"tokens"`
}

type codexRolloutLine struct {
	Timestamp string `json:"timestamp"`
	Type      string `json:"type"`
	Payload   struct {
		Type       string           `json:"type"`
		RateLimits *codexRateLimits `json:"rate_limits"`
	} `json:"payload"`
}

type codexRateLimits struct {
	PlanType  string           `json:"plan_type"`
	Primary   *codexRateWindow `json:"primary"`
	Secondary *codexRateWindow `json:"secondary"`
}

type codexRateWindow struct {
	UsedPercent   *float64 `json:"used_percent"`
	WindowMinutes int      `json:"window_minutes"`
	ResetsAt      any      `json:"resets_at"`
}

func collectCodex(ctx context.Context, dirs []string, homeDir string, now time.Time, opts Options) []Account {
	homes := codexHomeRoots(dirs, homeDir)
	if len(homes) == 0 {
		return nil
	}

	out := make([]Account, 0, len(homes))
	for _, home := range homes {
		if _, err := os.Stat(home); err != nil {
			continue
		}
		email, plan := readCodexAccountMeta(home)
		shortProfile := shortenHome(home, homeDir)
		label := email
		if label == "" {
			label = shortProfile
		}

		acct := Account{
			ID:      "codex:" + shortProfile,
			Agent:   string(parser.AgentCodex),
			Program: "Codex",
			Account: label,
			Profile: shortProfile,
			Plan:    plan,
			Source:  "rollout",
			Status:  "awaiting_data",
			Windows: []Window{},
		}

		// 1. Try 0-token live fetch from ChatGPT wham/usage when requested.
		liveOK := false
		if opts.Live {
			if allowed, _ := opts.Limiter.allow(acct.ID, now); allowed {
				if tok, accountID, err := readCodexAccessCredentials(home); err == nil {
					liveWins, livePlan, err := fetchCodexLiveUsage(ctx, opts.HTTPClient, opts.CodexUsageURL, tok, accountID, now)
					if err == nil && len(liveWins) > 0 {
						acct.Windows = liveWins
						if acct.Plan == "" {
							acct.Plan = livePlan
						}
						acct.UpdatedAt = now.Format(time.RFC3339)
						acct.Source = "wham-usage"
						acct.Status = "ok"
						liveOK = true
						opts.Limiter.record(acct.ID, now.Add(codexLiveCooldown), "")
					} else if errors.Is(err, errRateLimited) {
						opts.Limiter.record(acct.ID, now.Add(claudeLiveCooldown), "")
					}
				}
			}
		}

		// 2. Fallback to latest local rollout rate_limits snapshot.
		if !liveOK {
			rl, ts, ok := readLatestCodexRateLimits(home)
			if ok && rl != nil {
				if acct.Plan == "" {
					acct.Plan = titlePlan(rl.PlanType)
				}
				windows := codexWindowsFromRateLimits(rl, now)
				if len(windows) > 0 {
					acct.Windows = windows
					if !ts.IsZero() {
						acct.UpdatedAt = ts.Format(time.RFC3339)
					}
					acct.Status = "ok"
					if allWindowsExpired(windows) {
						acct.Status = "stale"
						acct.StatusHint = "Window reset; click Fetch live to refresh (0 tokens)."
					}
				}
			} else {
				acct.StatusHint = "Click Fetch live (0 tokens) or run a Codex turn."
			}
		}

		out = append(out, acct)
	}
	return out
}

func codexHomeRoots(dirs []string, homeDir string) []string {
	candidates := make([]string, 0, len(dirs)+1)
	for _, d := range dirs {
		d = strings.TrimSpace(d)
		if d == "" || strings.Contains(d, "://") {
			continue
		}
		clean := filepath.Clean(d)
		base := filepath.Base(clean)
		if base == "sessions" || base == "archived_sessions" {
			clean = filepath.Dir(clean)
		}
		candidates = append(candidates, clean)
	}
	if len(candidates) == 0 && homeDir != "" {
		candidates = append(candidates, filepath.Join(homeDir, ".codex"))
	}

	seen := make(map[string]bool, len(candidates))
	homes := make([]string, 0, len(candidates))
	for _, h := range candidates {
		if !seen[h] {
			seen[h] = true
			homes = append(homes, h)
		}
	}
	return homes
}

// readCodexAccountMeta decodes ONLY the non-secret email and chatgpt_plan_type
// claims from the JWT payload in auth.json. No token bytes are kept or returned.
func readCodexAccountMeta(codexHome string) (email, plan string) {
	raw, err := os.ReadFile(filepath.Join(codexHome, "auth.json"))
	if err != nil {
		return "", ""
	}
	var auth codexAuthFile
	if err := json.Unmarshal(raw, &auth); err != nil || auth.Tokens == nil {
		return "", ""
	}
	parts := strings.Split(auth.Tokens.IDToken, ".")
	if len(parts) < 2 {
		return "", ""
	}
	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", ""
	}
	var claims map[string]any
	if err := json.Unmarshal(payloadBytes, &claims); err != nil {
		return "", ""
	}
	if e, ok := claims["email"].(string); ok {
		email = strings.TrimSpace(e)
	}
	if openaiAuth, ok := claims["https://api.openai.com/auth"].(map[string]any); ok {
		if p, ok := openaiAuth["chatgpt_plan_type"].(string); ok {
			plan = titlePlan(p)
		}
	}
	return email, plan
}

type datedFile struct {
	path  string
	mtime time.Time
}

func readLatestCodexRateLimits(codexHome string) (*codexRateLimits, time.Time, bool) {
	sessionsDir := filepath.Join(codexHome, "sessions")
	var files []datedFile
	_ = filepath.WalkDir(sessionsDir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".jsonl") {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.Size() == 0 {
			return nil
		}
		files = append(files, datedFile{path: path, mtime: info.ModTime()})
		return nil
	})
	if len(files) == 0 {
		return nil, time.Time{}, false
	}

	sort.Slice(files, func(i, j int) bool {
		return files[i].mtime.After(files[j].mtime)
	})
	if len(files) > 12 {
		files = files[:12]
	}

	var (
		bestRL *codexRateLimits
		bestTS time.Time
		found  bool
	)
	for _, f := range files {
		rl, ts, ok := scanCodexFileForRateLimits(f.path, f.mtime)
		if !ok {
			continue
		}
		if !found || ts.After(bestTS) {
			found = true
			bestRL = rl
			bestTS = ts
		}
		// Since files are ordered newest mtime first, once we have a snapshot
		// newer than the next file's mtime we can stop early.
		break
	}
	return bestRL, bestTS, found
}

func scanCodexFileForRateLimits(path string, fallbackMtime time.Time) (*codexRateLimits, time.Time, bool) {
	f, err := os.Open(path)
	if err != nil {
		return nil, time.Time{}, false
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return nil, time.Time{}, false
	}

	const tailBytes int64 = 2 << 20 // 2 MiB tail is plenty for recent turns
	start := info.Size() - tailBytes
	if start > 0 {
		if _, err := f.Seek(start, io.SeekStart); err != nil {
			return nil, time.Time{}, false
		}
	}

	data, err := io.ReadAll(f)
	if err != nil {
		return nil, time.Time{}, false
	}
	if start > 0 {
		if idx := bytes.IndexByte(data, '\n'); idx >= 0 {
			data = data[idx+1:]
		}
	}

	var (
		lastRL *codexRateLimits
		lastTS time.Time
	)

	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(make([]byte, 64*1024), 8*1024*1024)
	for scanner.Scan() {
		line := scanner.Bytes()
		if !bytes.Contains(line, []byte(`"rate_limits"`)) {
			continue
		}
		var entry codexRolloutLine
		if err := json.Unmarshal(line, &entry); err != nil {
			continue
		}
		if entry.Type != "event_msg" || entry.Payload.Type != "token_count" || entry.Payload.RateLimits == nil {
			continue
		}
		rl := entry.Payload.RateLimits
		if rl.Primary == nil && rl.Secondary == nil {
			continue
		}
		ts, ok := parseFlexibleTime(entry.Timestamp)
		if !ok {
			ts = fallbackMtime.UTC()
		}
		lastRL = rl
		lastTS = ts
	}
	if lastRL == nil {
		return nil, time.Time{}, false
	}
	return lastRL, lastTS, true
}

func codexWindowsFromRateLimits(rl *codexRateLimits, now time.Time) []Window {
	var out []Window
	add := func(w *codexRateWindow, fallbackID, fallbackKind string) {
		if w == nil || w.UsedPercent == nil {
			return
		}
		kind := fallbackKind
		label := "5h Limit"
		id := fallbackID
		if w.WindowMinutes >= 1440 {
			kind = "weekly"
			id = "weekly"
			label = "Weekly Limit"
		} else if w.WindowMinutes > 0 {
			kind = "5h"
			id = "5h"
			if w.WindowMinutes%60 == 0 {
				label = fmt.Sprintf("%dh Limit", w.WindowMinutes/60)
			} else {
				label = fmt.Sprintf("%dm Limit", w.WindowMinutes)
			}
		} else if kind == "weekly" {
			label = "Weekly Limit"
		}
		pct := clampPercent(*w.UsedPercent)
		var resetsAt string
		var expired bool
		if t, ok := parseFlexibleTime(w.ResetsAt); ok {
			resetsAt = t.Format(time.RFC3339)
			expired = !t.After(now)
		}
		out = append(out, Window{
			ID:          id,
			Label:       label,
			WindowKind:  kind,
			UsedPercent: &pct,
			ResetsAt:    resetsAt,
			Expired:     expired,
		})
	}
	add(rl.Primary, "5h", "5h")
	add(rl.Secondary, "weekly", "weekly")
	return out
}

// ---------------------------------------------------------------------------
// Antigravity CLI (`agy usage --json`) collector
// ---------------------------------------------------------------------------

type agyUsageOutput struct {
	Status  string `json:"status"`
	Command struct {
		Name string `json:"name"`
		Data struct {
			Groups []struct {
				Name        string `json:"name"`
				Description string `json:"description"`
				Buckets     []struct {
					ID                string   `json:"id"`
					Name              string   `json:"name"`
					Window            string   `json:"window"`
					RemainingFraction *float64 `json:"remaining_fraction"`
					ResetTime         string   `json:"reset_time"`
				} `json:"buckets"`
			} `json:"groups"`
		} `json:"data"`
	} `json:"command"`
}

type googleAccountsJSON struct {
	Active string `json:"active"`
}

func collectAntigravity(ctx context.Context, homeDir string, now time.Time, opts Options) []Account {
	binary := findAgyBinary(homeDir, opts.AgyBinary)
	if binary == "" && opts.RunAgy == nil {
		return nil
	}

	timeout := opts.AgyTimeout
	if timeout <= 0 {
		timeout = 8 * time.Second
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	runFn := opts.RunAgy
	if runFn == nil {
		runFn = defaultRunAgy
	}

	email := readAntigravityAccountEmail(homeDir)
	label := email
	if label == "" {
		label = "Antigravity"
	}

	acct := Account{
		ID:      "antigravity:" + label,
		Agent:   string(parser.AgentAntigravity),
		Program: "Antigravity",
		Account: label,
		Profile: "agy CLI",
		Source:  "agy-cli",
		Status:  "ok",
		Windows: []Window{},
	}

	raw, err := runFn(runCtx, binary)
	if err != nil {
		acct.Status = "error"
		acct.StatusHint = "Could not query `agy usage --json`."
		return []Account{acct}
	}

	var parsed agyUsageOutput
	if err := json.Unmarshal(bytes.TrimSpace(raw), &parsed); err != nil {
		acct.Status = "error"
		acct.StatusHint = "Unexpected output from `agy usage --json`."
		return []Account{acct}
	}

	for _, g := range parsed.Command.Data.Groups {
		// Sort 5h before weekly inside each model group for consistency.
		buckets := slices.Clone(g.Buckets)
		sort.SliceStable(buckets, func(i, j int) bool {
			return agyWindowOrder(buckets[i].Window) < agyWindowOrder(buckets[j].Window)
		})

		for _, b := range buckets {
			if b.RemainingFraction == nil {
				continue
			}
			used := clampPercent((1.0 - *b.RemainingFraction) * 100.0)
			kind := strings.ToLower(strings.TrimSpace(b.Window))
			if kind != "5h" && kind != "weekly" {
				if strings.Contains(strings.ToLower(b.ID), "5h") {
					kind = "5h"
				} else {
					kind = "weekly"
				}
			}
			winLabel := "Weekly Limit"
			if kind == "5h" {
				winLabel = "5h Limit"
			}
			var resetsAt string
			var expired bool
			if t, ok := parseFlexibleTime(b.ResetTime); ok {
				resetsAt = t.Format(time.RFC3339)
				expired = !t.After(now)
			}
			acct.Windows = append(acct.Windows, Window{
				ID:          b.ID,
				Label:       winLabel,
				Group:       g.Name,
				WindowKind:  kind,
				UsedPercent: &used,
				ResetsAt:    resetsAt,
				Expired:     expired,
			})
		}
	}

	if len(acct.Windows) == 0 {
		acct.Status = "awaiting_data"
		acct.StatusHint = "Antigravity returned no quota buckets."
	} else {
		acct.UpdatedAt = now.Format(time.RFC3339)
	}
	return []Account{acct}
}

func agyWindowOrder(w string) int {
	switch strings.ToLower(strings.TrimSpace(w)) {
	case "5h":
		return 0
	case "weekly":
		return 1
	default:
		return 2
	}
}

func findAgyBinary(homeDir, override string) string {
	if override != "" {
		return override
	}
	if p, err := exec.LookPath("agy"); err == nil {
		return p
	}
	if homeDir != "" {
		candidate := filepath.Join(homeDir, ".local", "bin", "agy")
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate
		}
	}
	return ""
}

func defaultRunAgy(ctx context.Context, binary string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, binary, "usage", "--json")
	return cmd.Output()
}

func readAntigravityAccountEmail(homeDir string) string {
	if homeDir == "" {
		return ""
	}
	raw, err := os.ReadFile(filepath.Join(homeDir, ".gemini", "google_accounts.json"))
	if err != nil {
		return ""
	}
	var accts googleAccountsJSON
	if err := json.Unmarshal(raw, &accts); err != nil {
		return ""
	}
	return strings.TrimSpace(accts.Active)
}
