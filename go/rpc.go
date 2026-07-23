package main

import (
	"encoding/json"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

const pluginVersion = "0.2.0"

type envelope struct {
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *envelopeError  `json:"error,omitempty"`
}

type envelopeError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type lifecycleRequest struct {
	ConfigYAML []byte `json:"config_yaml"`
}

type registration struct {
	SchemaVersion uint32                 `json:"schema_version"`
	Metadata      pluginapi.Metadata     `json:"metadata"`
	Capabilities  registrationCapability `json:"capabilities"`
}

type registrationCapability struct {
	Scheduler   bool `json:"scheduler"`
	UsagePlugin bool `json:"usage_plugin"`
}

func handleMethod(method string, request []byte) ([]byte, error) {
	switch method {
	case pluginabi.MethodPluginRegister, pluginabi.MethodPluginReconfigure:
		if err := configure(request); err != nil {
			return nil, err
		}
		return okEnvelope(pluginRegistration())
	case pluginabi.MethodSchedulerPick:
		return handlePick(request)
	case pluginabi.MethodUsageHandle:
		return handleUsageMethod(request)
	case pluginabi.MethodPluginShutdown:
		onShutdown()
		return okEnvelope(map[string]any{})
	default:
		return errorEnvelope("unknown_method", "unknown method: "+method), nil
	}
}

func configure(raw []byte) error {
	var req lifecycleRequest
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			return err
		}
	}
	cfg, err := decodeConfigYAML(req.ConfigYAML)
	if err != nil {
		return err
	}
	storeConfig(cfg)
	maybeLoadPersist(cfg)
	logInfo("configured strategy=%s providers=%v persist=%v", cfg.Strategy, cfg.Providers, cfg.PersistState)
	return nil
}

func onShutdown() {
	forcePersist(loadConfig())
}

func pluginRegistration() registration {
	return registration{
		SchemaVersion: pluginabi.SchemaVersion,
		Metadata: pluginapi.Metadata{
			Name:             "xai-smart-router",
			Version:          pluginVersion,
			Author:           "ZC-eto",
			GitHubRepository: "https://github.com/ZC-eto/cpa-plugin-xai-smart-router",
			ConfigFields: []pluginapi.ConfigField{
				{Name: "strategy", Type: pluginapi.ConfigFieldTypeEnum, EnumValues: []string{strategySpread, strategyStickyOnly, strategyFillFirstLegacy}, Description: "xAI-only scheduling strategy"},
				{Name: "session_sticky", Type: pluginapi.ConfigFieldTypeBoolean, Description: "Keep one xAI auth per session; false spreads every request"},
				{Name: "session_ttl_seconds", Type: pluginapi.ConfigFieldTypeInteger, Description: "Session→auth binding TTL seconds"},
				{Name: "session_key_include_model", Type: pluginapi.ConfigFieldTypeBoolean, Description: "Include model in session cache key"},
				{Name: "ban_quota_seconds", Type: pluginapi.ConfigFieldTypeInteger, Description: "Account-wide free-usage ban; minimum 86400 seconds"},
				{Name: "ban_rps_seconds", Type: pluginapi.ConfigFieldTypeInteger, Description: "Soft-ban seconds for RPS 429"},
				{Name: "ban_auth_dead_seconds", Type: pluginapi.ConfigFieldTypeInteger, Description: "Soft-ban seconds for 401/403"},
				{Name: "ban_other_seconds", Type: pluginapi.ConfigFieldTypeInteger, Description: "Soft-ban seconds for other failures (0=off)"},
				{Name: "ban_on_success_clear_rps", Type: pluginapi.ConfigFieldTypeBoolean, Description: "Clear RPS ban on success; false is safer under concurrency"},
				{Name: "prefer_never_used", Type: pluginapi.ConfigFieldTypeBoolean, Description: "Prefer never-used auths for new sessions"},
				{Name: "skip_non_ready", Type: pluginapi.ConfigFieldTypeBoolean, Description: "Skip non-ready host statuses"},
				{Name: "recent_fail_avoid_seconds", Type: pluginapi.ConfigFieldTypeInteger, Description: "Avoid auths that failed within N seconds"},
				{Name: "persist_state", Type: pluginapi.ConfigFieldTypeBoolean, Description: "Persist ban/stats to disk"},
				{Name: "state_path", Type: pluginapi.ConfigFieldTypeString, Description: "State file path when persist_state=true"},
				{Name: "log_picks", Type: pluginapi.ConfigFieldTypeBoolean, Description: "Log every scheduler pick"},
			},
		},
		Capabilities: registrationCapability{
			Scheduler:   true,
			UsagePlugin: true,
		},
	}
}

func handlePick(raw []byte) ([]byte, error) {
	var req pluginapi.SchedulerPickRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	resp, err := pickAuth(req)
	if err != nil {
		return nil, err
	}
	return okEnvelope(resp)
}

func handleUsageMethod(raw []byte) ([]byte, error) {
	// Prefer wire struct (explicit json tags). Fall back to host type.
	var wire wireUsageRecord
	if err := json.Unmarshal(raw, &wire); err == nil && (wire.AuthID != "" || wire.AuthIndex != "" || wire.Provider != "" || wire.Failed || wire.Model != "") {
		handleUsageRaw(wire)
		return okEnvelope(map[string]any{})
	}
	var rec pluginapi.UsageRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		logWarn("usage.handle decode failed: %v", err)
		return okEnvelope(map[string]any{})
	}
	handleUsage(rec)
	return okEnvelope(map[string]any{})
}

func okEnvelope(v any) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return json.Marshal(envelope{OK: true, Result: raw})
}

func errorEnvelope(code, message string) []byte {
	raw, _ := json.Marshal(envelope{OK: false, Error: &envelopeError{Code: code, Message: message}})
	return raw
}

func init() {
	storeConfig(defaultConfig())
}
