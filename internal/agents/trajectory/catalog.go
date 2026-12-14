// Package trajectory projects existing Agent Sessions, Run traces, and
// explicit outcome feedback as read-only resources for learning Agents.
package trajectory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	agentrun "denova/internal/agents/run"
	"denova/internal/agents/session"

	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttools "github.com/alfredxw/denova/agent/tool/builtin"
)

const Scheme = "trajectory://"

const (
	maxResourceURIBytes    = 4096
	defaultTrajectoryLimit = 100
	maxTrajectoryLimit     = 500
)

// RunURI returns the stable resource identifier shared by product surfaces and an Agent.
func RunURI(projectID, runID string) string {
	return Scheme + "projects/" + url.PathEscape(projectID) + "/runs/" + url.PathEscape(runID)
}

type Source struct {
	ProjectID string `json:"project_id"`
	Name      string `json:"name"`
	Workspace string `json:"-"`
	StateRoot string `json:"-"`
}

type SourceProvider func(context.Context) ([]Source, error)

type Catalog struct {
	Sources  SourceProvider
	Outcomes *OutcomeStore
	Limit    int
}

// Resource is one redacted, model-visible trajectory document.
type Resource struct {
	URI     string `json:"uri"`
	Kind    string `json:"kind"`
	Content string `json:"content"`
}

type readInput struct {
	Path       string `json:"path" jsonschema_description:"Trajectory resource URI: trajectory://index, trajectory://outcomes, trajectory://projects/{project_id}/sessions/{session_id}, or trajectory://projects/{project_id}/runs/{run_id}."`
	Offset     int    `json:"offset,omitempty" jsonschema:"minimum=1" jsonschema_description:"One-based first JSONL line for a Session or Run trajectory; defaults to 1. Line 1 is the resource manifest; subsequent lines follow chronological history positions."`
	ByteOffset int    `json:"byte_offset,omitempty" jsonschema:"minimum=0" jsonschema_description:"Zero-based UTF-8 byte offset within the selected first Session or Run trajectory line for exact continuation."`
	Limit      int    `json:"limit,omitempty" jsonschema:"minimum=1" jsonschema_description:"Maximum selected Session/Run trajectory lines or index/outcome entries. Defaults to and cannot exceed the configured trajectory cap; the configurable ceiling is 500."`
}

type projectIndex struct {
	Source   Source                     `json:"source"`
	Sessions []session.SessionMeta      `json:"sessions"`
	Runs     []agentrun.RunTraceSummary `json:"runs"`
}

type indexIssue struct {
	ProjectID   string `json:"project_id"`
	ProjectName string `json:"project_name"`
	Message     string `json:"message"`
}

type indexDocument struct {
	Schema   string         `json:"schema"`
	Projects []projectIndex `json:"projects"`
	Outcomes string         `json:"outcomes"`
	Issues   []indexIssue   `json:"issues,omitempty"`
}

type sessionResourceManifest struct {
	Schema     string `json:"schema"`
	Type       string `json:"type"`
	Project    Source `json:"project"`
	SessionID  string `json:"session_id"`
	LineFormat string `json:"line_format"`
}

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

// Read returns the redacted resource exposed through the ordinary Agent read tool.
func (catalog Catalog) Read(ctx context.Context, resource string, limit int) (Resource, error) {
	if catalog.Sources == nil {
		return Resource{}, errors.New("trajectory source provider is required")
	}
	result, err := catalog.read(ctx, readInput{Path: resource, Limit: limit})
	if err != nil {
		return Resource{}, err
	}
	return Resource{URI: result.Path, Kind: result.Kind, Content: result.Content}, nil
}

