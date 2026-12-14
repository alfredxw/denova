package builtin

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

// GlobRequest describes one bounded local filesystem path discovery call.
type GlobRequest struct {
	Paths     []string
	Hidden    bool
	Gitignore bool
	Limit     int
	Cursor    string
}

// GrepRequest describes one bounded structured ripgrep search.
type GrepRequest struct {
	Pattern      string   `json:"pattern"`
	Paths        []string `json:"paths,omitempty"`
	Glob         string   `json:"glob,omitempty"`
	Type         string   `json:"type,omitempty"`
	IgnoreCase   bool     `json:"ignore_case,omitempty"`
	FixedStrings bool     `json:"fixed_strings,omitempty"`
	Context      int      `json:"context,omitempty"`
	OutputMode   string   `json:"output_mode,omitempty"`
	Hidden       bool     `json:"hidden,omitempty"`
	Gitignore    bool     `json:"gitignore,omitempty"`
	Limit        int      `json:"limit,omitempty"`
	Cursor       string   `json:"cursor,omitempty"`
}

// SearchResult is shared by glob and grep without leaking local process
// details into the model-visible interface.
type SearchResult struct {
	Entries    []string
	Truncated  bool
	NextCursor string
	Warnings   []string
}

// GlobSearcher is the reusable local path-discovery seam.
type GlobSearcher interface {
	Identity() agentschema.CapabilityIdentity
	Glob(context.Context, GlobRequest) (SearchResult, error)
}

// GrepSearcher is the reusable local text-search seam.
type GrepSearcher interface {
	Identity() agentschema.CapabilityIdentity
	Grep(context.Context, GrepRequest) (SearchResult, error)
}

// Searcher composes both search capabilities for hosts that expose one
// workspace adapter.
type Searcher interface {
	GlobSearcher
	GrepSearcher
}

type globInput struct {
	Paths     []string `json:"paths,omitempty" jsonschema:"minItems=1" jsonschema_description:"Project-relative or absolute local files, directories, or glob patterns. Omit to discover from the current Project root."`
	Hidden    *bool    `json:"hidden,omitempty" jsonschema_description:"Include dot-prefixed paths; defaults to true."`
	Gitignore *bool    `json:"gitignore,omitempty" jsonschema_description:"Respect .gitignore rules; defaults to true."`
	Limit     int      `json:"limit,omitempty" jsonschema:"minimum=1" jsonschema_description:"Maximum returned paths; defaults to the filesystem search policy."`
	Cursor    string   `json:"cursor,omitempty" jsonschema_description:"Opaque continuation cursor returned by an earlier identical glob call."`
}

// Glob defines multi-path local filesystem discovery.
func Glob(searcher GlobSearcher, options ...DefinitionOption) (agenttool.ToolDefinition, error) {
	if searcher == nil {
		return agenttool.ToolDefinition{}, errors.New("glob GlobSearcher is nil")
	}
	if err := validateAdapterIdentity("glob Searcher", searcher.Identity()); err != nil {
		return agenttool.ToolDefinition{}, err
	}
	descriptor := readDescriptor(options...)
	descriptor.ResultRecoveryKind = agentschema.ToolResultRecoveryRerun
	tool, err := agenttool.InferTool("glob", `Find local files or directories by path. Relative paths use the current Project; absolute paths may identify other local locations and remain subject to permission. A call may include several files, directories, or glob patterns; results are de-duplicated and bounded. Use read on a directory when you need its structure.`, func(ctx context.Context, input globInput) (agentschema.ToolResult, error) {
		request := normalizeGlobRequest(GlobRequest{
			Paths: input.Paths, Hidden: boolDefault(input.Hidden, true),
			Gitignore: boolDefault(input.Gitignore, true), Limit: input.Limit, Cursor: input.Cursor,
		})
		result, err := searcher.Glob(ctx, request)
		if err != nil {
			return agentschema.ToolResult{}, err
		}
		return searchToolResult("glob", result, descriptor.MaxResultBytes, func(returned int) (string, error) {
			if returned <= 0 || returned > len(result.Entries) {
				return "", nil
			}
			return encodeGlobCursor(result.Entries[returned-1], request)
		})
	})
	return agenttool.ToolDefinition{
		Tool: tool, Descriptor: descriptor,
		ImplementationIdentity: toolsetIdentity("tools.glob", searcher.Identity()),
	}, err
}

