// Package scripttools assembles Denova's immediate Script Tool definition.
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

func Immediate(cfg *config.Config) (agenttool.ToolDefinition, error) {
	maxOutputBytes := toolresult.LimitBytes(cfg)
	var timeout time.Duration
	if cfg != nil && cfg.AgentScriptTimeoutSeconds > 0 {
		timeout = time.Duration(cfg.AgentScriptTimeoutSeconds) * time.Second
	}
	engine, err := agentscript.NewEngine(agentscript.Config{MaxOutputBytes: maxOutputBytes})
	if err != nil {
		return agenttool.ToolDefinition{}, err
	}
	def, err := publictools.Script(publictools.ScriptConfig{Engine: engine, MaxResultBytes: maxOutputBytes, Timeout: timeout})
	if err != nil {
		return agenttool.ToolDefinition{}, fmt.Errorf("build immediate script tool: %w", err)
	}
	return def, nil
}
