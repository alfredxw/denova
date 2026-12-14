package antigravity

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// ErrUnsafeCustomization means ambient hooks or OS sandbox isolation cannot be verified.
var ErrUnsafeCustomization = errors.New("Antigravity runtime isolation cannot be verified")

var verifyOSSandbox = detectOSSandbox

const (
	minWindows24H2Build     uint64 = 26100
	minWindows24H2AugustUBR uint64 = 9168
	minWindows26H2Build     uint64 = 26300
)

func validateWindowsSandboxBuild(build, ubr uint64) error {
	if build >= minWindows26H2Build || (build >= minWindows24H2Build && ubr >= minWindows24H2AugustUBR) {
		return nil
	}
	return fmt.Errorf("Windows build %d.%d does not support Antigravity AppContainer terminal sandbox (requires 26100.9168 or later)", build, ubr)
}

func checkIsolation(dir string) error {
	if err := checkAmbientHooksInDir(dir); err != nil {
		if errors.Is(err, ErrUnsafeCustomization) {
			return err
		}
		return fmt.Errorf("%w: %w", ErrUnsafeCustomization, err)
	}
	if err := verifyOSSandbox(); err != nil {
		return fmt.Errorf("%w: %w", ErrUnsafeCustomization, err)
	}
	return nil
}

func checkAmbientHooksInDir(dir string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	type source struct {
		path     string
		settings bool
	}
	sources := []source{
		{filepath.Join(home, ".gemini", "config", "hooks.json"), false},
		{filepath.Join(home, ".gemini", "antigravity-cli", "settings.json"), true},
	}
	if dir != "" {
		sources = append(sources, source{filepath.Join(dir, ".agents", "hooks.json"), false})
	}
	for _, s := range sources {
		body, err := os.ReadFile(s.path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("inspect Antigravity hook configuration: %w", err)
		}
		var hooks map[string]json.RawMessage
		if err := json.Unmarshal(body, &hooks); err != nil {
			return fmt.Errorf("inspect Antigravity hook configuration: %w", err)
		}
		if s.settings {
			raw := hooks["hooks"]
			if len(raw) == 0 {
				continue
			}
			hooks = nil
			if err := json.Unmarshal(raw, &hooks); err != nil {
				return fmt.Errorf("inspect Antigravity settings hooks: %w", err)
			}
		}
		for _, raw := range hooks {
			var def struct {
				Enabled *bool `json:"enabled"`
			}
			if err := json.Unmarshal(raw, &def); err != nil {
				return fmt.Errorf("inspect Antigravity hook definition: %w", err)
			}
			if def.Enabled == nil || *def.Enabled {
				return fmt.Errorf("%w: active hooks in %s", ErrUnsafeCustomization, s.path)
			}
		}
	}
	return nil
}
