// Package trajectory projects existing Agent Sessions, Run traces, and
// explicit outcome feedback as read-only resources for learning Agents.
package trajectory

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	agentrun "denova/internal/agents/run"
	"denova/internal/agents/session"

	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttools "github.com/alfredxw/denova/agent/tool/builtin"
	"github.com/gofrs/flock"
)

const (
	Scheme                 = "trajectory://"
	OutcomePositive        = "positive"
	OutcomeNegative        = "negative"
	OutcomeCorrection      = "correction"
	maxResourceURIBytes    = 4096
	defaultTrajectoryLimit = 100
	maxTrajectoryLimit     = 500
	runResourceSchema      = "denova.trajectory.run.v2"
)

// RunURI returns the stable resource identifier shared by product surfaces and an Agent.
func RunURI(projectID, runID string) string {
	return Scheme + "projects/" + url.PathEscape(projectID) + "/runs/" + url.PathEscape(runID)
}

type (
	Source struct {
		ProjectID string `json:"project_id"`
		Name      string `json:"name"`
		Workspace string `json:"-"`
		StateRoot string `json:"-"`
	}
	SourceProvider func(context.Context) ([]Source, error)
	Catalog        struct {
		Sources  SourceProvider
		Outcomes *OutcomeStore
		Limit    int
	}
	Outcome struct {
		ID        string    `json:"id"`
		ProjectID string    `json:"project_id,omitempty"`
		SessionID string    `json:"session_id,omitempty"`
		RunID     string    `json:"run_id,omitempty"`
		Signal    string    `json:"signal"`
		Comment   string    `json:"comment,omitempty"`
		CreatedAt time.Time `json:"created_at"`
	}
	OutcomeStore struct {
		path string
		lock *flock.Flock
	}
	readInput struct {
		Path       string `json:"path" jsonschema_description:"Trajectory resource URI: trajectory://index, trajectory://outcomes, trajectory://projects/{project_id}/sessions/{session_id}, or trajectory://projects/{project_id}/runs/{run_id}."`
		Offset     int    `json:"offset,omitempty" jsonschema:"minimum=1" jsonschema_description:"One-based first JSONL line for a Session or Run trajectory; defaults to 1. Line 1 is the resource manifest; subsequent lines follow chronological history positions."`
		ByteOffset int    `json:"byte_offset,omitempty" jsonschema:"minimum=0" jsonschema_description:"Zero-based UTF-8 byte offset within the selected first Session or Run trajectory line for exact continuation."`
		Limit      int    `json:"limit,omitempty" jsonschema:"minimum=1" jsonschema_description:"Maximum selected Session/Run trajectory lines or index/outcome entries. Defaults to and cannot exceed the configured trajectory cap; the configurable ceiling is 500."`
	}
	projectIndex struct {
		Source   Source                     `json:"source"`
		Sessions []session.SessionMeta      `json:"sessions"`
		Runs     []agentrun.RunTraceSummary `json:"runs"`
	}
	indexIssue struct {
		ProjectID   string `json:"project_id"`
		ProjectName string `json:"project_name"`
		Message     string `json:"message"`
	}
	llmInputProjectionState struct {
		CallID, InputHash, MessagesHash, SystemHash, ToolsHash string
		Messages                                               [][]byte
		Ready                                                  bool
	}
	llmInputComponentState struct {
		State  string `json:"state"`
		Count  int    `json:"count"`
		SHA256 string `json:"sha256"`
	}
	llmInputProjection struct {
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
	trajectoryRedactor struct{ privateRoots []string }
)

// NewReadAdapter creates the trajectory:// contribution to the ordinary read tool.
func NewReadAdapter(catalog Catalog) (agenttools.ReadAdapter, error) {
	if catalog.Sources == nil {
		return nil, errors.New("trajectory source provider is required")
	}
	return agenttools.NewReadAdapter(agentschema.CapabilityIdentity{
		Kind: "denova.read.trajectory", Version: 3,
		ConfigHash: fmt.Sprintf("limit=%d", effectiveTrajectoryLimit(catalog.Limit)),
	}, "trajectory", func(_ context.Context, resource string) (bool, error) {
		return strings.HasPrefix(strings.ToLower(strings.TrimSpace(resource)), Scheme), nil
	}, catalog.read)
}

func (catalog Catalog) read(ctx context.Context, input readInput) (agenttools.ReadResult, error) {
	resource := strings.TrimSpace(input.Path)
	parsed, err := url.Parse(resource)
	switch {
	case len(resource) > maxResourceURIBytes:
		return agenttools.ReadResult{}, fmt.Errorf("trajectory resource URI exceeds %d bytes", maxResourceURIBytes)
	case err != nil || parsed.Scheme != "trajectory":
		return agenttools.ReadResult{}, fmt.Errorf("invalid trajectory resource %q", resource)
	case input.Limit > maxTrajectoryLimit:
		return agenttools.ReadResult{}, fmt.Errorf("trajectory limit cannot exceed %d", maxTrajectoryLimit)
	}
	limit := effectiveTrajectoryLimit(catalog.Limit)
	if input.Limit > 0 {
		limit = min(limit, input.Limit)
	}
	segments := pathSegments(parsed)
	if (parsed.Host == "index" || parsed.Host == "outcomes") && len(segments) == 0 {
		if input.Offset > 0 || input.ByteOffset > 0 {
			return agenttools.ReadResult{}, errors.New("trajectory offset and byte_offset are supported only for Session and Run resources")
		}
		if parsed.Host == "index" {
			return catalog.readIndex(ctx, resource, limit)
		}
		outcomes := []Outcome{}
		if catalog.Outcomes != nil {
			if outcomes, err = catalog.Outcomes.List(limit); err != nil {
				return agenttools.ReadResult{}, err
			}
		}
		return jsonResult(resource, "trajectory_outcomes", outcomes)
	}
	if parsed.Host != "projects" || len(segments) != 3 {
		return agenttools.ReadResult{}, fs.ErrNotExist
	}
	sources, err := catalog.Sources(ctx)
	if err != nil {
		return agenttools.ReadResult{}, err
	}
	idx := slices.IndexFunc(sources, func(s Source) bool { return s.ProjectID == segments[0] })
	if idx < 0 {
		return agenttools.ReadResult{}, fs.ErrNotExist
	}
	offset := max(1, input.Offset)
	if offset > math.MaxInt-limit {
		return agenttools.ReadResult{}, errors.New("trajectory offset is too large")
	}
	switch segments[1] {
	case "sessions":
		return catalog.readSessionResource(ctx, resource, sources[idx], segments[2], input, offset, limit)
	case "runs":
		return catalog.readRunResource(ctx, resource, sources[idx], segments[2], input, offset, limit)
	default:
		return agenttools.ReadResult{}, fs.ErrNotExist
	}
}

func effectiveTrajectoryLimit(limit int) int {
	if limit <= 0 || limit > maxTrajectoryLimit {
		return defaultTrajectoryLimit
	}
	return limit
}

func (catalog Catalog) readIndex(ctx context.Context, resource string, limit int) (agenttools.ReadResult, error) {
	sources, err := catalog.Sources(ctx)
	if err != nil {
		return agenttools.ReadResult{}, err
	}
	slices.SortFunc(sources, func(a, b Source) int { return cmp.Compare(a.ProjectID, b.ProjectID) })
	var projects []projectIndex
	var issues []indexIssue
	addIssue := func(source Source, component, message string, err error) {
		slog.WarnContext(ctx, "[trajectory] Project trajectory index read failed", "project_id", source.ProjectID, "component", component, "error", err)
		issues = append(issues, indexIssue{source.ProjectID, source.Name, message})
	}
	for _, source := range sources {
		if err := ctx.Err(); err != nil {
			return agenttools.ReadResult{}, err
		}
		entry := projectIndex{Source: source, Sessions: []session.SessionMeta{}, Runs: []agentrun.RunTraceSummary{}}
		if listed, err := listProjectSessions(ctx, source); err != nil {
			addIssue(source, "sessions", "Session trajectories are unavailable for this Project", err)
		} else {
			entry.Sessions = listed
		}
		if runs, err := agentrun.ListRunTraces(agentrun.TraceLocation{Workspace: source.Workspace, StateRoot: source.StateRoot}, limit); err != nil {
			addIssue(source, "runs", "Run trajectories are unavailable for this Project", err)
		} else {
			for i := range runs {
				runs[i].Path = ""
			}
			entry.Runs = runs
		}
		projects = append(projects, entry)
	}
	return jsonResult(resource, "trajectory_index", struct {
		Schema   string         `json:"schema"`
		Projects []projectIndex `json:"projects"`
		Outcomes string         `json:"outcomes"`
		Issues   []indexIssue   `json:"issues,omitempty"`
	}{"denova.trajectory.index.v1", limitProjectIndexEntries(projects, limit), Scheme + "outcomes", issues})
}

func openSessionStore(stateRoot string) (*session.Store, error) {
	dir := sessionDir(stateRoot)
	if _, err := os.Stat(dir); err != nil {
		return nil, err
	}
	return session.NewStore(dir)
}

func listProjectSessions(ctx context.Context, source Source) ([]session.SessionMeta, error) {
	store, err := openSessionStore(source.StateRoot)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return []session.SessionMeta{}, nil
		}
		return nil, err
	}
	defer func() {
		if closeErr := store.Close(); closeErr != nil {
			slog.WarnContext(ctx, "[trajectory] Project trajectory store close failed", "project_id", source.ProjectID, "component", "sessions", "error", closeErr)
		}
	}()
	listed, err := store.List("")
	if err != nil {
		return nil, err
	}
	slices.SortFunc(listed, func(a, b session.SessionMeta) int { return b.UpdatedAt.Compare(a.UpdatedAt) })
	return listed, nil
}

