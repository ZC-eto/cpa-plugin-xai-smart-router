package main

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

func resetStateForTest() {
	globalState = newRouterState()
	storeConfig(defaultConfig())
}

func TestDecodeConfigDefaultsAndOverlay(t *testing.T) {
	cfg, err := decodeConfigYAML([]byte(`
strategy: sticky_only
ban_rps_seconds: 120
providers:
  - xai
  - codex
`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Strategy != strategyStickyOnly {
		t.Fatalf("strategy=%s", cfg.Strategy)
	}
	if cfg.BanRPSSeconds != 120 {
		t.Fatalf("ban_rps=%d", cfg.BanRPSSeconds)
	}
	if cfg.BanQuotaSeconds != 28800 {
		t.Fatalf("quota default lost: %d", cfg.BanQuotaSeconds)
	}
	if !cfg.providerAllowed("xai") || !cfg.providerAllowed("codex") {
		t.Fatal("providers filter")
	}
	if cfg.providerAllowed("claude") {
		t.Fatal("claude should be denied")
	}
}

func TestDecodeConfigEmptyProvidersMeansAll(t *testing.T) {
	cfg, err := decodeConfigYAML([]byte("providers: []\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.providersAll || !cfg.providerAllowed("anything") {
		t.Fatalf("expected all providers, got all=%v", cfg.providersAll)
	}
}

func TestExtractSessionID(t *testing.T) {
	opts := pluginapi.SchedulerOptions{
		Metadata: map[string]any{
			"user_id": "user_abc_account__session_deadbeef-0001-0002-0003-000000000004",
		},
	}
	id := extractSessionID(opts)
	if id != "claude-session:deadbeef-0001-0002-0003-000000000004" {
		t.Fatalf("got %q", id)
	}

	opts = pluginapi.SchedulerOptions{
		Headers: map[string][]string{
			"X-Session-ID": {"sess-42"},
		},
	}
	id = extractSessionID(opts)
	if id != "hdr:x-session-id:sess-42" {
		t.Fatalf("got %q", id)
	}
}

func TestClassifyFailure(t *testing.T) {
	cfg := defaultConfig()
	c := classifyFailure(429, `{"code":"subscription:free-usage-exhausted","error":"used all"}`, cfg)
	if c.Reason != banReasonQuota || c.Seconds != cfg.BanQuotaSeconds {
		t.Fatalf("quota: %+v", c)
	}
	c = classifyFailure(429, `Requests per Second (actual/limit): 2/2`, cfg)
	if c.Reason != banReasonRPS {
		t.Fatalf("rps: %+v", c)
	}
	c = classifyFailure(403, `permission-denied Access to the chat endpoint is denied`, cfg)
	if c.Reason != banReasonAuthDead {
		t.Fatalf("auth: %+v", c)
	}
}

func TestSpreadPrefersNeverUsedAndSticky(t *testing.T) {
	resetStateForTest()
	cfg := defaultConfig()
	cfg.LogPicks = false
	storeConfig(cfg)

	cands := []pluginapi.SchedulerAuthCandidate{
		{ID: "a1", Provider: "xai", Status: "active"},
		{ID: "a2", Provider: "xai", Status: "active"},
		{ID: "a3", Provider: "xai", Status: "active"},
	}
	// burn a1 once so it is not "never used"
	globalState.mu.Lock()
	globalState.noteSuccess("a1", 10, cfg, time.Now())
	globalState.mu.Unlock()

	// first new session should prefer cold (a2 or a3)
	req := pluginapi.SchedulerPickRequest{
		Provider: "xai",
		Model:    "grok-4.5",
		Options: pluginapi.SchedulerOptions{
			Headers: map[string][]string{"X-Session-ID": {"s1"}},
		},
		Candidates: cands,
	}
	resp, err := pickAuth(req)
	if err != nil || !resp.Handled || resp.AuthID == "" {
		t.Fatalf("pick1: %+v err=%v", resp, err)
	}
	if resp.AuthID == "a1" {
		t.Fatalf("should prefer never-used, got a1")
	}
	first := resp.AuthID

	// sticky: same session again
	resp2, err := pickAuth(req)
	if err != nil || resp2.AuthID != first {
		t.Fatalf("sticky want %s got %+v err=%v", first, resp2, err)
	}

	// different session should get another cold or continue RR
	req.Options.Headers = map[string][]string{"X-Session-ID": {"s2"}}
	resp3, err := pickAuth(req)
	if err != nil || !resp3.Handled {
		t.Fatalf("pick3: %+v err=%v", resp3, err)
	}
}

func TestBanSkipsCandidate(t *testing.T) {
	resetStateForTest()
	cfg := defaultConfig()
	storeConfig(cfg)

	// ban a1 for quota
	globalState.mu.Lock()
	globalState.applyBan("a1", failClass{Reason: banReasonQuota, Seconds: 3600, Snippet: "exhausted"}, time.Now())
	globalState.mu.Unlock()

	req := pluginapi.SchedulerPickRequest{
		Provider: "xai",
		Model:    "grok-4.5",
		Options: pluginapi.SchedulerOptions{
			Headers: map[string][]string{"X-Session-ID": {"s-ban"}},
		},
		Candidates: []pluginapi.SchedulerAuthCandidate{
			{ID: "a1", Provider: "xai", Status: "active"},
			{ID: "a2", Provider: "xai", Status: "active"},
		},
	}
	resp, err := pickAuth(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.AuthID != "a2" {
		t.Fatalf("want a2 got %+v", resp)
	}
}

func TestUsageQuotaBan(t *testing.T) {
	resetStateForTest()
	handleUsage(pluginapi.UsageRecord{
		Provider: "xai",
		AuthID:   "dead-auth",
		Failed:   true,
		Failure: pluginapi.UsageFailure{
			StatusCode: 429,
			Body:       `{"code":"subscription:free-usage-exhausted","error":"You've used all the included free usage"}`,
		},
	})
	globalState.mu.Lock()
	banned, reason := globalState.isBanned("dead-auth", time.Now())
	globalState.mu.Unlock()
	if !banned || reason != banReasonQuota {
		t.Fatalf("banned=%v reason=%s", banned, reason)
	}
}

func TestSuccessClearsRPSBanOnly(t *testing.T) {
	resetStateForTest()
	cfg := defaultConfig()
	storeConfig(cfg)

	globalState.mu.Lock()
	globalState.applyBan("x", failClass{Reason: banReasonRPS, Seconds: 300}, time.Now())
	globalState.mu.Unlock()

	handleUsage(pluginapi.UsageRecord{Provider: "xai", AuthID: "x", Failed: false, Detail: pluginapi.UsageDetail{TotalTokens: 5}})

	globalState.mu.Lock()
	banned, _ := globalState.isBanned("x", time.Now())
	globalState.mu.Unlock()
	if banned {
		t.Fatal("rps ban should clear on success")
	}

	globalState.mu.Lock()
	globalState.applyBan("y", failClass{Reason: banReasonQuota, Seconds: 300}, time.Now())
	globalState.mu.Unlock()
	handleUsage(pluginapi.UsageRecord{Provider: "xai", AuthID: "y", Failed: false})
	globalState.mu.Lock()
	banned, reason := globalState.isBanned("y", time.Now())
	globalState.mu.Unlock()
	if !banned || reason != banReasonQuota {
		t.Fatalf("quota ban must remain: banned=%v reason=%s", banned, reason)
	}
}

func TestProviderPassthrough(t *testing.T) {
	resetStateForTest()
	req := pluginapi.SchedulerPickRequest{
		Provider: "claude",
		Model:    "opus",
		Candidates: []pluginapi.SchedulerAuthCandidate{
			{ID: "c1", Provider: "claude", Status: "active"},
		},
	}
	resp, err := pickAuth(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Handled {
		t.Fatalf("claude should be unhandled by default xai-only filter: %+v", resp)
	}
}

func TestStickyOnlyDelegates(t *testing.T) {
	resetStateForTest()
	cfg := defaultConfig()
	cfg.Strategy = strategyStickyOnly
	storeConfig(cfg)

	req := pluginapi.SchedulerPickRequest{
		Provider: "xai",
		Model:    "grok-4.5",
		Options: pluginapi.SchedulerOptions{
			Headers: map[string][]string{"X-Session-ID": {"s-st"}},
		},
		Candidates: []pluginapi.SchedulerAuthCandidate{
			{ID: "a1", Status: "active"},
		},
	}
	resp, err := pickAuth(req)
	if err != nil {
		t.Fatal(err)
	}
	if !resp.Handled || resp.DelegateBuiltin != pluginapi.SchedulerBuiltinRoundRobin {
		t.Fatalf("want delegate RR got %+v", resp)
	}
}

func TestRegistrationJSON(t *testing.T) {
	reg := pluginRegistration()
	raw, err := json.Marshal(reg)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	caps := m["capabilities"].(map[string]any)
	if caps["scheduler"] != true || caps["usage_plugin"] != true {
		t.Fatalf("caps=%v", caps)
	}
}

func TestHandleMethodPick(t *testing.T) {
	resetStateForTest()
	req := pluginapi.SchedulerPickRequest{
		Provider: "xai",
		Model:    "grok-4.5",
		Options: pluginapi.SchedulerOptions{
			Headers: map[string][]string{"X-Session-ID": {"rpc-1"}},
		},
		Candidates: []pluginapi.SchedulerAuthCandidate{
			{ID: "z1", Status: "active"},
		},
	}
	raw, _ := json.Marshal(req)
	out, err := handleMethod("scheduler.pick", raw)
	if err != nil {
		t.Fatal(err)
	}
	var env envelope
	if err := json.Unmarshal(out, &env); err != nil || !env.OK {
		t.Fatalf("env=%v err=%v", env, err)
	}
	var resp pluginapi.SchedulerPickResponse
	if err := json.Unmarshal(env.Result, &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.Handled || resp.AuthID != "z1" {
		t.Fatalf("resp=%+v", resp)
	}
}

func TestStickyIgnoresRecentFail(t *testing.T) {
	resetStateForTest()
	cfg := defaultConfig()
	cfg.RecentFailAvoidSeconds = 60
	storeConfig(cfg)

	// Bind session to a1, then mark a1 as recently failed (but not soft-banned).
	req := pluginapi.SchedulerPickRequest{
		Provider: "xai",
		Model:    "grok-4.5",
		Options: pluginapi.SchedulerOptions{
			Headers: map[string][]string{"X-Session-ID": {"sticky-rf"}},
		},
		Candidates: []pluginapi.SchedulerAuthCandidate{
			{ID: "a1", Status: "active"},
			{ID: "a2", Status: "active"},
		},
	}
	resp, err := pickAuth(req)
	if err != nil || resp.AuthID == "" {
		t.Fatalf("initial pick: %+v err=%v", resp, err)
	}
	bound := resp.AuthID

	globalState.mu.Lock()
	globalState.noteFail(bound, time.Now())
	globalState.mu.Unlock()

	resp2, err := pickAuth(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp2.AuthID != bound {
		t.Fatalf("sticky should keep %s despite recent_fail, got %s", bound, resp2.AuthID)
	}
}

func TestStickyDropsOnSoftBan(t *testing.T) {
	resetStateForTest()
	req := pluginapi.SchedulerPickRequest{
		Provider: "xai",
		Model:    "grok-4.5",
		Options: pluginapi.SchedulerOptions{
			Headers: map[string][]string{"X-Session-ID": {"sticky-ban"}},
		},
		Candidates: []pluginapi.SchedulerAuthCandidate{
			{ID: "a1", Status: "active"},
			{ID: "a2", Status: "active"},
		},
	}
	resp, err := pickAuth(req)
	if err != nil || resp.AuthID == "" {
		t.Fatalf("initial: %+v err=%v", resp, err)
	}
	bound := resp.AuthID

	globalState.mu.Lock()
	globalState.applyBan(bound, failClass{Reason: banReasonQuota, Seconds: 3600}, time.Now())
	globalState.mu.Unlock()

	resp2, err := pickAuth(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp2.AuthID == bound {
		t.Fatalf("soft-ban should force rebind away from %s", bound)
	}
	if resp2.AuthID == "" || !resp2.Handled {
		t.Fatalf("expected rebind: %+v", resp2)
	}
}

func TestClassifyDoesNotTreatBareSubscription(t *testing.T) {
	cfg := defaultConfig()
	// Unrelated body mentioning subscription plan should not be quota.
	c := classifyFailure(500, `{"error":"subscription:plan-upgrade-required"}`, cfg)
	if c.Reason == banReasonQuota {
		t.Fatalf("bare subscription: must not be quota, got %+v", c)
	}
}

func TestBare401WithoutBodyNotAuthDead(t *testing.T) {
	cfg := defaultConfig()
	c := classifyFailure(401, "", cfg)
	if c.Reason == banReasonAuthDead {
		t.Fatalf("empty-body 401 should not be auth_dead long ban, got %+v", c)
	}
}

func TestSpreadMixGivesWarmSlotEventually(t *testing.T) {
	resetStateForTest()
	cfg := defaultConfig()
	cfg.PreferNeverUsed = true
	storeConfig(cfg)

	globalState.mu.Lock()
	globalState.noteSuccess("warm1", 1, cfg, time.Now())
	globalState.mu.Unlock()

	cands := []pluginapi.SchedulerAuthCandidate{
		{ID: "warm1", Status: "active"},
		{ID: "cold1", Status: "active"},
		{ID: "cold2", Status: "active"},
	}
	// 4 new sessions: slots 0,1,2 cold; 3 all (can hit warm).
	sawWarm := false
	sawCold := false
	for i := 0; i < 4; i++ {
		req := pluginapi.SchedulerPickRequest{
			Provider: "xai",
			Model:    "grok-4.5",
			Options: pluginapi.SchedulerOptions{
				Headers: map[string][]string{"X-Session-ID": {fmt.Sprintf("mix-%d", i)}},
			},
			Candidates: cands,
		}
		resp, err := pickAuth(req)
		if err != nil || !resp.Handled {
			t.Fatalf("i=%d resp=%+v err=%v", i, resp, err)
		}
		if resp.AuthID == "warm1" {
			sawWarm = true
		}
		if resp.AuthID == "cold1" || resp.AuthID == "cold2" {
			sawCold = true
		}
	}
	if !sawCold {
		t.Fatal("expected some cold picks")
	}
	if !sawWarm {
		t.Fatal("expected mix slot to allow warm pick within 4 sessions")
	}
}

func TestPersistLoadOnce(t *testing.T) {
	resetStateForTest()
	cfg := defaultConfig()
	cfg.PersistState = true
	dir := t.TempDir()
	cfg.StatePath = dir + "/state.json"
	storeConfig(cfg)

	globalState.mu.Lock()
	globalState.applyBan("persist-a", failClass{Reason: banReasonRPS, Seconds: 600}, time.Now())
	globalState.mu.Unlock()
	forcePersist(cfg)

	// Simulate reconfigure reloading: first load applies, second must not wipe newer memory.
	globalState = newRouterState()
	storeConfig(cfg)
	maybeLoadPersist(cfg)
	globalState.mu.Lock()
	banned, _ := globalState.isBanned("persist-a", time.Now())
	globalState.mu.Unlock()
	if !banned {
		t.Fatal("first load should restore ban")
	}

	// In-memory update after load
	globalState.mu.Lock()
	globalState.applyBan("persist-b", failClass{Reason: banReasonQuota, Seconds: 1000}, time.Now())
	globalState.mu.Unlock()

	// Second load must be no-op (would wipe persist-b if it reloaded empty disk without b).
	maybeLoadPersist(cfg)
	globalState.mu.Lock()
	_, okB := globalState.auths["persist-b"]
	globalState.mu.Unlock()
	if !okB {
		t.Fatal("second load must not clobber in-memory state")
	}
}
