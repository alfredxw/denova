package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strings"

	"denova/config"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/runtime/external"
	"denova/internal/hostruntime"

	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentmodel "github.com/alfredxw/denova/agent/model"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

const MinimumVersion = "2.1.314"

var ErrVersionUnsupported = errors.New("unsupported Claude Code version")

type ProcessOptions struct {
	Launch hostruntime.ClaudeLaunch
	API    *config.ResolvedModelSettings
}

type Client struct {
	*external.CLIClient
	apiModel string
}

func Connect(ctx context.Context, options ProcessOptions) (*Client, error) {
	env, apiModel := hostruntime.WithSystemProxy(ctx, os.Environ()), ""
	if options.API != nil {
		env, apiModel = apiEnvironment(env, *options.API), options.API.Model
	}
	cli, _, err := external.ConnectCLI(ctx, options.Launch.Executable, options.Launch.Args, env, "Claude Code",
		func(s string) (string, bool) {
			if f := strings.Fields(s); len(f) > 0 {
				return f[0], true
			}
			return "", false
		}, MinimumVersion, ErrVersionUnsupported)
	if err != nil {
		return nil, err
	}
	slog.InfoContext(ctx, "[external-runtime] detected Claude Code", "version", cli.VersionStr)
	return &Client{CLIClient: cli, apiModel: apiModel}, nil
}

func (c *Client) InputEstimator(input external.Input) agentmodel.InputEstimator {
	explicit := ""
	if input.Selection.Claude != nil {
		explicit = input.Selection.Claude.Model
	}
	return external.ModelInputEstimator(external.ResolveRuntimeModelName(explicit, input.Selection.ModelProfileID(), c.apiModel))
}

func (c *Client) Check(ctx context.Context) (state external.ConnectionState, err error) {
	state = external.ConnectionState{Status: "unavailable", ReasonKey: "agentRuntime.connectionFailed"}
	defer func() {
		if s, setErr := c.SetState(state, "Claude connection is closed"); setErr != nil {
			state, err = s, setErr
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, external.InfrastructureTimeout)
	defer cancel()
	if c.apiModel != "" {
		return external.ConnectionState{Status: "ready"}, nil
	}
	body, probeErr := c.Command(ctx, "auth", "status").Output()
	auth, decodeErr := external.DecodeJSON[struct {
		LoggedIn bool `json:"loggedIn"`
	}](body)
	if decodeErr != nil {
		return state, fmt.Errorf("read Claude authentication status: %w", errors.Join(probeErr, decodeErr))
	}
	if !auth.LoggedIn {
		return external.ConnectionState{Status: "auth_required"}, nil
	}
	if probeErr != nil {
		return state, probeErr
	}
	return external.ConnectionState{Status: "ready"}, nil
}

func (c *Client) Models(ctx context.Context) (external.Models, error) {
	ctx, cancel := context.WithTimeout(ctx, external.InfrastructureTimeout)
	defer cancel()
	dir, err := os.MkdirTemp("", "denova-claude-models-")
	if err != nil {
		return external.Models{}, err
	}
	defer os.RemoveAll(dir)
	cmd := c.Command(ctx, append(streamArguments(""), "--mcp-config", `{"mcpServers":{}}`, "--no-session-persistence")...)
	cmd.Dir, cmd.Env = dir, runEnvironment(cmd.Env)
	input, err := cmd.StdinPipe()
	if err != nil {
		return external.Models{}, err
	}
	defer input.Close()
	output, err := cmd.StdoutPipe()
	if err != nil {
		return external.Models{}, err
	}
	defer output.Close()
	if err := cmd.Start(); err != nil {
		return external.Models{}, err
	}
	defer func() { cancel(); _ = cmd.Wait() }()
	if err := json.NewEncoder(input).Encode(map[string]any{
		"type": "control_request", "request_id": "models", "request": map[string]any{"subtype": "initialize", "hooks": map[string]any{}},
	}); err != nil {
		return external.Models{}, err
	}
	var models external.Models
	found := false
	err = external.ScanNDJSON(output, 4<<20, func(line []byte) error {
		frame, err := external.DecodeJSON[struct {
			Type     string `json:"type"`
			Response struct {
				RequestID string          `json:"request_id"`
				Subtype   string          `json:"subtype"`
				Response  json.RawMessage `json:"response"`
			} `json:"response"`
		}](line)
		if err != nil || frame.Type != "control_response" || frame.Response.RequestID != "models" {
			return err
		}
		if frame.Response.Subtype != "success" {
			return errors.New("Claude model discovery was rejected")
		}
		if models, err = decodeModels(frame.Response.Response); err != nil {
			return err
		}
		found = true
		return external.ErrStopScan
	})
	if err != nil {
		return external.Models{}, err
	}
	if !found {
		return external.Models{}, fmt.Errorf("Claude omitted its model catalog: %w", errors.Join(ctx.Err(), errors.New("initialization did not complete")))
	}
	return models, nil
}

func decodeModels(raw json.RawMessage) (external.Models, error) {
	init, err := external.DecodeJSON[struct {
		Models []struct {
			Value         string   `json:"value"`
			DisplayName   string   `json:"displayName"`
			Efforts       []string `json:"supportedEffortLevels"`
			DefaultEffort string   `json:"defaultEffort"`
		} `json:"models"`
	}](raw)
	if err != nil {
		return external.Models{}, err
	}
	result := external.Models{Items: []external.Model{}}
	for _, m := range init.Models {
		if m.Value == "" || m.DisplayName == "" {
			return external.Models{}, errors.New("Claude returned an invalid model identity")
		}
		result.Items = append(result.Items, external.Model{ID: m.Value, DisplayName: m.DisplayName, Efforts: append([]string{}, m.Efforts...), DefaultEffort: m.DefaultEffort})
	}
	if len(result.Items) == 0 {
		return result, errors.New("Claude returned an empty model catalog")
	}
	result.DefaultID = result.Items[0].ID
	return result, nil
}

func apiEnvironment(base []string, model config.ResolvedModelSettings) []string {
	set := map[string]string{"ANTHROPIC_BASE_URL": strings.TrimSuffix(model.BaseURL, "/v1"), "ANTHROPIC_MODEL": model.Model}
	for _, family := range []string{"OPUS", "SONNET", "HAIKU", "FABLE"} {
		set["ANTHROPIC_DEFAULT_"+family+"_MODEL"] = model.Model
	}
	if model.APIKey != "" {
		set["ANTHROPIC_API_KEY"] = model.APIKey
	} else {
		set["ANTHROPIC_AUTH_TOKEN"] = "denova-local"
	}
	if len(model.Headers) > 0 {
		headers := make([]string, 0, len(model.Headers))
		for _, name := range slices.Sorted(maps.Keys(model.Headers)) {
			headers = append(headers, name+": "+model.Headers[name])
		}
		set["ANTHROPIC_CUSTOM_HEADERS"] = strings.Join(headers, "\n")
	}
	return external.FilterEnv(base, func(u string) bool {
		return strings.HasPrefix(u, "ANTHROPIC_") || strings.HasPrefix(u, "CLAUDE_CODE_USE_") ||
			strings.HasPrefix(u, "CLAUDE_CODE_SKIP_") || strings.HasPrefix(u, "CLAUDE_CODE_OAUTH_") ||
			u == "CLAUDE_CODE_API_KEY_HELPER_TTL_MS" || u == "CLAUDE_CODE_SUBAGENT_MODEL"
	}, set)
}

type contentBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	IsError   bool            `json:"is_error"`
	Content   json.RawMessage `json:"content"`
}

