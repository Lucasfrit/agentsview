package server

import (
	"context"
	"sync"
	"time"

	"go.kenn.io/agentsview/internal/subusage"
)

const subscriptionUsageCacheTTL = 60 * time.Second

type subscriptionUsageCache struct {
	mu       sync.Mutex
	snapshot subusage.Snapshot
	fetched  time.Time
	hasValue bool
	limiter  *subusage.LiveLimiter
}

type usageSubscriptionsInput struct {
	Refresh bool `query:"refresh" doc:"Bypass the short cache and re-query local subscription quota sources"`
	Live    bool `query:"live" doc:"Also perform zero-token live quota fetches from configured Claude and Codex accounts (subject to per-account cooldowns)"`
}

func (s *Server) humaUsageSubscriptions(
	ctx context.Context,
	in *usageSubscriptionsInput,
) (*jsonOutput[subusage.Snapshot], error) {
	live := in.Live || in.Refresh
	if s.subUsageCache != nil && !in.Refresh && !in.Live {
		s.subUsageCache.mu.Lock()
		if s.subUsageCache.hasValue && time.Since(s.subUsageCache.fetched) < subscriptionUsageCacheTTL {
			snap := s.subUsageCache.snapshot
			s.subUsageCache.mu.Unlock()
			return &jsonOutput[subusage.Snapshot]{Body: snap}, nil
		}
		s.subUsageCache.mu.Unlock()
	}

	var limiter *subusage.LiveLimiter
	if s.subUsageCache != nil {
		s.subUsageCache.mu.Lock()
		if s.subUsageCache.limiter == nil {
			s.subUsageCache.limiter = subusage.NewLiveLimiter()
		}
		limiter = s.subUsageCache.limiter
		s.subUsageCache.mu.Unlock()
	}

	cfg := s.ingestionConfig()
	snap := subusage.Collect(ctx, cfg, subusage.Options{
		Live:    live,
		Limiter: limiter,
	})

	if s.subUsageCache != nil {
		s.subUsageCache.mu.Lock()
		s.subUsageCache.snapshot = snap
		s.subUsageCache.fetched = time.Now()
		s.subUsageCache.hasValue = true
		s.subUsageCache.mu.Unlock()
	}
	return &jsonOutput[subusage.Snapshot]{Body: snap}, nil
}
