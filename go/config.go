package main

import (
	"strings"
	"sync/atomic"

	"gopkg.in/yaml.v3"
)

const (
	xaiProvider             = "xai"
	minimumQuotaBanSeconds  = 24 * 60 * 60
	strategySpread          = "spread"
	strategyStickyOnly      = "sticky_only"
	strategyFillFirstLegacy = "fill_first_legacy"
)

// pluginConfig is loaded from plugins.configs.xai-smart-router YAML.
type pluginConfig struct {
	Providers              []string `yaml:"providers"`
	Strategy               string   `yaml:"strategy"`
	SessionSticky          bool     `yaml:"session_sticky"`
	SessionTTLSeconds      int      `yaml:"session_ttl_seconds"`
	SessionKeyIncludeModel bool     `yaml:"session_key_include_model"`
	BanQuotaSeconds        int      `yaml:"ban_quota_seconds"`
	BanRPSSeconds          int      `yaml:"ban_rps_seconds"`
	BanAuthDeadSeconds     int      `yaml:"ban_auth_dead_seconds"`
	BanOtherSeconds        int      `yaml:"ban_other_seconds"`
	BanOnSuccessClearRPS   bool     `yaml:"ban_on_success_clear_rps"`
	PreferNeverUsed        bool     `yaml:"prefer_never_used"`
	SkipNonReady           bool     `yaml:"skip_non_ready"`
	RecentFailAvoidSeconds int      `yaml:"recent_fail_avoid_seconds"`
	PersistState           bool     `yaml:"persist_state"`
	StatePath              string   `yaml:"state_path"`
	LogPicks               bool     `yaml:"log_picks"`
	// Providers is retained for backward-compatible YAML decoding. The plugin is
	// intentionally hard-scoped to xai and normalizeConfig always resets it.
	providersAll bool
	providerSet  map[string]struct{}
}

var currentConfig atomic.Value // stores pluginConfig

func defaultConfig() pluginConfig {
	cfg := pluginConfig{
		Providers:              []string{xaiProvider},
		Strategy:               strategySpread,
		SessionSticky:          false,
		SessionTTLSeconds:      3600,
		SessionKeyIncludeModel: true,
		BanQuotaSeconds:        minimumQuotaBanSeconds,
		BanRPSSeconds:          300,
		BanAuthDeadSeconds:     86400,
		BanOtherSeconds:        0,
		BanOnSuccessClearRPS:   false,
		PreferNeverUsed:        false,
		SkipNonReady:           true,
		RecentFailAvoidSeconds: 300,
		PersistState:           true,
		StatePath:              "plugins/xai-smart-router/state.json",
		LogPicks:               false,
	}
	return normalizeConfig(cfg)
}

func normalizeConfig(cfg pluginConfig) pluginConfig {
	cfg.Strategy = strings.ToLower(strings.TrimSpace(cfg.Strategy))
	switch cfg.Strategy {
	case strategySpread, strategyStickyOnly, strategyFillFirstLegacy:
	default:
		cfg.Strategy = strategySpread
	}
	if cfg.SessionTTLSeconds <= 0 {
		cfg.SessionTTLSeconds = 3600
	}
	// Free-tier exhaustion is a rolling 24-hour window. Do not allow a stale or
	// accidental config value to shorten the account-wide protection window.
	if cfg.BanQuotaSeconds < minimumQuotaBanSeconds {
		cfg.BanQuotaSeconds = minimumQuotaBanSeconds
	}
	if cfg.BanRPSSeconds < 0 {
		cfg.BanRPSSeconds = 0
	}
	if cfg.BanAuthDeadSeconds < 0 {
		cfg.BanAuthDeadSeconds = 0
	}
	if cfg.BanOtherSeconds < 0 {
		cfg.BanOtherSeconds = 0
	}
	if cfg.RecentFailAvoidSeconds < 0 {
		cfg.RecentFailAvoidSeconds = 0
	}
	if strings.TrimSpace(cfg.StatePath) == "" {
		cfg.StatePath = "plugins/xai-smart-router/state.json"
	}

	// This plugin must never influence non-xAI providers. Keep accepting the
	// legacy providers key, but ignore its value and hard-lock the runtime scope.
	cfg.Providers = []string{xaiProvider}
	cfg.providersAll = false
	cfg.providerSet = map[string]struct{}{xaiProvider: {}}
	return cfg
}

