package main

import (
	"strings"
	"sync/atomic"

	"gopkg.in/yaml.v3"
)

const (
	strategySpread          = "spread"
	strategyStickyOnly      = "sticky_only"
	strategyFillFirstLegacy = "fill_first_legacy"
)

// pluginConfig is loaded from plugins.configs.xai-smart-router YAML.
type pluginConfig struct {
	Providers               []string `yaml:"providers"`
	Strategy                string   `yaml:"strategy"`
	SessionTTLSeconds       int      `yaml:"session_ttl_seconds"`
	SessionKeyIncludeModel  bool     `yaml:"session_key_include_model"`
	BanQuotaSeconds         int      `yaml:"ban_quota_seconds"`
	BanRPSSeconds           int      `yaml:"ban_rps_seconds"`
	BanAuthDeadSeconds      int      `yaml:"ban_auth_dead_seconds"`
	BanOtherSeconds         int      `yaml:"ban_other_seconds"`
	BanOnSuccessClearRPS    bool     `yaml:"ban_on_success_clear_rps"`
	PreferNeverUsed         bool     `yaml:"prefer_never_used"`
	SkipNonReady            bool     `yaml:"skip_non_ready"`
	RecentFailAvoidSeconds  int      `yaml:"recent_fail_avoid_seconds"`
	PersistState            bool     `yaml:"persist_state"`
	StatePath               string   `yaml:"state_path"`
	LogPicks                bool     `yaml:"log_picks"`
	// providersAll is true when config explicitly wants all providers (empty list after normalize).
	providersAll bool
	providerSet  map[string]struct{}
}

var currentConfig atomic.Value // stores pluginConfig

func defaultConfig() pluginConfig {
	cfg := pluginConfig{
		Providers:              []string{"xai"},
		Strategy:               strategySpread,
		SessionTTLSeconds:      3600,
		SessionKeyIncludeModel: true,
		BanQuotaSeconds:        28800,
		BanRPSSeconds:          300,
		BanAuthDeadSeconds:     86400,
		BanOtherSeconds:        0,
		BanOnSuccessClearRPS:   true,
		PreferNeverUsed:        true,
		SkipNonReady:           true,
		RecentFailAvoidSeconds: 45,
		PersistState:           false,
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
	if cfg.BanQuotaSeconds < 0 {
		cfg.BanQuotaSeconds = 0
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

	// providers:
	//   - omitted / default path: ["xai"]
	//   - explicit empty list []: all providers
	//   - non-empty: filter
	cfg.providerSet = make(map[string]struct{})
	if cfg.Providers == nil {
		cfg.Providers = []string{"xai"}
	}
	if len(cfg.Providers) == 0 {
		cfg.providersAll = true
	} else {
		cfg.providersAll = false
		for _, p := range cfg.Providers {
			p = strings.ToLower(strings.TrimSpace(p))
			if p == "" {
				continue
			}
			cfg.providerSet[p] = struct{}{}
		}
		if len(cfg.providerSet) == 0 {
			cfg.providersAll = true
		}
	}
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
	if c.providersAll {
		return true
	}
	provider = strings.ToLower(strings.TrimSpace(provider))
	_, ok := c.providerSet[provider]
	return ok
}
