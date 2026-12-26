package subusage

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"go.kenn.io/agentsview/internal/config"
	"go.kenn.io/agentsview/internal/parser"
)

func TestCollectAllProviders(t *testing.T) {
	now := time.Date(2026, 12, 26, 16, 0, 0, 0, time.UTC)
	home := t.TempDir()

	// 1. Two Claude profiles: default (~/.claude with ~/.claude.json) and ~/.claude2
	claude1 := filepath.Join(home, ".claude")
	claude2 := filepath.Join(home, ".claude2")
	mustMkdir(t, filepath.Join(claude1, "projects"))
	mustMkdir(t, filepath.Join(claude1, "unsnooze"))
	mustMkdir(t, filepath.Join(claude2, "projects"))

	mustWrite(t, filepath.Join(home, ".claude.json"), `{
		"oauthAccount": {
			"emailAddress": "alice@example.com",
			"billingType": "stripe_subscription"
		}
	}`)
	mustWrite(t, filepath.Join(claude1, "unsnooze", "usage-abc.json"), `{
		"at": 1798300200000,
		"rate_limits": {
			"five_hour": {"used_percentage": 42.5, "resets_at": 1798311600},
			"seven_day": {"used_percentage": 68.0, "resets_at": 1798848000}
		}
	}`)
	mustWrite(t, filepath.Join(claude2, ".claude.json"), `{
		"oauthAccount": {
			"emailAddress": "work@studio.dev",
			"billingType": "stripe_subscription"
		}
	}`)

	// 2. Codex home with JWT id_token email + rollout rate_limits
	codexHome := filepath.Join(home, ".codex")
	codexSessions := filepath.Join(codexHome, "sessions", "2026", "12", "26")
	mustMkdir(t, codexSessions)

	jwtPayload := base64.RawURLEncoding.EncodeToString([]byte(`{
		"email": "dev@example.com",
		"https://api.openai.com/auth": {"chatgpt_plan_type": "plus"}
	}`))
	mustWrite(t, filepath.Join(codexHome, "auth.json"), `{
		"tokens": {"id_token": "hdr.`+jwtPayload+`.sig"}
	}`)
	mustWrite(t, filepath.Join(codexSessions, "rollout-1.jsonl"),
		`{"timestamp":"2026-12-26T15:50:00Z","type":"event_msg","payload":{"type":"token_count","rate_limits":{"plan_type":"plus","primary":{"used_percent":60.0,"window_minutes":300,"resets_at":1798315200},"secondary":{"used_percent":23.0,"window_minutes":10080,"resets_at":1798846265}}}}`+"\n",
	)

	// 3. Antigravity google_accounts.json + stubbed agy usage --json
	mustMkdir(t, filepath.Join(home, ".gemini"))
	mustWrite(t, filepath.Join(home, ".gemini", "google_accounts.json"), `{"active":"dev@example.com"}`)

	agyJSON := `{
		"status": "SUCCESS",
		"command": {
			"name": "usage",
			"data": {
				"groups": [
					{
						"name": "Gemini Models",
						"buckets": [
							{"id": "gemini-weekly", "window": "weekly", "remaining_fraction": 0.8373, "reset_time": "2026-12-29T14:25:18Z"},
							{"id": "gemini-5h", "window": "5h", "remaining_fraction": 0.9617, "reset_time": "2026-12-26T21:09:56Z"}
						]
					},
					{
						"name": "Claude and GPT models",
						"buckets": [
							{"id": "3p-weekly", "window": "weekly", "remaining_fraction": 0.72, "reset_time": "2026-12-29T14:25:18Z"},
							{"id": "3p-5h", "window": "5h", "remaining_fraction": 0.90, "reset_time": "2026-12-26T21:09:56Z"}
						]
					}
				]
			}
		}
	}`

	cfg := config.Config{
		AgentDirs: map[parser.AgentType][]string{
			parser.AgentClaude: {
				filepath.Join(claude1, "projects"),
				filepath.Join(claude2, "projects"),
			},
			parser.AgentCodex: {
				filepath.Join(codexHome, "sessions"),
			},
		},
	}

	snap := Collect(context.Background(), cfg, Options{
		HomeDir: home,
		Now:     func() time.Time { return now },
		RunAgy: func(context.Context, string) ([]byte, error) {
			return []byte(agyJSON), nil
		},
	})

	if len(snap.Accounts) != 4 {
		b, _ := json.MarshalIndent(snap, "", "  ")
		t.Fatalf("expected 4 accounts, got %d:\n%s", len(snap.Accounts), b)
	}

	// Claude 1 (with live statusline drop)
	c1 := snap.Accounts[0]
	if c1.Agent != "claude" || c1.Account != "alice@example.com" || c1.Status != "ok" {
		t.Fatalf("unexpected claude 1: %+v", c1)
	}
	if len(c1.Windows) != 2 || *c1.Windows[0].UsedPercent != 42.5 || *c1.Windows[1].UsedPercent != 68 {
		t.Fatalf("unexpected claude 1 windows: %+v", c1.Windows)
	}

	// Claude 2 (awaiting data)
	c2 := snap.Accounts[1]
	if c2.Agent != "claude" || c2.Account != "work@studio.dev" || c2.Status != "awaiting_data" {
		t.Fatalf("unexpected claude 2: %+v", c2)
	}

	// Codex
	cx := snap.Accounts[2]
	if cx.Agent != "codex" || cx.Account != "dev@example.com" || cx.Plan != "Plus" || cx.Status != "ok" {
		t.Fatalf("unexpected codex: %+v", cx)
	}
	if len(cx.Windows) != 2 || *cx.Windows[0].UsedPercent != 60 || *cx.Windows[1].UsedPercent != 23 {
		t.Fatalf("unexpected codex windows: %+v", cx.Windows)
	}

	// Antigravity (5h sorted before weekly inside each group)
	ag := snap.Accounts[3]
	if ag.Agent != "antigravity" || ag.Account != "dev@example.com" || ag.Status != "ok" {
		t.Fatalf("unexpected antigravity: %+v", ag)
	}
	if len(ag.Windows) != 4 {
		t.Fatalf("expected 4 antigravity windows, got %d", len(ag.Windows))
	}
	if ag.Windows[0].ID != "gemini-5h" || *ag.Windows[0].UsedPercent != 3.8 {
		t.Fatalf("unexpected first antigravity window: %+v", ag.Windows[0])
	}
	if ag.Windows[1].ID != "gemini-weekly" || *ag.Windows[1].UsedPercent != 16.3 {
		t.Fatalf("unexpected second antigravity window: %+v", ag.Windows[1])
	}
}