type grepInput struct {
	Pattern      string   `json:"pattern" jsonschema:"minLength=1,maxLength=8192" jsonschema_description:"Regular expression pattern to search for (or literal text when fixed_strings is true)."`
	Path         string   `json:"path,omitempty" jsonschema_description:"Optional single Project-relative or absolute file or directory path to search."`
	Paths        []string `json:"paths,omitempty" jsonschema_description:"Optional list of Project-relative or absolute file or directory paths to search. Defaults to the current Project root."`
	Glob         string   `json:"glob,omitempty" jsonschema_description:"Optional ripgrep file glob filter, e.g. '*.go', '*.md', or '!*.test.ts'."`
	Type         string   `json:"type,omitempty" jsonschema_description:"Optional ripgrep file type filter, e.g. 'go', 'ts', 'md'."`
	IgnoreCase   bool     `json:"ignore_case,omitempty" jsonschema_description:"Perform case-insensitive matching."`
	FixedStrings bool     `json:"fixed_strings,omitempty" jsonschema_description:"Treat pattern as a literal string rather than a regular expression."`
	Context      int      `json:"context,omitempty" jsonschema:"minimum=0,maximum=20" jsonschema_description:"Lines of surrounding context before and after each match (content mode only)."`
	OutputMode   string   `json:"output_mode,omitempty" jsonschema:"enum=content,enum=files_with_matches,enum=count" jsonschema_description:"Output format: 'content' (default, file:line:text), 'files_with_matches' (paths only), or 'count' (match count per file)."`
	Hidden       bool     `json:"hidden,omitempty" jsonschema_description:"Include dot-prefixed hidden files; defaults to false."`
	Gitignore    *bool    `json:"gitignore,omitempty" jsonschema_description:"Respect .gitignore rules; defaults to true."`
	Limit        int      `json:"limit,omitempty" jsonschema:"minimum=1" jsonschema_description:"Maximum returned entries; defaults to the filesystem search policy."`
	Description  string   `json:"description,omitempty" jsonschema:"maxLength=256" jsonschema_description:"Brief user-facing search intent in the same language as the user's current input."`
	Cursor       string   `json:"cursor,omitempty" jsonschema:"maxLength=8192" jsonschema_description:"Opaque next_cursor returned by an earlier identical grep call."`
}

func (input grepInput) toRequest() GrepRequest {
	paths := make([]string, 0, len(input.Paths)+1)
	if trimmed := strings.TrimSpace(input.Path); trimmed != "" {
		paths = append(paths, trimmed)
	}
	paths = append(paths, input.Paths...)
	return normalizeGrepRequest(GrepRequest{
		Pattern:      input.Pattern,
		Paths:        paths,
		Glob:         input.Glob,
		Type:         input.Type,
		IgnoreCase:   input.IgnoreCase,
		FixedStrings: input.FixedStrings,
		Context:      input.Context,
		OutputMode:   input.OutputMode,
		Hidden:       input.Hidden,
		Gitignore:    boolDefault(input.Gitignore, true),
		Limit:        input.Limit,
		Cursor:       input.Cursor,
	})
}

const grepToolContractVersion = 4

// Grep defines bounded local text search using structured ripgrep parameters.
func Grep(searcher GrepSearcher, options ...DefinitionOption) (agenttool.ToolDefinition, error) {
	if searcher == nil {
		return agenttool.ToolDefinition{}, errors.New("grep GrepSearcher is nil")
	}
	if err := validateAdapterIdentity("grep Searcher", searcher.Identity()); err != nil {
		return agenttool.ToolDefinition{}, err
	}
	descriptor := readDescriptor(options...)
	descriptor.ResultRecoveryKind = agentschema.ToolResultRecoveryRerun
	descriptor.Presentation = agenttool.UniformToolPresentation(agenttool.ToolPresentationSearch)
	tool, err := agenttool.InferTool("grep", `Search local text with ripgrep using structured parameters. Relative paths use the current Project; absolute local paths remain subject to permission. Results are deterministic and bounded; continue a partial result with next_cursor.`, func(ctx context.Context, input grepInput) (agentschema.ToolResult, error) {
		request := input.toRequest()
		result, err := searcher.Grep(ctx, request)
		if err != nil {
			return agentschema.ToolResult{}, err
		}
		state, fingerprint, err := grepProjectionCursor(request, result)
		if err != nil {
			return agentschema.ToolResult{}, err
		}
		return searchToolResult("grep", result, descriptor.MaxResultBytes, func(returned int) (string, error) {
			if fingerprint == "" {
				fingerprint = grepRequestFingerprint(request)
			}
			next := grepCursorState{
				Offset: state.Offset + returned,
				Prefix: advanceGrepPrefix(state.Prefix, result.Entries[:returned]),
			}
			return encodeGrepCursorFingerprint(next, fingerprint)
		})
	})
	return agenttool.ToolDefinition{
		Tool: tool, Descriptor: descriptor,
		ImplementationIdentity: toolsetIdentity("tools.grep", struct {
			Contract int
			Searcher agentschema.CapabilityIdentity
		}{Contract: grepToolContractVersion, Searcher: searcher.Identity()}),
	}, err
}

