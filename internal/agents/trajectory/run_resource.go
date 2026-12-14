package trajectory

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	agentrun "denova/internal/agents/run"

	agenttools "github.com/alfredxw/denova/agent/tool/builtin"
)

const runResourceSchema = "denova.trajectory.run.v2"

type runResourceManifest struct {
	Schema      string                   `json:"schema"`
	Type        string                   `json:"type"`
	Project     Source                   `json:"project"`
	Summary     agentrun.RunTraceSummary `json:"summary"`
	RecordCount int                      `json:"record_count"`
}

type llmInputProjectionState struct {
	CallID, InputHash, MessagesHash, SystemHash, ToolsHash string
	Messages                                               []json.RawMessage
	Ready                                                  bool
}

type llmInputComponentState struct {
	State  string `json:"state"`
	Count  int    `json:"count"`
	SHA256 string `json:"sha256"`
}

type llmInputProjection struct {
	Schema             string                 `json:"schema"`
	Mode               string                 `json:"mode"`
	CallID             string                 `json:"call_id,omitempty"`
	BaseCallID         string                 `json:"base_call_id,omitempty"`
	BaseInputSHA256    string                 `json:"base_input_sha256,omitempty"`
	BaseMessagesSHA256 string                 `json:"base_messages_sha256,omitempty"`
	BaseMessageCount   int                    `json:"base_message_count,omitempty"`
	MessageCount       int                    `json:"message_count"`
	MessagesSHA256     string                 `json:"messages_sha256"`
	Messages           []any                  `json:"messages,omitempty"`
	AddedMessages      []any                  `json:"added_messages,omitempty"`
	System             llmInputComponentState `json:"system"`
	Tools              llmInputComponentState `json:"tools_state"`
	ToolDefinitions    []any                  `json:"tools,omitempty"`
	InputSHA256        string                 `json:"input_sha256"`
	ResetReasons       []string               `json:"reset_reasons,omitempty"`
	Metadata           map[string]any         `json:"metadata"`
}

func (catalog Catalog) readRunResource(ctx context.Context, resource string, source Source, runID string, input readInput, limit int) (agenttools.ReadResult, error) {
	offset := max(1, input.Offset)
	selectedRecords := make([]string, 0, limit)
	var state llmInputProjectionState
	summary, recordCount, err := agentrun.ScanRunTrace(
		agentrun.TraceLocation{Workspace: source.Workspace, StateRoot: source.StateRoot},
		runID,
		func(index int, record agentrun.RunTraceRecord) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if record.Data != nil {
				redacted, ok := redactTrajectoryValue(record.Data, source).(map[string]any)
				if !ok {
					return errors.New("redacted run trace data is not an object")
				}
				record.Data = redacted
			}
			if err := projectLLMInput(&record, &state); err != nil {
				return err
			}
			if lineNo := index + 2; lineNo < offset || lineNo >= offset+limit {
				return nil
			}
			line, err := marshalJSONLine(record)
			if err != nil {
				return err
			}
			selectedRecords = append(selectedRecords, line)
			return nil
		},
	)
	if err != nil {
		return agenttools.ReadResult{}, err
	}
	summary.Path = ""
	lines := make([]string, 0, min(limit, recordCount+1))
	if offset == 1 {
		line, err := marshalRedactedJSONLine(runResourceManifest{
			Schema: runResourceSchema, Type: "run_summary", Project: source, Summary: summary, RecordCount: recordCount,
		}, source)
		if err != nil {
			return agenttools.ReadResult{}, err
		}
		lines = append(lines, line)
	}
	lines = append(lines, selectedRecords...)
	return trajectoryLineResult(resource, "trajectory_run", input, lines, recordCount+1)
}

func projectLLMInput(record *agentrun.RunTraceRecord, state *llmInputProjectionState) error {
	if record == nil || state == nil || record.Type != "llm_input" {
		return nil
	}
	content, ok := record.Data["content"].(map[string]any)
	messages, okMsg := content["messages"].([]any)
	tools, okTools := content["tools"].([]any)
	if !ok || !okMsg || !okTools {
		*state = llmInputProjectionState{}
		return nil
	}
	messageItems := make([]json.RawMessage, len(messages))
	var systemMessages []any
	for i, msg := range messages {
		raw, err := json.Marshal(msg)
		if err != nil {
			return fmt.Errorf("canonicalize llm_input messages: %w", err)
		}
		messageItems[i] = raw
		if m, ok := msg.(map[string]any); ok && (m["role"] == "system" || m["role"] == "developer") {
			systemMessages = append(systemMessages, msg)
		}
	}
	if systemMessages == nil {
		systemMessages = []any{}
	}
	inputHash, err := hashJSON(content)
	if err != nil {
		return fmt.Errorf("hash llm_input content: %w", err)
	}
	messagesHash, err := hashJSON(messages)
	if err != nil {
		return fmt.Errorf("hash llm_input messages: %w", err)
	}
	systemHash, err := hashJSON(systemMessages)
	if err != nil {
		return fmt.Errorf("hash llm_input system messages: %w", err)
	}
	toolsHash, err := hashJSON(tools)
	if err != nil {
		return fmt.Errorf("hash llm_input tools: %w", err)
	}

	callID, _ := record.Data["call_id"].(string)
	callID = strings.TrimSpace(callID)
	metadata := make(map[string]any, len(content))
	for k, v := range content {
		if k != "messages" && k != "tools" {
			metadata[k] = v
		}
	}
	proj := llmInputProjection{
		Schema: "denova.trajectory.llm_input.v1", Mode: "snapshot", CallID: callID,
		MessageCount: len(messages), MessagesSHA256: messagesHash,
		System: llmInputComponentState{State: "included", Count: len(systemMessages), SHA256: systemHash},
		Tools:  llmInputComponentState{State: "included", Count: len(tools), SHA256: toolsHash},
		InputSHA256: inputHash, Metadata: metadata,
	}
	appendOnlyMsgs := hasMessagePrefix(state.Messages, messageItems)
	if state.Ready && state.SystemHash == systemHash && state.ToolsHash == toolsHash && appendOnlyMsgs {
		proj.Mode, proj.BaseCallID, proj.BaseInputSHA256, proj.BaseMessagesSHA256 = "append", state.CallID, state.InputHash, state.MessagesHash
		proj.BaseMessageCount, proj.AddedMessages = len(state.Messages), messages[len(state.Messages):]
		proj.System.State, proj.Tools.State = "unchanged", "unchanged"
	} else {
		proj.Messages, proj.ToolDefinitions = messages, tools
		if state.Ready {
			proj.Mode = "reset"
			if state.SystemHash != systemHash {
				proj.ResetReasons = append(proj.ResetReasons, "system_changed")
			}
			if state.ToolsHash != toolsHash {
				proj.ResetReasons = append(proj.ResetReasons, "tools_changed")
			}
			if !appendOnlyMsgs {
				proj.ResetReasons = append(proj.ResetReasons, "messages_not_append_only")
			}
		}
	}
	record.Data["content"] = proj
	*state = llmInputProjectionState{callID, inputHash, messagesHash, systemHash, toolsHash, messageItems, true}
	return nil
}

func hasMessagePrefix(prev, curr []json.RawMessage) bool {
	if len(prev) > len(curr) {
		return false
	}
	for i := range prev {
		if !bytes.Equal(prev[i], curr[i]) {
			return false
		}
	}
	return true
}

func hashJSON(value any) (string, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:]), nil
}
