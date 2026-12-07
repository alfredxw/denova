// Package scripttools assembles Denova's immediate Script Tool definitions.
// JavaScript execution itself remains in the reusable agent module.
package scripttools

import (
	"fmt"
	"time"

	"denova/config"
	"denova/internal/agents/toolresult"

	agenttool "github.com/alfredxw/denova/agent/tool"
	publictools "github.com/alfredxw/denova/agent/tool/builtin"
	agentscript "github.com/alfredxw/denova/agent/tool/script"
)

// Immediate constructs the model-visible script entry point.
func Immediate(cfg *config.Config) (agenttool.ToolDefinition, error) {
	scriptConfig, err := engineConfig(cfg)
	if err != nil {
		return agenttool.ToolDefinition{}, err
	}
	definition, err := publictools.Script(scriptConfig)
	if err != nil {
		return agenttool.ToolDefinition{}, fmt.Errorf("build immediate script tool: %w", err)
	}
	return definition, nil
}

func engineConfig(cfg *config.Config) (publictools.ScriptConfig, error) {
	maxOutputBytes := config.DefaultAgentToolResultLimitKB * 1024
	var timeout time.Duration
	if cfg != nil {
		maxOutputBytes = toolresult.LimitBytes(cfg)
		if cfg.AgentScriptTimeoutSeconds > 0 {
			timeout = time.Duration(cfg.AgentScriptTimeoutSeconds) * time.Second
		}
	}
	engine, err := agentscript.NewEngine(agentscript.Config{
		MaxOutputBytes: maxOutputBytes,
	})
	if err != nil {
		return publictools.ScriptConfig{}, err
	}
	return publictools.ScriptConfig{Engine: engine, MaxResultBytes: maxOutputBytes, Timeout: timeout}, nil
}