func limitProjectIndexEntries(projects []projectIndex, limit int) []projectIndex {
	type entryRef struct {
		projectIdx, entryIdx, kindOrder int
		ts                              time.Time
		id                              string
	}
	limited := make([]projectIndex, len(projects))
	var entries []entryRef
	for pi, p := range projects {
		limited[pi] = projectIndex{Source: p.Source, Sessions: []session.SessionMeta{}, Runs: []agentrun.RunTraceSummary{}}
		for ei, s := range p.Sessions {
			entries = append(entries, entryRef{pi, ei, 0, s.UpdatedAt, s.ID})
		}
		for ei, r := range p.Runs {
			entries = append(entries, entryRef{pi, ei, 1, r.CreatedAt, r.ID})
		}
	}
	slices.SortFunc(entries, func(l, r entryRef) int {
		return cmp.Or(r.ts.Compare(l.ts), cmp.Compare(projects[l.projectIdx].Source.ProjectID, projects[r.projectIdx].Source.ProjectID), cmp.Compare(l.kindOrder, r.kindOrder), cmp.Compare(l.id, r.id))
	})
	for _, e := range entries[:min(len(entries), limit)] {
		if e.kindOrder == 0 {
			limited[e.projectIdx].Sessions = append(limited[e.projectIdx].Sessions, projects[e.projectIdx].Sessions[e.entryIdx])
		} else {
			limited[e.projectIdx].Runs = append(limited[e.projectIdx].Runs, projects[e.projectIdx].Runs[e.entryIdx])
		}
	}
	return limited
}