type searchEnvelope struct {
	Schema   string          `json:"schema"`
	Status   string          `json:"status"`
	Source   searchSource    `json:"source"`
	Limits   searchLimits    `json:"limits"`
	Warnings []string        `json:"warnings,omitempty"`
	Recovery *searchRecovery `json:"recovery,omitempty"`
}

type searchSource struct {
	Kind string `json:"kind"`
}

type searchLimits struct {
	Returned   int    `json:"returned"`
	Unit       string `json:"unit"`
	Truncated  bool   `json:"truncated"`
	NextCursor string `json:"next_cursor,omitempty"`
}

type searchRecovery struct {
	Retryable  bool   `json:"retryable"`
	Suggestion string `json:"suggestion"`
}

func searchToolResult(
	kind string,
	result SearchResult,
	maxResultBytes int,
	continuation func(int) (string, error),
) (agentschema.ToolResult, error) {
	build := func(visible int) (agentschema.ToolResult, error) {
		truncated := result.Truncated || visible < len(result.Entries)
		nextCursor := result.NextCursor
		if truncated && continuation != nil {
			var err error
			nextCursor, err = continuation(visible)
			if err != nil {
				return agentschema.ToolResult{}, fmt.Errorf("encode %s continuation: %w", kind, err)
			}
		} else if visible < len(result.Entries) {
			nextCursor = ""
		}
		status := "success"
		unit := "output_entries"
		if kind == "glob" {
			unit = "paths"
		}
		limits := searchLimits{Returned: visible, Unit: unit, Truncated: truncated, NextCursor: nextCursor}
		var recovery *searchRecovery
		if truncated {
			status = "partial"
			recovery = &searchRecovery{
				Retryable:  true,
				Suggestion: "Use next_cursor when present, otherwise narrow the search scope.",
			}
		}
		metadata := searchEnvelope{
			Schema: "workspace.search.v1", Status: status,
			Source: searchSource{Kind: kind}, Limits: limits,
			Warnings: result.Warnings, Recovery: recovery,
		}
		encoded, err := json.Marshal(metadata)
		if err != nil {
			return agentschema.ToolResult{}, fmt.Errorf("serialize %s result: %w", kind, err)
		}
		content := string(encoded)
		if visible > 0 {
			content += "\n" + strings.Join(result.Entries[:visible], "\n")
		}
		return agentschema.ToolResult{
			ModelContent: content, DisplayContent: content, Details: encoded,
			Status: agentschema.ToolResultSuccess,
		}, nil
	}
	full, err := build(len(result.Entries))
	if err != nil {
		return agentschema.ToolResult{}, err
	}
	if len(full.ModelContent) <= maxResultBytes && len(full.Details) <= maxResultBytes {
		return full, nil
	}
	low, high := 0, len(result.Entries)-1
	bestVisible := -1
	var best agentschema.ToolResult
	for low <= high {
		middle := low + (high-low)/2
		candidate, err := build(middle)
		if err != nil {
			return agentschema.ToolResult{}, err
		}
		if len(candidate.ModelContent) <= maxResultBytes && len(candidate.Details) <= maxResultBytes {
			best, bestVisible = candidate, middle
			low = middle + 1
		} else {
			high = middle - 1
		}
	}
	if bestVisible < 0 {
		return agentschema.ToolResult{}, fmt.Errorf("%s result metadata exceeds the %d-byte result limit", kind, maxResultBytes)
	}
	if len(result.Entries) > 0 && bestVisible == 0 {
		return agentschema.ToolResult{}, fmt.Errorf("%s result leaves no room for one complete entry within the %d-byte result limit", kind, maxResultBytes)
	}
	return best, nil
}

func boolDefault(value *bool, fallback bool) bool {
	if value == nil {
		return fallback
	}
	return *value
}

type grepCursor struct {
	Version     int    `json:"v"`
	Offset      int    `json:"o"`
	Fingerprint string `json:"f"`
	Prefix      string `json:"p,omitempty"`
}

type grepCursorState struct {
	Offset int
	Prefix string
}

type globCursor struct {
	Version     int    `json:"v"`
	After       string `json:"after"`
	Fingerprint string `json:"f"`
}

