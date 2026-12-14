// Package settings applies persisted settings to process-local runtime
// configuration, keeping precedence and bounds identical across writing and
// game modes.
package settings

import (
	"strings"

	"denova/config"
)

// RefreshProject reloads the user and project layers for one immutable runtime snapshot.
func RefreshProject(runtimeCfg config.Config, workspace, stateRoot string) (config.Config, error) {
	workspace, stateRoot = strings.TrimSpace(workspace), strings.TrimSpace(stateRoot)
	layered, err := config.LoadLayeredWithStartupConfigAt(runtimeCfg.DataDir(), workspace, config.ProjectConfigPath(stateRoot))
	if err != nil {
		return config.Config{}, err
	}
	ApplyLayered(&runtimeCfg, layered)
	runtimeCfg.Workspace, runtimeCfg.ProjectStoreDir = workspace, stateRoot
	return runtimeCfg, nil
}

// ApplyLayered applies user and workspace layers followed by canonical effective settings.
func ApplyLayered(cfg *config.Config, layered config.LayeredSettings) {
	config.ApplyLayered(cfg, layered)
}

// ApplyLayer merges one persisted layer while preserving environment-variable precedence.
func ApplyLayer(cfg *config.Config, settings config.Settings) {
	config.ApplyLayer(cfg, settings)
}

// ApplyLocale accepts only the product's supported request locales.
func ApplyLocale(cfg *config.Config, locale string) {
	if cfg != nil && (locale == "zh-CN" || locale == "en-US") {
		cfg.Language = locale
	}
}