func (catalog Catalog) readSessionResource(ctx context.Context, resource string, source Source, sessionID string, input readInput, offset, limit int) (agenttools.ReadResult, error) {
	store, err := openSessionStore(source.StateRoot)
	if err != nil {
		return agenttools.ReadResult{}, err
	}
	defer store.Close()
	target, err := store.Get(sessionID)
	if err != nil {
		return agenttools.ReadResult{}, err
	}
	start, end := max(0, offset-2), offset+limit-2
	page, err := target.ReadHistoryPage(ctx, end, max(1, end-start))
	if err != nil {
		return agenttools.ReadResult{}, err
	}
	redactor, records := newTrajectoryRedactor(source), make([]string, 0, limit)
	for _, entry := range page.Entries[min(max(0, start-page.NextBefore), len(page.Entries)):] {
		if err := ctx.Err(); err != nil {
			return agenttools.ReadResult{}, err
		}
		var value any = entry
		if entry.Role == "thinking" {
			value = nil
		}
		line, err := redactor.marshalJSONLine(value)
		if err != nil {
			return agenttools.ReadResult{}, err
		}
		records = append(records, line)
	}
	return trajectoryResourceResult(resource, "trajectory_session", input, offset, redactor, map[string]any{
		"schema": "denova.trajectory.session.v2", "type": "session_summary", "project": source, "session_id": sessionID,
		"line_format": "Chronological history entries follow. Null lines omit private reasoning while preserving history positions.",
	}, records, page.Total+1)
}

