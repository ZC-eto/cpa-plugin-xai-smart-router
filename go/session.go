package main

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// Claude Code: user_{hash}_account__session_{uuid}
var sessionPattern = regexp.MustCompile(`(?i)_session_([a-f0-9-]+)$`)

func extractSessionID(opts pluginapi.SchedulerOptions) string {
	// 1) metadata.user_id
	if opts.Metadata != nil {
		if raw, ok := opts.Metadata["user_id"]; ok {
			if s := sessionFromUserID(raw); s != "" {
				return s
			}
		}
		// common alternates
		for _, key := range []string{"session_id", "sessionId", "conversation_id", "conversationId"} {
			if raw, ok := opts.Metadata[key]; ok {
				if s := stringFromAny(raw); s != "" {
					return "meta:" + s
				}
			}
		}
	}

	// 2) headers
	if id := headerFirst(opts.Headers, "X-Session-ID", "x-session-id"); id != "" {
		return "hdr:x-session-id:" + id
	}
	if id := headerFirst(opts.Headers, "Session_id", "Session-Id", "session_id", "session-id"); id != "" {
		return "hdr:session-id:" + id
	}
	if id := headerFirst(opts.Headers, "X-Client-Request-Id", "x-client-request-id"); id != "" {
		return "hdr:x-client-request-id:" + id
	}
	if id := headerFirst(opts.Headers, "Conversation-Id", "conversation_id", "conversation-id"); id != "" {
		return "hdr:conversation-id:" + id
	}
	return ""
}

func sessionFromUserID(raw any) string {
	s := stringFromAny(raw)
	if s == "" {
		return ""
	}
	if m := sessionPattern.FindStringSubmatch(s); len(m) == 2 {
		return "claude-session:" + strings.ToLower(m[1])
	}
	// whole user_id still useful as sticky key
	return "user-id:" + s
}

func stringFromAny(v any) string {
	switch t := v.(type) {
	case string:
		return strings.TrimSpace(t)
	case fmt.Stringer:
		return strings.TrimSpace(t.String())
	default:
		if v == nil {
			return ""
		}
		return strings.TrimSpace(fmt.Sprint(v))
	}
}

func headerFirst(headers map[string][]string, names ...string) string {
	if headers == nil {
		return ""
	}
	// exact keys first
	for _, name := range names {
		if vals, ok := headers[name]; ok {
			for _, v := range vals {
				if s := strings.TrimSpace(v); s != "" {
					return s
				}
			}
		}
	}
	// case-insensitive scan
	lowerWant := make(map[string]struct{}, len(names))
	for _, n := range names {
		lowerWant[strings.ToLower(n)] = struct{}{}
	}
	for k, vals := range headers {
		if _, ok := lowerWant[strings.ToLower(k)]; !ok {
			continue
		}
		for _, v := range vals {
			if s := strings.TrimSpace(v); s != "" {
				return s
			}
		}
	}
	return ""
}

func sessionCacheKey(sessionID, model string, includeModel bool) string {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return ""
	}
	if !includeModel {
		return sessionID
	}
	model = strings.TrimSpace(model)
	if model == "" {
		return sessionID
	}
	return sessionID + "\x00" + model
}

// shortKey for logs
func shortKey(s string) string {
	if s == "" {
		return "-"
	}
	if len(s) <= 16 {
		return s
	}
	sum := sha1.Sum([]byte(s))
	return s[:12] + "…" + hex.EncodeToString(sum[:3])
}

func (s *routerState) getSessionAuth(key string, now time.Time, ttl time.Duration) (string, bool) {
	if key == "" {
		return "", false
	}
	ent, ok := s.sessions[key]
	if !ok {
		return "", false
	}
	if now.After(ent.ExpiresAt) {
		delete(s.sessions, key)
		return "", false
	}
	// refresh TTL on hit
	ent.ExpiresAt = now.Add(ttl)
	s.sessions[key] = ent
	return ent.AuthID, true
}

func (s *routerState) setSessionAuth(key, authID string, now time.Time, ttl time.Duration) {
	if key == "" || authID == "" {
		return
	}
	s.sessions[key] = sessionBinding{
		AuthID:    authID,
		ExpiresAt: now.Add(ttl),
	}
}

func (s *routerState) dropSessionsForAuth(authID string) {
	if authID == "" {
		return
	}
	for k, ent := range s.sessions {
		if ent.AuthID == authID {
			delete(s.sessions, k)
		}
	}
}

func (s *routerState) purgeExpiredSessions(now time.Time) {
	for k, ent := range s.sessions {
		if now.After(ent.ExpiresAt) {
			delete(s.sessions, k)
		}
	}
}