func TestCollectLiveZeroTokenAndBackoff(t *testing.T) {
	now := time.Date(2026, 12, 26, 17, 0, 0, 0, time.UTC)
	home := t.TempDir()

	claudeDir := filepath.Join(home, ".claude")
	codexDir := filepath.Join(home, ".codex")
	mustMkdir(t, filepath.Join(claudeDir, "projects"))
	mustMkdir(t, filepath.Join(codexDir, "sessions"))

	mustWrite(t, filepath.Join(home, ".claude.json"), `{"oauthAccount":{"emailAddress":"alice@example.com","billingType":"stripe_subscription"}}`)
	jwtPayload := base64.RawURLEncoding.EncodeToString([]byte(`{"email":"alice@example.com","https://api.openai.com/auth":{"chatgpt_plan_type":"plus"}}`))
	mustWrite(t, filepath.Join(codexDir, "auth.json"), `{"tokens":{"id_token":"h.`+jwtPayload+`.s","access_token":"tok-codex","account_id":"acct-1"}}`)

	var claudeHits atomic.Int32
	claudeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := claudeHits.Add(1)
		if r.Header.Get("anthropic-beta") != claudeOAuthBetaHeader {
			http.Error(w, "missing beta header", http.StatusBadRequest)
			return
		}
		if n == 1 {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"five_hour": {"utilization": 34.5, "resets_at": "2026-12-26T20:00:00Z"},
				"seven_day": {"utilization": 52.0, "resets_at": "2026-12-31T00:00:00Z"}
			}`))
			return
		}
		http.Error(w, "rate limited", http.StatusTooManyRequests)
	}))
	defer claudeSrv.Close()

	codexSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("ChatGPT-Account-Id") != "acct-1" {
			http.Error(w, "missing account id", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"plan_type": "plus",
			"rate_limit": {
				"primary_window": {"used_percent": 18, "limit_window_seconds": 18000, "reset_at": 1798315200},
				"secondary_window": {"used_percent": 27, "limit_window_seconds": 604800, "reset_at": 1798846265}
			}
		}`))
	}))
	defer codexSrv.Close()

	cfg := config.Config{
		AgentDirs: map[parser.AgentType][]string{
			parser.AgentClaude: {filepath.Join(claudeDir, "projects")},
			parser.AgentCodex:  {filepath.Join(codexDir, "sessions")},
		},
		DisabledAgents: []parser.AgentType{parser.AgentAntigravity, parser.AgentAntigravityCLI},
	}

	limiter := NewLiveLimiter()
	opts := Options{
		HomeDir:        home,
		Now:            func() time.Time { return now },
		Live:           true,
		Limiter:        limiter,
		ClaudeUsageURL: claudeSrv.URL,
		CodexUsageURL:  codexSrv.URL,
		ClaudeTokenFn:  func(string, string) (string, error) { return "tok-claude", nil },
	}

	snap := Collect(context.Background(), cfg, opts)
	if len(snap.Accounts) != 2 {
		t.Fatalf("expected 2 accounts, got %d", len(snap.Accounts))
	}
	if snap.Accounts[0].Source != "oauth-usage" || *snap.Accounts[0].Windows[0].UsedPercent != 34.5 {
		t.Fatalf("unexpected live claude account: %+v", snap.Accounts[0])
	}
	if snap.Accounts[1].Source != "wham-usage" || *snap.Accounts[1].Windows[0].UsedPercent != 18 {
		t.Fatalf("unexpected live codex account: %+v", snap.Accounts[1])
	}

	// Second call within cooldown must NOT hit Claude endpoint again, and still
	// reads the persisted live drop cleanly.
	snap2 := Collect(context.Background(), cfg, opts)
	if claudeHits.Load() != 1 {
		t.Fatalf("expected Claude endpoint to be throttled by cooldown, hits = %d", claudeHits.Load())
	}
	if len(snap2.Accounts[0].Windows) != 2 || *snap2.Accounts[0].Windows[0].UsedPercent != 34.5 {
		t.Fatalf("expected persisted Claude live drop to survive cooldown: %+v", snap2.Accounts[0])
	}
}

func mustMkdir(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(p, 0o700); err != nil {
		t.Fatal(err)
	}
}

func mustWrite(t *testing.T, p, content string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}