func (catalog Catalog) readRunResource(ctx context.Context, resource string, source Source, runID string, input readInput, offset, limit int) (agenttools.ReadResult, error) {
	redactor, selected := newTrajectoryRedactor(source), make([]string, 0, limit)
	var state llmInputProjectionState
	summary, recordCount, err := agentrun.ScanRunTrace(
		agentrun.TraceLocation{Workspace: source.Workspace, StateRoot: source.StateRoot}, runID,
		func(index int, record agentrun.RunTraceRecord) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if record.Data != nil {
				redacted, ok := redactor.redact(record.Data).(map[string]any)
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
			if err == nil {
				selected = append(selected, line)
			}
			return err
		},
	)
	if err != nil {
		return agenttools.ReadResult{}, err
	}
	summary.Path = ""
	return trajectoryResourceResult(resource, "trajectory_run", input, offset, redactor, map[string]any{
		"schema": runResourceSchema, "type": "run_summary", "project": source, "summary": summary, "record_count": recordCount,
	}, selected, recordCount+1)
}

func trajectoryResourceResult(resource, kind string, input readInput, offset int, redactor trajectoryRedactor, manifest map[string]any, records []string, total int) (agenttools.ReadResult, error) {
	lines := records
	if offset == 1 {
		first, err := redactor.marshalJSONLine(manifest)
		if err != nil {
			return agenttools.ReadResult{}, err
		}
		lines = append([]string{first}, records...)
	}
	if input.ByteOffset != 0 {
		if input.ByteOffset < 0 || len(lines) == 0 || input.ByteOffset >= len(lines[0]) || !utf8.ValidString(lines[0][input.ByteOffset:]) {
			return agenttools.ReadResult{}, errors.New("trajectory byte_offset must point inside the selected line at a UTF-8 boundary")
		}
		lines[0] = lines[0][input.ByteOffset:]
	}
	truncated, nextOffset := offset-1+len(lines) < total, 0
	if truncated {
		nextOffset = offset + len(lines)
	}
	return agenttools.ReadResult{
		Path: resource, Kind: kind, Content: strings.Join(lines, ""),
		Offset: offset, ByteOffset: input.ByteOffset, Limit: len(lines), Total: total, Unit: "lines",
		Truncated: truncated, NextOffset: nextOffset,
	}, nil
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
	messageItems, systemMessages := make([][]byte, len(messages)), []any{}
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
	var hashes [4]string
	for i, v := range [4]any{content, messages, systemMessages, tools} {
		h, err := hashJSON(v)
		if err != nil {
			return fmt.Errorf("hash llm_input: %w", err)
		}
		hashes[i] = h
	}
	callID, _ := record.Data["call_id"].(string)
	callID = strings.TrimSpace(callID)
	metadata := maps.Clone(content)
	delete(metadata, "messages")
	delete(metadata, "tools")
	proj := llmInputProjection{
		Schema: "denova.trajectory.llm_input.v1", Mode: "snapshot", CallID: callID,
		MessageCount: len(messages), MessagesSHA256: hashes[1],
		System:      llmInputComponentState{"included", len(systemMessages), hashes[2]},
		Tools:       llmInputComponentState{"included", len(tools), hashes[3]},
		InputSHA256: hashes[0], Metadata: metadata,
	}
	appendOnly := len(state.Messages) <= len(messageItems) && slices.EqualFunc(state.Messages, messageItems[:len(state.Messages)], bytes.Equal)
	if state.Ready && state.SystemHash == hashes[2] && state.ToolsHash == hashes[3] && appendOnly {
		proj.Mode, proj.BaseCallID, proj.BaseInputSHA256, proj.BaseMessagesSHA256 = "append", state.CallID, state.InputHash, state.MessagesHash
		proj.BaseMessageCount, proj.AddedMessages = len(state.Messages), messages[len(state.Messages):]
		proj.System.State, proj.Tools.State = "unchanged", "unchanged"
	} else {
		proj.Messages, proj.ToolDefinitions = messages, tools
		if state.Ready {
			proj.Mode = "reset"
			if state.SystemHash != hashes[2] {
				proj.ResetReasons = append(proj.ResetReasons, "system_changed")
			}
			if state.ToolsHash != hashes[3] {
				proj.ResetReasons = append(proj.ResetReasons, "tools_changed")
			}
			if !appendOnly {
				proj.ResetReasons = append(proj.ResetReasons, "messages_not_append_only")
			}
		}
	}
	record.Data["content"] = proj
	*state = llmInputProjectionState{callID, hashes[0], hashes[1], hashes[2], hashes[3], messageItems, true}
	return nil
}