func encodeGlobCursor(after string, request GlobRequest) (string, error) {
	cursor := globCursor{Version: 1, After: after, Fingerprint: globRequestFingerprint(request)}
	encoded, err := json.Marshal(cursor)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(encoded), nil
}

func decodeGlobCursor(value string, request GlobRequest) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", nil
	}
	decoded, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		return "", errors.New("glob cursor is invalid")
	}
	var cursor globCursor
	if err := json.Unmarshal(decoded, &cursor); err != nil || cursor.Version != 1 || strings.TrimSpace(cursor.After) == "" {
		return "", errors.New("glob cursor is invalid")
	}
	if cursor.Fingerprint != globRequestFingerprint(request) {
		return "", errors.New("glob cursor does not belong to this query")
	}
	return cursor.After, nil
}

func globRequestFingerprint(request GlobRequest) string {
	request.Cursor = ""
	request.Limit = 0
	encoded, _ := json.Marshal(request)
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:16])
}

func encodeGrepCursor(state grepCursorState, request GrepRequest) (string, error) {
	return encodeGrepCursorFingerprint(state, grepRequestFingerprint(request))
}

func encodeGrepCursorFingerprint(state grepCursorState, fingerprint string) (string, error) {
	cursor := grepCursor{
		Version: 4, Offset: state.Offset, Prefix: state.Prefix,
		Fingerprint: fingerprint,
	}
	encoded, err := json.Marshal(cursor)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(encoded), nil
}

func decodeGrepCursor(value string, request GrepRequest) (grepCursorState, error) {
	return decodeGrepCursorFingerprint(value, grepRequestFingerprint(request))
}

func decodeGrepCursorFingerprint(value, fingerprint string) (grepCursorState, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return grepCursorState{}, nil
	}
	cursor, err := parseGrepCursor(value)
	if err != nil {
		return grepCursorState{}, err
	}
	if cursor.Fingerprint != fingerprint {
		return grepCursorState{}, errors.New("grep cursor does not belong to this query")
	}
	return grepCursorState{Offset: cursor.Offset, Prefix: cursor.Prefix}, nil
}

func parseGrepCursor(value string) (grepCursor, error) {
	decoded, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		return grepCursor{}, errors.New("grep cursor is invalid")
	}
	var cursor grepCursor
	if err := json.Unmarshal(decoded, &cursor); err != nil || cursor.Version != 4 || cursor.Offset < 0 || strings.TrimSpace(cursor.Fingerprint) == "" ||
		(cursor.Offset == 0 && cursor.Prefix != "") || (cursor.Offset > 0 && cursor.Prefix == "") {
		return grepCursor{}, errors.New("grep cursor is invalid")
	}
	return cursor, nil
}

func grepProjectionCursor(request GrepRequest, result SearchResult) (grepCursorState, string, error) {
	state := grepCursorState{}
	fingerprint := ""
	if strings.TrimSpace(request.Cursor) != "" {
		cursor, err := parseGrepCursor(strings.TrimSpace(request.Cursor))
		if err != nil {
			return grepCursorState{}, "", err
		}
		state = grepCursorState{Offset: cursor.Offset, Prefix: cursor.Prefix}
		fingerprint = cursor.Fingerprint
	}
	if strings.TrimSpace(result.NextCursor) != "" {
		cursor, err := parseGrepCursor(strings.TrimSpace(result.NextCursor))
		if err != nil {
			return grepCursorState{}, "", fmt.Errorf("grep searcher returned an invalid next cursor: %w", err)
		}
		if fingerprint != "" && fingerprint != cursor.Fingerprint {
			return grepCursorState{}, "", errors.New("grep searcher changed cursor identity within one query")
		}
		fingerprint = cursor.Fingerprint
	}
	return state, fingerprint, nil
}

func grepRequestFingerprint(request GrepRequest) string {
	request.Cursor = ""
	request.Limit = 0
	encoded, _ := json.Marshal(struct {
		Contract int         `json:"contract"`
		Request  GrepRequest `json:"request"`
	}{Contract: grepToolContractVersion, Request: request})
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:16])
}

func advanceGrepPrefix(prefix string, entries []string) string {
	for _, entry := range entries {
		hash := sha256.New()
		_, _ = fmt.Fprintf(hash, "denova-grep-prefix-v1\x00%s\x00%d:", prefix, len(entry))
		_, _ = hash.Write([]byte(entry))
		prefix = hex.EncodeToString(hash.Sum(nil)[:16])
	}
	return prefix
}
