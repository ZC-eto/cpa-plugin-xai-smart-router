package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

func pickAuth(req pluginapi.SchedulerPickRequest) (pluginapi.SchedulerPickResponse, error) {
	cfg := loadConfig()
	provider := strings.TrimSpace(req.Provider)
	if !cfg.providerAllowed(provider) {
		// Strict isolation boundary: mixed and non-xAI routes always use the host.
		return pluginapi.SchedulerPickResponse{Handled: false}, nil
	}

	now := time.Now()
	ttl := time.Duration(cfg.SessionTTLSeconds) * time.Second
	avoid := time.Duration(cfg.RecentFailAvoidSeconds) * time.Second

	sessionID := extractSessionID(req.Options)
	stickyEnabled := cfg.SessionSticky || cfg.Strategy == strategyStickyOnly
	cacheKey := ""
	if stickyEnabled {
		cacheKey = sessionCacheKey(sessionID, req.Model, cfg.SessionKeyIncludeModel)
	}

	globalState.mu.Lock()
	defer globalState.mu.Unlock()

	globalState.purgeExpiredSessions(now)

	// Sticky first: only ban / host-status gate it. Do NOT apply recent_fail_avoid here,
	// otherwise a single transient 429 would rebind the whole session for 45s.
	if cacheKey != "" {
		if authID, ok := globalState.getSessionAuth(cacheKey, now, ttl); ok {
			if cand := findStickyCandidate(req.Candidates, authID, cfg, now); cand != nil {
				if cfg.LogPicks {
					logInfo("pick sticky-hit provider=%s model=%s session=%s auth=%s", provider, req.Model, shortKey(sessionID), authID)
				}
				return pluginapi.SchedulerPickResponse{AuthID: authID, Handled: true}, nil
			}
			// Binding stale (banned / non-ready / missing) — drop and rebind.
			delete(globalState.sessions, cacheKey)
		}
	}

	// New allocation / rebind: exclude recent failures so retries fan out.
	ready := filterReady(req.Candidates, cfg, now, avoid)
	if len(ready) == 0 {
		// Last resort: ignore recent_fail window so we don't empty the pool completely.
		ready = filterReady(req.Candidates, cfg, now, 0)
	}
	if len(ready) == 0 {
		if cfg.LogPicks {
			logInfo("pick provider=%s model=%s session=%s ready=0 → unhandled", provider, req.Model, shortKey(sessionID))
		}
		return pluginapi.SchedulerPickResponse{Handled: false}, nil
	}

	switch cfg.Strategy {
	case strategyStickyOnly:
		// Miss: host RR. Plugin session map is not updated on delegate (needs host affinity).
		if cfg.LogPicks {
			logInfo("pick sticky_only miss → delegate round-robin provider=%s model=%s session=%s", provider, req.Model, shortKey(sessionID))
		}
		return pluginapi.SchedulerPickResponse{
			DelegateBuiltin: pluginapi.SchedulerBuiltinRoundRobin,
			Handled:         true,
		}, nil
	case strategyFillFirstLegacy:
		if cfg.LogPicks {
			logInfo("pick fill_first_legacy → delegate fill-first provider=%s model=%s session=%s", provider, req.Model, shortKey(sessionID))
		}
		return pluginapi.SchedulerPickResponse{
			DelegateBuiltin: pluginapi.SchedulerBuiltinFillFirst,
			Handled:         true,
		}, nil
	default:
		// spread
	}

	pool := ready
	bucket := "all"
	if cfg.PreferNeverUsed {
		cold := make([]pluginapi.SchedulerAuthCandidate, 0, len(ready))
		for _, c := range ready {
			if globalState.neverUsed(c.ID) {
				cold = append(cold, c)
			}
		}
		if len(cold) > 0 {
			// Explore cold pool most of the time, but reserve ~1/4 picks for the full
			// ready set so proven accounts still receive new sessions.
			// Slots 0,1,2 → cold; slot 3 → all (first pick prefers cold).
			cursorKeyMix := fmt.Sprintf("%s|%s|mix", strings.ToLower(provider), strings.TrimSpace(req.Model))
			slot := globalState.nextRR(cursorKeyMix, 4)
			if slot < 3 {
				pool = cold
				bucket = "cold"
			} else {
				bucket = "all"
			}
		}
	}

	cursorKey := fmt.Sprintf("%s|%s|%s", strings.ToLower(provider), strings.TrimSpace(req.Model), bucket)
	idx := globalState.nextRR(cursorKey, len(pool))
	selected := pool[idx]

	if cacheKey != "" {
		globalState.setSessionAuth(cacheKey, selected.ID, now, ttl)
	}

	if cfg.LogPicks {
		logInfo("pick spread provider=%s model=%s session=%s auth=%s ready=%d pool=%d bucket=%s idx=%d",
			provider, req.Model, shortKey(sessionID), selected.ID, len(ready), len(pool), bucket, idx)
	}
	return pluginapi.SchedulerPickResponse{AuthID: selected.ID, Handled: true}, nil
}

// findStickyCandidate allows sticky reuse unless the auth is soft-banned or host-not-ready.
// recent_fail_avoid is intentionally ignored for sticky hits.
func findStickyCandidate(cands []pluginapi.SchedulerAuthCandidate, authID string, cfg pluginConfig, now time.Time) *pluginapi.SchedulerAuthCandidate {
	authID = strings.TrimSpace(authID)
	if authID == "" {
		return nil
	}
	for i := range cands {
		c := &cands[i]
		if !cfg.providerAllowed(c.Provider) {
			continue
		}
		if strings.TrimSpace(c.ID) != authID {
			continue
		}
		if cfg.SkipNonReady && !isReadyStatus(c.Status) {
			return nil
		}
		if banned, _ := globalState.isBanned(authID, now); banned {
			return nil
		}
		return c
	}
	return nil
}

func filterReady(cands []pluginapi.SchedulerAuthCandidate, cfg pluginConfig, now time.Time, avoid time.Duration) []pluginapi.SchedulerAuthCandidate {
	out := make([]pluginapi.SchedulerAuthCandidate, 0, len(cands))
	for _, c := range cands {
		if !cfg.providerAllowed(c.Provider) {
			continue
		}
		id := strings.TrimSpace(c.ID)
		if id == "" {
			continue
		}
		if cfg.SkipNonReady && !isReadyStatus(c.Status) {
			continue
		}
		if banned, _ := globalState.isBanned(id, now); banned {
			continue
		}
		if avoid > 0 && globalState.recentlyFailed(id, avoid, now) {
			continue
		}
		out = append(out, c)
	}
	return out
}

func isReadyStatus(status string) bool {
	s := strings.ToLower(strings.TrimSpace(status))
	if s == "" {
		// empty = assume host already filtered to usable set
		return true
	}
	switch s {
	case "ready", "active", "available", "ok", "idle", "enabled":
		return true
	case "disabled", "cooldown", "cooling", "suspended", "banned", "error", "unavailable", "quota", "exhausted":
		return false
	default:
		// unknown statuses: be permissive so we do not empty the pool by accident
		if strings.Contains(s, "disable") || strings.Contains(s, "cool") || strings.Contains(s, "suspend") {
			return false
		}
		return true
	}
}