func hashJSON(value any) (string, error) {
	encoded, err := json.Marshal(value)
	return fmt.Sprintf("%x", sha256.Sum256(encoded)), err
}

func jsonResult(resource, kind string, value any) (agenttools.ReadResult, error) {
	encoded, err := json.MarshalIndent(value, "", "  ")
	return agenttools.ReadResult{Path: resource, Kind: kind, Content: string(encoded), Total: len(encoded)}, err
}

func marshalJSONLine(value any) (string, error) {
	encoded, err := json.Marshal(value)
	return string(encoded) + "\n", err
}

func newTrajectoryRedactor(source Source) trajectoryRedactor {
	privateRoots := make([]string, 0, 6)
	for _, root := range [2]string{source.StateRoot, source.Workspace} {
		root = strings.TrimSpace(root)
		cleaned := filepath.Clean(root)
		if root == "" || filepath.Dir(cleaned) == cleaned {
			continue
		}
		for _, c := range [4]string{root, cleaned, filepath.ToSlash(cleaned), strings.ReplaceAll(cleaned, "/", `\`)} {
			if c != "" && !slices.ContainsFunc(privateRoots, func(s string) bool { return strings.EqualFold(s, c) }) {
				privateRoots = append(privateRoots, c)
			}
		}
	}
	slices.SortFunc(privateRoots, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	return trajectoryRedactor{privateRoots}
}

func (r trajectoryRedactor) marshalJSONLine(value any) (string, error) {
	encoded, err := json.Marshal(value)
	var doc any
	if err == nil {
		err = json.Unmarshal(encoded, &doc)
	}
	if err != nil {
		return "", err
	}
	return marshalJSONLine(r.redact(doc))
}

func (r trajectoryRedactor) redact(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		res := make(map[string]any, len(typed))
		for k, v := range typed {
			res[k] = r.redact(v)
		}
		return res
	case []any:
		res := make([]any, len(typed))
		for i, v := range typed {
			res[i] = r.redact(v)
		}
		return res
	case string:
		res := typed
		for _, root := range r.privateRoots {
			res = replaceAllFold(res, root, "[private-root]")
		}
		return res
	default:
		return value
	}
}

func replaceAllFold(value, old, replacement string) string {
	lower, lowerOld := strings.ToLower(value), strings.ToLower(old)
	if lowerOld == "" || !strings.Contains(lower, lowerOld) {
		return value
	}
	var sb strings.Builder
	for i := 0; ; {
		j := strings.Index(lower[i:], lowerOld)
		if j < 0 {
			return sb.String() + value[i:]
		}
		sb.WriteString(value[i : i+j])
		sb.WriteString(replacement)
		i += j + len(old)
	}
}

func pathSegments(parsed *url.URL) []string {
	parts := strings.Split(strings.Trim(parsed.EscapedPath(), "/"), "/")
	if len(parts) == 1 && parts[0] == "" {
		return nil
	}
	res := make([]string, 0, len(parts))
	for _, part := range parts {
		decoded, err := url.PathUnescape(part)
		if err != nil || decoded == "" || decoded == "." || decoded == ".." || strings.ContainsAny(decoded, `/\\`) {
			return []string{"__invalid__", strconv.Itoa(len(parts))}
		}
		res = append(res, decoded)
	}
	return res
}

func sessionDir(stateRoot string) string { return filepath.Join(stateRoot, "sessions") }

func NewOutcomeStore(stateRoot string) (*OutcomeStore, error) {
	if stateRoot = strings.TrimSpace(stateRoot); stateRoot == "" {
		return nil, errors.New("trajectory outcome Project Store directory is required")
	}
	if err := os.MkdirAll(stateRoot, 0o700); err != nil {
		return nil, fmt.Errorf("create trajectory outcome directory: %w", err)
	}
	return &OutcomeStore{filepath.Join(stateRoot, "outcomes.jsonl"), flock.New(filepath.Join(stateRoot, "outcomes.lock"))}, nil
}

func (store *OutcomeStore) Append(o Outcome) (Outcome, error) {
	if store == nil || store.lock == nil {
		return Outcome{}, errors.New("trajectory outcome store is unavailable")
	}
	o.ProjectID, o.SessionID, o.RunID = strings.TrimSpace(o.ProjectID), strings.TrimSpace(o.SessionID), strings.TrimSpace(o.RunID)
	o.Signal, o.Comment = strings.ToLower(strings.TrimSpace(o.Signal)), strings.TrimSpace(o.Comment)
	switch {
	case o.RunID == "" && o.SessionID == "":
		return Outcome{}, errors.New("trajectory outcome requires run_id or session_id")
	case len(o.ProjectID) > 4096 || len(o.SessionID) > 4096 || len(o.RunID) > 4096:
		return Outcome{}, errors.New("trajectory outcome identifier exceeds 4096 bytes")
	case o.Signal != OutcomePositive && o.Signal != OutcomeNegative && o.Signal != OutcomeCorrection:
		return Outcome{}, fmt.Errorf("unsupported trajectory outcome signal %q", o.Signal)
	case len(o.Comment) > 16*1024:
		return Outcome{}, errors.New("trajectory outcome comment exceeds 16 KiB")
	}
	o.ID, o.CreatedAt = "outcome-"+rand.Text(), time.Now().UTC()
	encoded, err := json.Marshal(o)
	if err != nil {
		return Outcome{}, err
	}
	if err := store.lock.Lock(); err != nil {
		return Outcome{}, err
	}
	defer store.lock.Unlock()
	file, err := os.OpenFile(store.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return Outcome{}, err
	}
	if _, err = file.Write(append(encoded, '\n')); err == nil {
		err = file.Sync()
	}
	return o, errors.Join(err, file.Close())
}

func (store *OutcomeStore) List(limit int) ([]Outcome, error) {
	if store == nil || store.lock == nil {
		return nil, errors.New("trajectory outcome store is unavailable")
	}
	if limit <= 0 || limit > maxTrajectoryLimit {
		limit = 50
	}
	if err := store.lock.RLock(); err != nil {
		return nil, err
	}
	defer store.lock.Unlock()
	file, err := os.Open(store.path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return []Outcome{}, nil
		}
		return nil, err
	}
	defer file.Close()
	items, scanner, line := make([]Outcome, 0, limit), bufio.NewScanner(file), 0
	scanner.Buffer(make([]byte, 0, 64*1024), 256*1024)
	for scanner.Scan() {
		line++
		if strings.TrimSpace(scanner.Text()) == "" {
			continue
		}
		var o Outcome
		if err := json.Unmarshal(scanner.Bytes(), &o); err != nil {
			return nil, fmt.Errorf("decode trajectory outcome line %d: %w", line, err)
		}
		if items = append(items, o); len(items) > limit {
			items = items[len(items)-limit:]
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	slices.Reverse(items)
	return items, nil
}