type streamMessage struct {
	ID      string        `json:"id"`
	Content contentBlocks `json:"content"`
}

type contentBlocks []contentBlock

func (blocks *contentBlocks) UnmarshalJSON(data []byte) error {
	if len(data) > 0 && data[0] == '"' {
		text, err := external.DecodeJSON[string](data)
		if err != nil {
			return err
		}
		*blocks = []contentBlock{{Type: "text", Text: text}}
		return nil
	}
	type plain contentBlocks
	return json.Unmarshal(data, (*plain)(blocks))
}

type streamFrame struct {
	RequestID string          `json:"request_id"`
	Request   json.RawMessage `json:"request"`
	Response  struct {
		RequestID string `json:"request_id"`
		Subtype   string `json:"subtype"`
		Error     string `json:"error"`
	} `json:"response"`
	SessionID     string          `json:"session_id"`
	UUID          string          `json:"uuid"`
	Tools         []string        `json:"tools"`
	Type          string          `json:"type"`
	Subtype       string          `json:"subtype"`
	Parent        string          `json:"parent_tool_use_id"`
	IsMeta        bool            `json:"is_meta"`
	IsReplay      bool            `json:"isReplay"`
	InputUUID     string          `json:"user_message_uuid"`
	InputUUIDs    []string        `json:"user_message_uuids"`
	ToolUseResult json.RawMessage `json:"tool_use_result"`
	Message       streamMessage   `json:"message"`
	Event         json.RawMessage `json:"event"`
	Result        string          `json:"result"`
	IsError       bool            `json:"is_error"`
	Usage         *struct {
		Input      int `json:"input_tokens"`
		Output     int `json:"output_tokens"`
		CacheRead  int `json:"cache_read_input_tokens"`
		CacheWrite int `json:"cache_creation_input_tokens"`
	} `json:"usage"`
}