func decodeConfigYAML(raw []byte) (pluginConfig, error) {
	cfg := defaultConfig()
	if len(raw) == 0 {
		return cfg, nil
	}
	// Start from defaults then overlay YAML so omitted fields keep defaults.
	var overlay pluginConfig
	if err := yaml.Unmarshal(raw, &overlay); err != nil {
		return pluginConfig{}, err
	}
	// Re-unmarshal into a map to detect which keys were present is heavy;
	// instead merge non-zero / pointer-less fields carefully.
	merged := defaultConfig()
	var rawMap map[string]any
	_ = yaml.Unmarshal(raw, &rawMap)

	if _, ok := rawMap["providers"]; ok {
		merged.Providers = overlay.Providers
		if merged.Providers == nil {
			merged.Providers = []string{}
		}
	}
	if _, ok := rawMap["strategy"]; ok && strings.TrimSpace(overlay.Strategy) != "" {
		merged.Strategy = overlay.Strategy
	}
	if _, ok := rawMap["session_sticky"]; ok {
		merged.SessionSticky = overlay.SessionSticky
	}
	if _, ok := rawMap["session_ttl_seconds"]; ok {
		merged.SessionTTLSeconds = overlay.SessionTTLSeconds
	}
	if _, ok := rawMap["session_key_include_model"]; ok {
		merged.SessionKeyIncludeModel = overlay.SessionKeyIncludeModel
	}
	if _, ok := rawMap["ban_quota_seconds"]; ok {
		merged.BanQuotaSeconds = overlay.BanQuotaSeconds
	}
	if _, ok := rawMap["ban_rps_seconds"]; ok {
		merged.BanRPSSeconds = overlay.BanRPSSeconds
	}
	if _, ok := rawMap["ban_auth_dead_seconds"]; ok {
		merged.BanAuthDeadSeconds = overlay.BanAuthDeadSeconds
	}
	if _, ok := rawMap["ban_other_seconds"]; ok {
		merged.BanOtherSeconds = overlay.BanOtherSeconds
	}
	if _, ok := rawMap["ban_on_success_clear_rps"]; ok {
		merged.BanOnSuccessClearRPS = overlay.BanOnSuccessClearRPS
	}
	if _, ok := rawMap["prefer_never_used"]; ok {
		merged.PreferNeverUsed = overlay.PreferNeverUsed
	}
	if _, ok := rawMap["skip_non_ready"]; ok {
		merged.SkipNonReady = overlay.SkipNonReady
	}
	if _, ok := rawMap["recent_fail_avoid_seconds"]; ok {
		merged.RecentFailAvoidSeconds = overlay.RecentFailAvoidSeconds
	}
	if _, ok := rawMap["persist_state"]; ok {
		merged.PersistState = overlay.PersistState
	}
	if _, ok := rawMap["state_path"]; ok && strings.TrimSpace(overlay.StatePath) != "" {
		merged.StatePath = overlay.StatePath
	}
	if _, ok := rawMap["log_picks"]; ok {
		merged.LogPicks = overlay.LogPicks
	}
	return normalizeConfig(merged), nil
}

func loadConfig() pluginConfig {
	raw := currentConfig.Load()
	if cfg, ok := raw.(pluginConfig); ok {
		return cfg
	}
	return defaultConfig()
}

func storeConfig(cfg pluginConfig) {
	currentConfig.Store(normalizeConfig(cfg))
}

func (c pluginConfig) providerAllowed(provider string) bool {
	return strings.EqualFold(strings.TrimSpace(provider), xaiProvider)
}