func (catalog Catalog) read(ctx context.Context, input readInput) (agenttools.ReadResult, error) {
	resource := strings.TrimSpace(input.Path)
	if len(resource) > maxResourceURIBytes {
		return agenttools.ReadResult{}, fmt.Errorf("trajectory resource URI exceeds %d bytes", maxResourceURIBytes)
	}
	parsed, err := url.Parse(resource)
	if err != nil || parsed.Scheme != "trajectory" {
		return agenttools.ReadResult{}, fmt.Errorf("invalid trajectory resource %q", resource)
	}
	if input.Limit > maxTrajectoryLimit {
		return agenttools.ReadResult{}, fmt.Errorf("trajectory limit cannot exceed %d", maxTrajectoryLimit)
	}
	limit := effectiveTrajectoryLimit(catalog.Limit)
	if input.Limit > 0 && input.Limit < limit {
		limit = input.Limit
	}
	segments := pathSegments(parsed)
	if (parsed.Host == "index" || parsed.Host == "outcomes") && len(segments) == 0 {
		if input.Offset > 0 || input.ByteOffset > 0 {
			return agenttools.ReadResult{}, errors.New("trajectory offset and byte_offset are supported only for Session and Run resources")
		}
		if parsed.Host == "index" {
			return catalog.readIndex(ctx, resource, limit)
		}
		return catalog.readOutcomes(resource, limit)
	}
	if parsed.Host != "projects" || len(segments) != 3 {
		return agenttools.ReadResult{}, fs.ErrNotExist
	}
	source, err := catalog.source(ctx, segments[0])
	if err != nil {
		return agenttools.ReadResult{}, err
	}
	switch segments[1] {
	case "sessions":
		return catalog.readSessionResource(ctx, resource, source, segments[2], input, limit)
	case "runs":
		return catalog.readRunResource(ctx, resource, source, segments[2], input, limit)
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
	sort.Slice(sources, func(i, j int) bool { return sources[i].ProjectID < sources[j].ProjectID })
	doc := indexDocument{Schema: "denova.trajectory.index.v1", Outcomes: Scheme + "outcomes"}
	for _, source := range sources {
		if err := ctx.Err(); err != nil {
			return agenttools.ReadResult{}, err
		}
		entry := projectIndex{Source: source, Sessions: []session.SessionMeta{}, Runs: []agentrun.RunTraceSummary{}}
		dir := sessionDir(source.StateRoot)
		if _, statErr := os.Stat(dir); statErr == nil {
			if store, openErr := session.NewStore(dir); openErr != nil {
				doc.addProjectIssue(ctx, source, "sessions", "Session trajectories are unavailable for this Project", openErr)
			} else {
				listed, listErr := store.List("")
				if closeErr := store.Close(); closeErr != nil {
					slog.WarnContext(ctx, "[trajectory] Project trajectory store close failed", "project_id", source.ProjectID, "component", "sessions", "error", closeErr)
				}
				if listErr != nil {
					doc.addProjectIssue(ctx, source, "sessions", "Session trajectories are unavailable for this Project", listErr)
				} else {
					entry.Sessions = listed
				}
			}
		} else if !errors.Is(statErr, fs.ErrNotExist) {
			doc.addProjectIssue(ctx, source, "sessions", "Session trajectories are unavailable for this Project", statErr)
		}
		sort.Slice(entry.Sessions, func(i, j int) bool { return entry.Sessions[i].UpdatedAt.After(entry.Sessions[j].UpdatedAt) })
		if runs, listErr := agentrun.ListRunTraces(agentrun.TraceLocation{Workspace: source.Workspace, StateRoot: source.StateRoot}, limit); listErr != nil {
			doc.addProjectIssue(ctx, source, "runs", "Run trajectories are unavailable for this Project", listErr)
		} else {
			for i := range runs {
				runs[i].Path = ""
			}
			entry.Runs = runs
		}
		doc.Projects = append(doc.Projects, entry)
	}
	doc.Projects = limitProjectIndexEntries(doc.Projects, limit)
	return jsonResult(resource, "trajectory_index", doc)
}

func (doc *indexDocument) addProjectIssue(ctx context.Context, source Source, component, message string, err error) {
	slog.WarnContext(ctx, "[trajectory] Project trajectory index read failed", "project_id", source.ProjectID, "component", component, "error", err)
	doc.Issues = append(doc.Issues, indexIssue{ProjectID: source.ProjectID, ProjectName: source.Name, Message: message})
}

func limitProjectIndexEntries(projects []projectIndex, limit int) []projectIndex {
	type entryRef struct {
		projectIdx, entryIdx int
		isRun                bool
		ts                   time.Time
		id                   string
	}
	limited := make([]projectIndex, len(projects))
	var entries []entryRef
	for pi, p := range projects {
		limited[pi] = projectIndex{Source: p.Source, Sessions: []session.SessionMeta{}, Runs: []agentrun.RunTraceSummary{}}
		for ei, s := range p.Sessions {
			entries = append(entries, entryRef{pi, ei, false, s.UpdatedAt, s.ID})
		}
		for ei, r := range p.Runs {
			entries = append(entries, entryRef{pi, ei, true, r.CreatedAt, r.ID})
		}
	}
	sort.Slice(entries, func(i, j int) bool {
		l, r := entries[i], entries[j]
		if !l.ts.Equal(r.ts) {
			return l.ts.After(r.ts)
		}
		if lp, rp := projects[l.projectIdx].Source.ProjectID, projects[r.projectIdx].Source.ProjectID; lp != rp {
			return lp < rp
		}
		if l.isRun != r.isRun {
			return !l.isRun
		}
		return l.id < r.id
	})
	if len(entries) > limit {
		entries = entries[:limit]
	}
	for _, e := range entries {
		if !e.isRun {
			limited[e.projectIdx].Sessions = append(limited[e.projectIdx].Sessions, projects[e.projectIdx].Sessions[e.entryIdx])
		} else {
			limited[e.projectIdx].Runs = append(limited[e.projectIdx].Runs, projects[e.projectIdx].Runs[e.entryIdx])
		}
	}
	return limited
}

func (catalog Catalog) readOutcomes(resource string, limit int) (agenttools.ReadResult, error) {
	if catalog.Outcomes == nil {
		return jsonResult(resource, "trajectory_outcomes", []Outcome{})
	}
	outcomes, err := catalog.Outcomes.List(limit)
	if err != nil {
		return agenttools.ReadResult{}, err
	}
	return jsonResult(resource, "trajectory_outcomes", outcomes)
}

func (catalog Catalog) readSessionResource(ctx context.Context, resource string, source Source, sessionID string, input readInput, limit int) (agenttools.ReadResult, error) {
	offset := max(1, input.Offset)
	if offset > math.MaxInt-limit {
		return agenttools.ReadResult{}, errors.New("trajectory offset is too large")
	}
	dir := sessionDir(source.StateRoot)
	if _, err := os.Stat(dir); err != nil {
		return agenttools.ReadResult{}, err
	}
	store, err := session.NewStore(dir)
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
	lines := make([]string, 0, limit)
	if offset == 1 {
		line, err := marshalRedactedJSONLine(sessionResourceManifest{
			Schema: "denova.trajectory.session.v2", Type: "session_summary", Project: source, SessionID: sessionID,
			LineFormat: "Chronological history entries follow. Null lines omit private reasoning while preserving history positions.",
		}, source)
		if err != nil {
			return agenttools.ReadResult{}, err
		}
		lines = append(lines, line)
	}
	from := min(max(0, start-page.NextBefore), len(page.Entries))
	for _, entry := range page.Entries[from:] {
		if err := ctx.Err(); err != nil {
			return agenttools.ReadResult{}, err
		}
		var value any = entry
		if entry.Role == "thinking" {
			value = nil
		}
		line, err := marshalRedactedJSONLine(value, source)
		if err != nil {
			return agenttools.ReadResult{}, err
		}
		lines = append(lines, line)
	}
	return trajectoryLineResult(resource, "trajectory_session", input, lines, page.Total+1)
}

func (catalog Catalog) source(ctx context.Context, projectID string) (Source, error) {
	sources, err := catalog.Sources(ctx)
	if err != nil {
		return Source{}, err
	}
	for _, s := range sources {
		if s.ProjectID == projectID {
			return s, nil
		}
	}
	return Source{}, fs.ErrNotExist
}

func jsonResult(resource, kind string, value any) (agenttools.ReadResult, error) {
	encoded, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return agenttools.ReadResult{}, err
	}
	return agenttools.ReadResult{Path: resource, Kind: kind, Content: string(encoded), Total: len(encoded)}, nil
}

