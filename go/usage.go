package main

import (
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// wireUsageRecord mirrors pluginapi.UsageRecord JSON (host types have no json tags;
// encoding/json therefore emits exported field names as-is).
type wireUsageRecord struct {
	Provider  string `json:"Provider"`
	Model     string `json:"Model"`
	AuthID    string `json:"AuthID"`
	AuthIndex string `json:"AuthIndex"`
	Failed    bool   `json:"Failed"`
	Failure   struct {
		StatusCode int    `json:"StatusCode"`
		Body       string `json:"Body"`
	} `json:"Failure"`
	Detail struct {
		InputTokens     int64 `json:"InputTokens"`
		OutputTokens    int64 `json:"OutputTokens"`
		ReasoningTokens int64 `json:"ReasoningTokens"`
		TotalTokens     int64 `json:"TotalTokens"`
	} `json:"Detail"`
}

func handleUsage(rec pluginapi.UsageRecord) {
	applyUsage(
		rec.Provider,
		rec.AuthID,
		rec.AuthIndex,
		rec.Failed,
		rec.Failure.StatusCode,
		rec.Failure.Body,
		rec.Detail.TotalTokens,
		rec.Detail.InputTokens,
		rec.Detail.OutputTokens,
		rec.Detail.ReasoningTokens,
	)
}

func handleUsageRaw(rec wireUsageRecord) {
	applyUsage(
		rec.Provider,
		rec.AuthID,
		rec.AuthIndex,
		rec.Failed,
		rec.Failure.StatusCode,
		rec.Failure.Body,
		rec.Detail.TotalTokens,
		rec.Detail.InputTokens,
		rec.Detail.OutputTokens,
		rec.Detail.ReasoningTokens,
	)
}

func applyUsage(provider, authID, authIndex string, failed bool, status int, body string, total, in, out, reason int64) {
	cfg := loadConfig()
	provider = strings.TrimSpace(provider)
	// Usage records without an explicit xAI provider are deliberately ignored.
	// This is the second isolation gate after scheduler.pick and guarantees that
	// the plugin cannot mutate routing state for Codex, OpenAI, Claude or Gemini.
	if !cfg.providerAllowed(provider) {
		return
	}
	id := strings.TrimSpace(authID)
	if id == "" {
		id = strings.TrimSpace(authIndex)
	}
	if id == "" {
		return
	}

	tokens := total
	if tokens <= 0 {
		tokens = in + out + reason
	}
	now := time.Now()

	globalState.mu.Lock()
	if !failed {
		globalState.noteSuccess(id, tokens, cfg, now)
		globalState.mu.Unlock()
		maybePersist(cfg)
		return
	}

	class := classifyFailure(status, body, cfg)
	if class.Seconds > 0 {
		globalState.applyBan(id, class, now)
		logInfo("ban auth=%s reason=%s seconds=%d status=%d body=%q",
			id, class.Reason, class.Seconds, status, trim(class.Snippet, 120))
	} else {
		globalState.noteFail(id, now)
	}
	globalState.mu.Unlock()
	maybePersist(cfg)
}

func trim(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
