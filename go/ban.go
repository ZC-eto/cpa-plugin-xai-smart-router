package main

import (
	"strings"
	"time"
)

type banReason string

const (
	banReasonNone     banReason = ""
	banReasonQuota    banReason = "quota"
	banReasonRPS      banReason = "rps"
	banReasonAuthDead banReason = "auth_dead"
	banReasonOther    banReason = "other"
)

type failClass struct {
	Reason  banReason
	Seconds int
	Snippet string
}

func classifyFailure(status int, body string, cfg pluginConfig) failClass {
	bodyLower := strings.ToLower(body)
	snippet := body
	if len(snippet) > 180 {
		snippet = snippet[:180]
	}

	// Quota / free usage first (also often status 429).
	// Keep matches specific — do not use bare "subscription:" (too broad).
	if containsAny(bodyLower,
		"free-usage-exhausted",
		"subscription:free-usage",
		"subscription:free-usage-exhausted",
		"used all the included free",
		"included free usage",
		"free usage for model",
		"usage resets over a rolling 24-hour window",
	) {
		return failClass{Reason: banReasonQuota, Seconds: cfg.BanQuotaSeconds, Snippet: snippet}
	}

	// Auth death: explicit permission/token errors, or 401/403 with a body that
	// looks denied. Bare 401/403 with empty body → other (often refreshable).
	if containsAny(bodyLower,
		"permission-denied",
		"access to the chat endpoint is denied",
		"account is suspended",
		"account suspended",
		"account disabled",
		"credential revoked",
	) {
		return failClass{Reason: banReasonAuthDead, Seconds: cfg.BanAuthDeadSeconds, Snippet: snippet}
	}
	if (status == 401 || status == 403) && strings.TrimSpace(body) != "" {
		// Non-empty 401/403 body: treat as auth_dead for xAI-style denied payloads.
		if containsAny(bodyLower, "unauthorized", "forbidden", "denied", "revoked", "suspended", "disabled") {
			return failClass{Reason: banReasonAuthDead, Seconds: cfg.BanAuthDeadSeconds, Snippet: snippet}
		}
	}

	// RPS / rate limit.
	if status == 429 || containsAny(bodyLower,
		"resource-exhausted",
		"some resource has been exhausted",
		"requests per second",
		"rate limit",
		"rate_limit",
		"too many requests",
		"you are sending requests too quickly",
	) {
		return failClass{Reason: banReasonRPS, Seconds: cfg.BanRPSSeconds, Snippet: snippet}
	}

	if status >= 400 || strings.TrimSpace(body) != "" {
		return failClass{Reason: banReasonOther, Seconds: cfg.BanOtherSeconds, Snippet: snippet}
	}
	return failClass{Reason: banReasonOther, Seconds: cfg.BanOtherSeconds, Snippet: snippet}
}

func containsAny(s string, parts ...string) bool {
	for _, p := range parts {
		if p != "" && strings.Contains(s, p) {
			return true
		}
	}
	return false
}

func (s *routerState) applyBan(authID string, class failClass, now time.Time) {
	if authID == "" || class.Reason == banReasonNone || class.Seconds <= 0 {
		return
	}
	until := now.Add(time.Duration(class.Seconds) * time.Second)
	st := s.ensureAuth(authID)
	// Keep the later deadline; do not shorten an existing longer ban.
	if st.BannedUntil.After(until) && st.BanReason != banReasonNone {
		st.LastFailAt = now
		st.FailCount++
		st.LastFailSnippet = class.Snippet
		s.dropSessionsForAuth(authID)
		return
	}
	st.BannedUntil = until
	st.BanReason = class.Reason
	st.LastFailAt = now
	st.FailCount++
	st.LastFailSnippet = class.Snippet
	s.dropSessionsForAuth(authID)
}

func (s *routerState) noteSuccess(authID string, tokens int64, cfg pluginConfig, now time.Time) {
	if authID == "" {
		return
	}
	st := s.ensureAuth(authID)
	st.SuccessCount++
	if tokens > 0 {
		st.TokenTotal += tokens
	}
	st.LastSuccessAt = now
	if cfg.BanOnSuccessClearRPS && st.BanReason == banReasonRPS {
		st.BannedUntil = time.Time{}
		st.BanReason = banReasonNone
	}
}

func (s *routerState) noteFail(authID string, now time.Time) {
	if authID == "" {
		return
	}
	st := s.ensureAuth(authID)
	st.LastFailAt = now
	// FailCount is also bumped in applyBan; if ban seconds=0 still count fail.
	if st.BanReason == banReasonNone {
		st.FailCount++
	}
}

func (s *routerState) isBanned(authID string, now time.Time) (bool, banReason) {
	st, ok := s.auths[authID]
	if !ok {
		return false, banReasonNone
	}
	if st.BanReason == banReasonNone || st.BannedUntil.IsZero() {
		return false, banReasonNone
	}
	if now.Before(st.BannedUntil) {
		return true, st.BanReason
	}
	// Expired: clear.
	st.BannedUntil = time.Time{}
	st.BanReason = banReasonNone
	return false, banReasonNone
}

func (s *routerState) recentlyFailed(authID string, avoid time.Duration, now time.Time) bool {
	if avoid <= 0 {
		return false
	}
	st, ok := s.auths[authID]
	if !ok || st.LastFailAt.IsZero() {
		return false
	}
	return now.Sub(st.LastFailAt) < avoid
}

func (s *routerState) neverUsed(authID string) bool {
	st, ok := s.auths[authID]
	if !ok {
		return true
	}
	return st.SuccessCount == 0 && st.FailCount == 0
}
