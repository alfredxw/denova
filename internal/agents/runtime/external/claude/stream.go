package claude

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	agentrun "denova/internal/agents/run"
	"denova/internal/agents/runtime/external"

	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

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
		var text string
		if err := json.Unmarshal(data, &text); err != nil {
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
	order                         []string
	tools, complete, seenWrappers map[string]bool
	toolIDs                       map[string]bool
	text                          map[string]string
	wrapperOffsets                map[string]int
	usage                         *agentschema.TokenUsage
	plan                          []agentevent.TodoItem
	planCalls                     map[string]contentBlock
	native                        *external.NativeObserver
}

func (s *streamOutput) feed(line []byte, host external.Host) error {
	var f streamFrame
	if err := json.Unmarshal(line, &f); err != nil {
		return fmt.Errorf("decode Claude stream: %w", err)
	}
	return s.feedFrame(f, host)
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
	if s.text == nil {
		s.text, s.complete, s.wrapperOffsets, s.seenWrappers = map[string]string{}, map[string]bool{}, map[string]int{}, map[string]bool{}
	}
	if s.terminal {
		return nil
	}
	switch f.Type {
	case "stream_event":
		var e struct {
			Type    string        `json:"type"`
			Index   int           `json:"index"`
			Message streamMessage `json:"message"`
			Delta   contentBlock  `json:"delta"`
			Block   contentBlock  `json:"content_block"`
		}
		if err := json.Unmarshal(f.Event, &e); err != nil {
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
			delta := &agentschema.TokenUsage{PromptTokens: prompt, CompletionTokens: u.Output, TotalTokens: prompt + u.Output}
			delta.PromptTokenDetails.CachedTokens = u.CacheRead
			s.usage = external.AddUsage(s.usage, delta)
		}
		if f.IsError || f.Subtype != "success" {
			return fmt.Errorf("Claude attempt failed (%s)", f.Subtype)
		}
		if len(s.order) == s.replyStart && f.Result != "" {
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
	if s.complete[key] {
		return nil
	}
	prior, exists := s.text[key]
	if !exists {
		s.order = append(s.order, key)
	}
	delta := value
	if complete {
		if !strings.HasPrefix(value, prior) {
			return errors.New("Claude final text disagrees with streamed text")
		}
		delta, s.complete[key] = strings.TrimPrefix(value, prior), true
	}
	s.text[key] = prior + delta
	if delta == "" {
		return nil
	}
	return host.Emit(agentrun.Event{Type: "chunk", Data: map[string]any{"content": delta, "display_segment_id": key}})
}

func (s *streamOutput) observePlan(host external.Host, call contentBlock, raw json.RawMessage) error {
	if len(raw) == 0 {
		return nil
	}
	var input struct {
		TaskID  string `json:"taskId"`
		Subject string `json:"subject"`
		Status  string `json:"status"`
	}
	type task struct {
		ID      string                `json:"id"`
		Subject string                `json:"subject"`
		Status  agentevent.TodoStatus `json:"status"`
	}
	var result struct {
		Task          *task    `json:"task"`
		Tasks         []task   `json:"tasks"`
		Success       bool     `json:"success"`
		UpdatedFields []string `json:"updatedFields"`
	}
	if err := json.Unmarshal(call.Input, &input); err != nil {
		return err
	}
	if err := json.Unmarshal(raw, &result); err != nil {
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
	var text strings.Builder
	for _, key := range s.order {
		text.WriteString(s.text[key])
	}
	res := external.Result{Text: text.String(), Usage: s.usage, SessionID: s.sessionID}
	if s.planObserved {
		res.Plan = &agentevent.TodoState{Items: append([]agentevent.TodoItem{}, s.plan...)}
	}
	return res
}