type streamOutput struct {
	sessionID, current            string
	manualCompaction, initialized bool
	terminal, planObserved        bool
	ambientMCP                    bool
	replyStart                    int
	stream                        external.SegmentStream
	tools, seenWrappers, toolIDs  map[string]bool
	wrapperOffsets                map[string]int
	usage                         *agentschema.TokenUsage
	plan                          []agentevent.TodoItem
	planCalls                     map[string]contentBlock
	native                        *external.NativeObserver
}

func (s *streamOutput) feed(line []byte, host external.Host) error {
	f, err := external.DecodeJSON[streamFrame](line)
	if err != nil {
		return fmt.Errorf("decode Claude stream: %w", err)
	}
	return s.feedFrame(f, host)
}

func (s *streamOutput) observeNative(f streamFrame) error {
	if s.native == nil || f.IsReplay || f.IsMeta {
		return nil
	}
	for _, block := range f.Message.Content {
		if block.Type == "tool_use" && !strings.HasPrefix(block.Name, "mcp__denova__") && !slices.Contains([]string{"TaskCreate", "TaskGet", "TaskList", "TaskUpdate", "AskUserQuestion"}, block.Name) {
			if err := s.native.Start(block.ID, block.Name, block.Input); err != nil {
				return err
			}
		}
		if block.Type == "tool_result" {
			if err := s.native.Finish(block.ToolUseID, external.NativeResultText(block.Content), !block.IsError); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *streamOutput) feedFrame(f streamFrame, host external.Host) error {
	if err := s.observeNative(f); err != nil {
		return err
	}
	if f.Parent != "" {
		return nil
	}
	if f.SessionID != "" {
		s.sessionID = f.SessionID
	}
	if s.wrapperOffsets == nil {
		s.wrapperOffsets, s.seenWrappers = map[string]int{}, map[string]bool{}
	}
	if s.terminal {
		return nil
	}
	switch f.Type {
	case "stream_event":
		e, err := external.DecodeJSON[struct {
			Type    string        `json:"type"`
			Index   int           `json:"index"`
			Message streamMessage `json:"message"`
			Delta   contentBlock  `json:"delta"`
			Block   contentBlock  `json:"content_block"`
		}](f.Event)
		if err != nil {
			return fmt.Errorf("decode Claude stream event: %w", err)
		}
		switch e.Type {
		case "message_start":
			s.current = e.Message.ID
		case "content_block_start":
			if s.toolIDs != nil && e.Block.Type == "tool_use" {
				s.toolIDs[e.Block.ID] = true
			}
			if e.Block.Type == "text" && e.Block.Text != "" {
				return s.append(host, fmt.Sprintf("%s:%d", s.current, e.Index), e.Block.Text, false)
			}
		case "content_block_delta":
			if e.Delta.Type == "text_delta" {
				return s.append(host, fmt.Sprintf("%s:%d", s.current, e.Index), e.Delta.Text, false)
			}
		}
	case "assistant":
		if f.IsMeta {
			return nil
		}
		if f.Message.ID == "" {
			return errors.New("Claude assistant message lacks ID")
		}
		if f.UUID != "" {
			if s.seenWrappers[f.UUID] {
				return nil
			}
			s.seenWrappers[f.UUID] = true
		}
		offset := s.wrapperOffsets[f.Message.ID]
		s.wrapperOffsets[f.Message.ID] += len(f.Message.Content)
		for i, block := range f.Message.Content {
			if s.toolIDs != nil && block.Type == "tool_use" {
				s.toolIDs[block.ID] = true
			}
			if block.Type == "tool_use" && slices.Contains([]string{"TaskCreate", "TaskUpdate", "TaskList", "TaskGet"}, block.Name) {
				if s.planCalls == nil {
					s.planCalls = map[string]contentBlock{}
				}
				s.planCalls[block.ID] = block
			}
			if block.Type == "text" {
				if err := s.append(host, fmt.Sprintf("%s:%d", f.Message.ID, offset+i), block.Text, true); err != nil {
					return err
				}
			}
		}
	case "result":
		s.terminal = true
		if u := f.Usage; u != nil {
			prompt := u.Input + u.CacheRead + u.CacheWrite
			s.usage = external.AddUsage(s.usage, external.NewTokenUsage(prompt, u.Output, prompt+u.Output, u.CacheRead, 0, 0))
		}
		if f.IsError || f.Subtype != "success" {
			return fmt.Errorf("Claude attempt failed (%s)", f.Subtype)
		}
		if len(s.stream.Order) == s.replyStart && f.Result != "" {
			return s.append(host, fmt.Sprintf("result-%d", s.replyStart), f.Result, true)
		}
	case "system":
		if f.Subtype == "compact_boundary" {
			phase := "model_step"
			if s.manualCompaction {
				phase = "agent"
			}
			return host.Emit(agentrun.Event{Type: "context_compaction", Data: map[string]any{
				"id": f.UUID, "status": "completed", "automatic": !s.manualCompaction, "runtime_managed": true, "phase": phase,
			}})
		}
		if f.Subtype == "init" {
			s.initialized = true
			for _, name := range f.Tools {
				if !s.tools[name] && name != "EndConversation" && !(s.ambientMCP && strings.HasPrefix(name, "mcp__") && !strings.HasPrefix(name, "mcp__denova__")) {
					return fmt.Errorf("Claude exposed an unscoped tool %q", name)
				}
			}
			for name := range s.tools {
				if !slices.Contains(f.Tools, name) {
					return fmt.Errorf("Claude did not expose host tool %q", name)
				}
			}
		}
	case "user":
		for _, block := range f.Message.Content {
			if call, found := s.planCalls[block.ToolUseID]; found {
				delete(s.planCalls, block.ToolUseID)
				if !block.IsError {
					if err := s.observePlan(host, call, f.ToolUseResult); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

func (s *streamOutput) append(host external.Host, key, value string, complete bool) error {
	if strings.HasPrefix(key, ":") {
		return errors.New("Claude text delta lacks message identity")
	}
	s.stream.EmitKey = true
	return s.stream.Append(host, key, value, complete)
}

func (s *streamOutput) observePlan(host external.Host, call contentBlock, raw json.RawMessage) error {
	if len(raw) == 0 {
		return nil
	}
	type task struct {
		ID      string                `json:"id"`
		Subject string                `json:"subject"`
		Status  agentevent.TodoStatus `json:"status"`
	}
	input, err := external.DecodeJSON[struct {
		TaskID  string `json:"taskId"`
		Subject string `json:"subject"`
		Status  string `json:"status"`
	}](call.Input)
	if err != nil {
		return err
	}
	result, err := external.DecodeJSON[struct {
		Task          *task    `json:"task"`
		Tasks         []task   `json:"tasks"`
		Success       bool     `json:"success"`
		UpdatedFields []string `json:"updatedFields"`
	}](raw)
	if err != nil {
		return err
	}
	items := append([]agentevent.TodoItem(nil), s.plan...)
	upsert := func(item agentevent.TodoItem) {
		if idx := slices.IndexFunc(items, func(e agentevent.TodoItem) bool { return e.ID == item.ID }); idx >= 0 {
			items[idx] = item
		} else {
			items = append(items, item)
		}
	}
	switch call.Name {
	case "TaskCreate":
		if result.Task == nil || result.Task.ID == "" {
			return nil
		}
		upsert(agentevent.TodoItem{ID: result.Task.ID, Text: result.Task.Subject, Status: agentevent.TodoPending})
	case "TaskUpdate":
		idx := slices.IndexFunc(items, func(item agentevent.TodoItem) bool { return item.ID == input.TaskID })
		if !result.Success || idx < 0 {
			return nil
		}
		if slices.Contains(result.UpdatedFields, "deleted") {
			items = slices.Delete(items, idx, idx+1)
		} else {
			if slices.Contains(result.UpdatedFields, "subject") {
				items[idx].Text = input.Subject
			}
			if slices.Contains(result.UpdatedFields, "status") {
				items[idx].Status = agentevent.TodoStatus(input.Status)
			}
		}
	case "TaskList":
		if result.Tasks == nil {
			return nil
		}
		items = make([]agentevent.TodoItem, 0, len(result.Tasks))
		for _, t := range result.Tasks {
			items = append(items, agentevent.TodoItem{ID: t.ID, Text: t.Subject, Status: t.Status})
		}
	case "TaskGet":
		if result.Task == nil {
			return nil
		}
		upsert(agentevent.TodoItem{ID: result.Task.ID, Text: result.Task.Subject, Status: result.Task.Status})
	}
	if s.planObserved && slices.Equal(items, s.plan) {
		return nil
	}
	event := external.PlanEvent(items)
	if _, err := external.PlanItems(event); err != nil {
		return err
	}
	if err := host.Emit(event); err != nil {
		return err
	}
	s.plan, s.planObserved = items, true
	return nil
}

func (s *streamOutput) result() external.Result {
	res := external.Result{Text: s.stream.Text(), Usage: s.usage, SessionID: s.sessionID}
	if s.planObserved {
		res.Plan = &agentevent.TodoState{Items: append([]agentevent.TodoItem{}, s.plan...)}
	}
	return res
}
