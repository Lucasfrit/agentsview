package server_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"go.kenn.io/agentsview/internal/subusage"
)

func TestUsageSubscriptionsEndpoint(t *testing.T) {
	t.Parallel()
	te := setup(t)

	w := te.get(t, "/api/v1/usage/subscriptions")
	assertStatus(t, w, http.StatusOK)

	var snap subusage.Snapshot
	if err := json.Unmarshal(w.Body.Bytes(), &snap); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if snap.CollectedAt == "" {
		t.Fatalf("expected non-empty collected_at")
	}
	if snap.Accounts == nil {
		t.Fatalf("expected non-nil accounts array")
	}
}