func trajectoryLineResult(resource, kind string, input readInput, lines []string, total int) (agenttools.ReadResult, error) {
	offset := max(1, input.Offset)
	if input.ByteOffset != 0 {
		if input.ByteOffset < 0 || len(lines) == 0 || input.ByteOffset >= len(lines[0]) || !utf8.ValidString(lines[0][input.ByteOffset:]) {
			return agenttools.ReadResult{}, errors.New("trajectory byte_offset must point inside the selected line at a UTF-8 boundary")
		}
		lines[0] = lines[0][input.ByteOffset:]
	}
	truncated := offset-1+len(lines) < total
	nextOffset := 0
	if truncated {
		nextOffset = offset + len(lines)
	}
	return agenttools.ReadResult{
		Path: resource, Kind: kind, Content: strings.Join(lines, ""),
		Offset: offset, ByteOffset: input.ByteOffset, Limit: len(lines), Total: total, Unit: "lines",
		Truncated: truncated, NextOffset: nextOffset,
	}, nil
}

func marshalJSONLine(value any) (string, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	return string(encoded) + "\n", nil
}

func marshalRedactedJSONLine(value any, source Source) (string, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	var doc any
	if err := json.Unmarshal(encoded, &doc); err != nil {
		return "", err
	}
	return marshalJSONLine(redactTrajectoryValue(doc, source))
}

func redactTrajectoryValue(value any, source Source) any {
	return newTrajectoryRedactor(source).redact(value)
}

type trajectoryRedactor struct{ privateRoots []string }

func newTrajectoryRedactor(source Source) trajectoryRedactor {
	privateRoots := make([]string, 0, 6)
	for _, root := range []string{source.StateRoot, source.Workspace} {
		root = strings.TrimSpace(root)
		cleaned := filepath.Clean(root)
		if root == "" || filepath.Dir(cleaned) == cleaned {
			continue
		}
		for _, c := range []string{root, cleaned, filepath.ToSlash(cleaned), strings.ReplaceAll(cleaned, "/", `\`)} {
			if c != "" && !containsFold(privateRoots, c) {
				privateRoots = append(privateRoots, c)
			}
		}
	}
	sort.Slice(privateRoots, func(i, j int) bool { return len(privateRoots[i]) > len(privateRoots[j]) })
	return trajectoryRedactor{privateRoots: privateRoots}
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

func containsFold(values []string, target string) bool {
	for _, v := range values {
		if strings.EqualFold(v, target) {
			return true
		}
	}
	return false
}

func replaceAllFold(value, old, replacement string) string {
	if old == "" {
		return value
	}
	lowerOld := strings.ToLower(old)
	for {
		idx := strings.Index(strings.ToLower(value), lowerOld)
		if idx < 0 {
			return value
		}
		value = value[:idx] + replacement + value[idx+len(old):]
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
