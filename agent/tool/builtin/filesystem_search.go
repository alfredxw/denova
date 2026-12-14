package builtin

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
	"github.com/bmatcuk/doublestar/v4"
)

type GlobRequest struct {
	Paths     []string
	Hidden    bool
	Gitignore bool
	Limit     int
	Cursor    string
}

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

type SearchResult struct {
	Entries    []string
	Truncated  bool
	NextCursor string
	Warnings   []string
}

type GlobSearcher interface {
	Identity() agentschema.CapabilityIdentity
	Glob(context.Context, GlobRequest) (SearchResult, error)
}

type GrepSearcher interface {
	Identity() agentschema.CapabilityIdentity
	Grep(context.Context, GrepRequest) (SearchResult, error)
}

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

func Glob(searcher GlobSearcher, options ...DefinitionOption) (agenttool.ToolDefinition, error) {
	if searcher == nil {
		return agenttool.ToolDefinition{}, errors.New("glob GlobSearcher is nil")
	}
	if err := validateAdapterIdentity("glob Searcher", searcher.Identity()); err != nil {
		return agenttool.ToolDefinition{}, err
	}
	desc := readDescriptor(options...)
	desc.ResultRecoveryKind = agentschema.ToolResultRecoveryRerun
	tool, err := agenttool.InferTool("glob", `Find local files or directories by path. Relative paths use the current Project; absolute paths may identify other local locations and remain subject to permission. A call may include several files, directories, or glob patterns; results are de-duplicated and bounded. Use read on a directory when you need its structure.`, func(ctx context.Context, in globInput) (agentschema.ToolResult, error) {
		res, err := searcher.Glob(ctx, normalizeGlobRequest(GlobRequest{
			Paths: in.Paths, Hidden: boolDefault(in.Hidden, true), Gitignore: boolDefault(in.Gitignore, true), Limit: in.Limit, Cursor: in.Cursor,
		}))
		if err != nil {
			return agentschema.ToolResult{}, err
		}
		return searchToolResult("glob", res, desc.MaxResultBytes, func(returned int) (string, error) {
			if returned <= 0 || returned > len(res.Entries) {
				return "", nil
			}
			return res.Entries[returned-1], nil
		})
	})
	return agenttool.ToolDefinition{Tool: tool, Descriptor: desc, ImplementationIdentity: toolsetIdentity("tools.glob", searcher.Identity())}, err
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

func (in grepInput) toRequest() GrepRequest {
	paths := make([]string, 0, len(in.Paths)+1)
	if t := strings.TrimSpace(in.Path); t != "" {
		paths = append(paths, t)
	}
	paths = append(paths, in.Paths...)
	return normalizeGrepRequest(GrepRequest{
		Pattern: in.Pattern, Paths: paths, Glob: in.Glob, Type: in.Type, IgnoreCase: in.IgnoreCase,
		FixedStrings: in.FixedStrings, Context: in.Context, OutputMode: in.OutputMode,
		Hidden: in.Hidden, Gitignore: boolDefault(in.Gitignore, true), Limit: in.Limit, Cursor: in.Cursor,
	})
}

const grepToolContractVersion = 4

func Grep(searcher GrepSearcher, options ...DefinitionOption) (agenttool.ToolDefinition, error) {
	if searcher == nil {
		return agenttool.ToolDefinition{}, errors.New("grep GrepSearcher is nil")
	}
	if err := validateAdapterIdentity("grep Searcher", searcher.Identity()); err != nil {
		return agenttool.ToolDefinition{}, err
	}
	desc := readDescriptor(options...)
	desc.ResultRecoveryKind = agentschema.ToolResultRecoveryRerun
	desc.Presentation = agenttool.UniformToolPresentation(agenttool.ToolPresentationSearch)
	tool, err := agenttool.InferTool("grep", `Search local text with ripgrep using structured parameters. Relative paths use the current Project; absolute local paths remain subject to permission. Results are deterministic and bounded; continue a partial result with next_cursor.`, func(ctx context.Context, in grepInput) (agentschema.ToolResult, error) {
		req := in.toRequest()
		res, err := searcher.Grep(ctx, req)
		if err != nil {
			return agentschema.ToolResult{}, err
		}
		st, fp, err := grepProjectionCursor(req, res)
		if err != nil {
			return agentschema.ToolResult{}, err
		}
		return searchToolResult("grep", res, desc.MaxResultBytes, func(returned int) (string, error) {
			if fp == "" {
				fp = grepRequestFingerprint(req)
			}
			return encodeGrepCursorFingerprint(grepCursorState{Offset: st.Offset + returned, Prefix: advanceGrepPrefix(st.Prefix, res.Entries[:returned])}, fp)
		})
	})
	return agenttool.ToolDefinition{
		Tool: tool, Descriptor: desc,
		ImplementationIdentity: toolsetIdentity("tools.grep", struct {
			Contract int
			Searcher agentschema.CapabilityIdentity
		}{grepToolContractVersion, searcher.Identity()}),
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
type searchSource struct{ Kind string `json:"kind"` }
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

func searchToolResult(kind string, result SearchResult, maxResultBytes int, continuation func(int) (string, error)) (agentschema.ToolResult, error) {
	unit := "output_entries"
	if kind == "glob" {
		unit = "paths"
	}
	res, best, err := fitToolResultBudget(len(result.Entries), maxResultBytes, func(visible int) (agentschema.ToolResult, error) {
		truncated := result.Truncated || visible < len(result.Entries)
		nextCursor := result.NextCursor
		if truncated && continuation != nil {
			var cerr error
			if nextCursor, cerr = continuation(visible); cerr != nil {
				return agentschema.ToolResult{}, fmt.Errorf("encode %s continuation: %w", kind, cerr)
			}
		} else if visible < len(result.Entries) {
			nextCursor = ""
		}
		status, rec := "success", (*searchRecovery)(nil)
		if truncated {
			status = "partial"
			rec = &searchRecovery{Retryable: true, Suggestion: "Use next_cursor when present, otherwise narrow the search scope."}
		}
		enc, err := json.Marshal(searchEnvelope{
			Schema: "workspace.search.v1", Status: status, Source: searchSource{Kind: kind},
			Limits: searchLimits{Returned: visible, Unit: unit, Truncated: truncated, NextCursor: nextCursor},
			Warnings: result.Warnings, Recovery: rec,
		})
		if err != nil {
			return agentschema.ToolResult{}, fmt.Errorf("serialize %s result: %w", kind, err)
		}
		content := string(enc)
		if visible > 0 {
			content += "\n" + strings.Join(result.Entries[:visible], "\n")
		}
		return agentschema.ToolResult{ModelContent: content, DisplayContent: content, Details: enc, Status: agentschema.ToolResultSuccess}, nil
	})
	if err != nil {
		return agentschema.ToolResult{}, err
	}
	if best < 0 {
		return agentschema.ToolResult{}, fmt.Errorf("%s result metadata exceeds the %d-byte result limit", kind, maxResultBytes)
	}
	if len(result.Entries) > 0 && best == 0 {
		return agentschema.ToolResult{}, fmt.Errorf("%s result leaves no room for one complete entry within the %d-byte result limit", kind, maxResultBytes)
	}
	return res, nil
}

func boolDefault(v *bool, fallback bool) bool {
	if v == nil {
		return fallback
	}
	return *v
}

// --- Ripgrep process streaming & diagnostics ---

type processDiagnostic struct {
	content string
	err     error
}

func readProcessDiagnostics(reader io.Reader, limit int) <-chan processDiagnostic {
	ch := make(chan processDiagnostic, 1)
	go func() {
		var d processDiagnostic
		defer func() {
			if r := recover(); r != nil {
				d.err = fmt.Errorf("read process diagnostics panic: %v\n%s", r, debug.Stack())
			}
			ch <- d
		}()
		d.content, _, d.err = readBoundedProcessOutput(reader, limit)
	}()
	return ch
}

func readBoundedProcessOutput(reader io.Reader, limit int) (string, bool, error) {
	data, err := io.ReadAll(&io.LimitedReader{R: reader, N: int64(limit + 1)})
	if err != nil {
		return "", false, err
	}
	truncated := len(data) > limit
	content := strings.ToValidUTF8(string(data), "\uFFFD")
	if len(content) > limit {
		content, truncated = truncateUTF8(content, limit), true
	}
	_, err = io.Copy(io.Discard, reader)
	return content, truncated, err
}

// streamRipgrep executes rg in dir, delimiting stdout by delim, and calls onRecord.
// Returning stop=true cleanly stops early; returning err aborts with error.
func (ws *LocalWorkspace) streamRipgrep(ctx context.Context, dir string, args []string, delim byte, maxBytes int, onRecord func(string) (bool, error)) (bool, error) {
	cmd := exec.CommandContext(ctx, ws.ripgrepExecutable, args...)
	cmd.Dir = dir
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return false, fmt.Errorf("create ripgrep stdout: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = stdout.Close()
		return false, fmt.Errorf("create ripgrep stderr: %w", err)
	}
	diagCh := readProcessDiagnostics(stderr, maxBytes)
	if err := cmd.Start(); err != nil {
		_ = stdout.Close()
		_ = stderr.Close()
		<-diagCh
		return false, fmt.Errorf("start ripgrep: %w", err)
	}
	stopped, reader := false, bufio.NewReaderSize(stdout, 64*1024)
	var loopErr error
	for {
		if err := contextError(ctx); err != nil {
			loopErr = err
			_ = cmd.Process.Kill()
			break
		}
		rec, rerr := reader.ReadString(delim)
		if len(rec) > 0 {
			rec = strings.TrimSuffix(rec, string(delim))
			if delim == '\n' {
				rec = strings.TrimSuffix(rec, "\r")
			}
			if !utf8.ValidString(rec) {
				loopErr = errors.New("ripgrep encountered non-UTF-8 output")
				_ = cmd.Process.Kill()
				break
			}
			stop, cbErr := onRecord(rec)
			if cbErr != nil {
				loopErr = cbErr
				_ = cmd.Process.Kill()
				break
			}
			if stop {
				stopped = true
				_ = cmd.Process.Kill()
				break
			}
		}
		if rerr != nil {
			if !errors.Is(rerr, io.EOF) {
				loopErr = fmt.Errorf("read ripgrep output: %w", rerr)
				_ = cmd.Process.Kill()
			}
			break
		}
	}
	_ = stdout.Close()
	diag := <-diagCh
	waitErr := cmd.Wait()
	if loopErr != nil {
		return false, loopErr
	}
	if stopped {
		return true, nil
	}
	if diag.err != nil {
		return false, diag.err
	}
	if waitErr != nil {
		var exitErr *exec.ExitError
		if !errors.As(waitErr, &exitErr) || exitErr.ExitCode() != 1 {
			return false, fmt.Errorf("ripgrep failed at %s: %s", filepath.ToSlash(dir), boundedString(diag.content, maxBytes))
		}
	}
	return false, nil
}

// --- LocalWorkspace.Glob ---

type globTargetKind uint8

const (
	globTargetPattern globTargetKind = iota
	globTargetFile
	globTargetDirectory
)

type globTarget struct {
	kind  globTargetKind
	value string
	grant *FilesystemReadGrant
}
type globDomain struct {
	root     string
	identity os.FileInfo
	project  bool
	targets  []globTarget
}

func (ws *LocalWorkspace) Glob(ctx context.Context, req GlobRequest) (SearchResult, error) {
	if ws == nil || ws.Root() == "" {
		return SearchResult{}, errors.New("workspace is not configured")
	}
	limits := ws.Limits()
	req = normalizeGlobRequest(req)
	limit := req.Limit
	if limit <= 0 {
		limit = limits.DefaultDirectoryItems
	}
	after := strings.TrimSpace(req.Cursor)
	domains, warnings, _, err := ws.globDomains(req.Paths)
	if err != nil {
		return SearchResult{}, err
	}
	capLimit := min(limit, limits.MaxResultBytes)
	if capLimit < limits.MaxResultBytes {
		capLimit++
	}
	capLimit = min(capLimit, maxFilesystemScanEntries)
	matches := make([]string, 0, min(capLimit, limits.DefaultDirectoryItems))
	seenDirs := make(map[string]struct{})
	eligible := 0
	add := func(cand string) {
		if strings.HasSuffix(cand, "/") {
			if _, ok := seenDirs[cand]; ok {
				return
			}
			seenDirs[cand] = struct{}{}
		}
		if cand <= after {
			return
		}
		eligible++
		idx := sort.SearchStrings(matches, cand)
		if idx < len(matches) && matches[idx] == cand {
			eligible--
			return
		}
		if idx >= capLimit {
			return
		}
		matches = append(matches, "")
		copy(matches[idx+1:], matches[idx:])
		matches[idx] = cand
		if len(matches) > capLimit {
			matches = matches[:capLimit]
		}
	}
	for _, dom := range domains {
		if !dom.project {
			for _, t := range dom.targets {
				if t.kind == globTargetDirectory && t.value == "." {
					add(dom.display("./"))
					break
				}
			}
		}
		if err := verifyFilesystemRoot(dom.root, dom.identity); err != nil {
			return SearchResult{}, err
		}
		args := []string{"--files", "--null", "--no-config", "--no-messages", "--no-require-git", "--no-ignore-global", "--no-ignore-parent", "--sort=path", "--glob", "!.git/**"}
		if req.Hidden {
			args = append(args, "--hidden")
		}
		if !req.Gitignore {
			args = append(args, "--no-ignore")
		}
		if _, err := ws.streamRipgrep(ctx, dom.root, args, 0, limits.MaxResultBytes, func(rec string) (bool, error) {
			cand := filepath.ToSlash(rec)
			for _, entry := range globCandidatePaths(cand) {
				if matchesGlobTargets(entry, dom.targets) {
					add(dom.display(entry))
				}
			}
			return false, nil
		}); err != nil {
			return SearchResult{}, err
		}
	}
	visible, outBytes := min(limit, len(matches)), 0
	for i := 0; i < visible; i++ {
		addBytes := len(matches[i])
		if i > 0 {
			addBytes++
		}
		if outBytes+addBytes > limits.MaxResultBytes {
			visible = i
			break
		}
		outBytes += addBytes
	}
	if visible == 0 && len(matches) > 0 {
		return SearchResult{}, fmt.Errorf("glob entry exceeds the %d-byte shared result budget", limits.MaxResultBytes)
	}
	res := SearchResult{Entries: append([]string(nil), matches[:visible]...), Truncated: eligible > visible, Warnings: warnings}
	if res.Truncated && visible > 0 {
		res.NextCursor = res.Entries[visible-1]
	}
	return res, nil
}

func normalizeGlobRequest(req GlobRequest) GlobRequest {
	req.Paths = normalizeRequestedPaths(req.Paths)
	return req
}

func normalizeRequestedPaths(paths []string) []string {
	if len(paths) == 0 {
		return []string{"."}
	}
	res := make([]string, len(paths))
	for i, v := range paths {
		res[i] = filepath.ToSlash(strings.TrimSpace(v))
	}
	return res
}

func (ws *LocalWorkspace) globDomains(inputs []string) ([]globDomain, []string, FilesystemReadPlan, error) {
	if len(inputs) == 0 {
		inputs = []string{"."}
	}
	var domains []globDomain
	var warnings []string
	var plan FilesystemReadPlan
	for _, in := range inputs {
		in = filepath.ToSlash(strings.TrimSpace(in))
		if in == "" {
			return nil, nil, FilesystemReadPlan{}, errors.New("glob paths must not contain an empty entry")
		}
		if hasResourceScheme(in) {
			return nil, nil, FilesystemReadPlan{}, fmt.Errorf("glob only supports local filesystem paths: %s", in)
		}
		if hasGlobMeta(in) {
			dom, tgt, err := ws.globPatternDomain(in)
			if err != nil {
				if len(inputs) == 1 {
					return nil, nil, FilesystemReadPlan{}, err
				}
				warnings = append(warnings, fmt.Sprintf("Skipped invalid glob pattern %q: %v.", in, err))
				continue
			}
			domains = appendGlobDomain(domains, dom, tgt)
			if tgt.grant != nil {
				plan.External = append(plan.External, *tgt.grant)
			}
			continue
		}
		resolved, err := ws.resolveReadPath(in, true)
		if err != nil {
			if len(inputs) == 1 {
				return nil, nil, FilesystemReadPlan{}, err
			}
			warnings = append(warnings, fmt.Sprintf("Skipped missing path %q.", in))
			continue
		}
		kind := globTargetFile
		if resolved.info.IsDir() {
			kind = globTargetDirectory
		}
		dom := globDomain{root: ws.root, identity: ws.rootIdentity, project: true}
		tgt := globTarget{kind: kind, value: resolved.relative}
		if resolved.scope == FilesystemScopeExternal {
			g := readGrant(resolved)
			tgt.grant = &g
			plan.External = append(plan.External, g)
			if resolved.info.IsDir() {
				dom, tgt.value = globDomain{root: resolved.absolute, identity: resolved.info}, "."
			} else {
				parent := filepath.Dir(resolved.absolute)
				pInfo, statErr := os.Stat(parent)
				if statErr != nil {
					return nil, nil, FilesystemReadPlan{}, fmt.Errorf("inspect glob parent %s: %w", filepath.ToSlash(parent), statErr)
				}
				dom, tgt.value = globDomain{root: parent, identity: pInfo}, filepath.ToSlash(filepath.Base(resolved.absolute))
			}
		}
		domains = appendGlobDomain(domains, dom, tgt)
	}
	if len(domains) == 0 {
		return nil, nil, FilesystemReadPlan{}, errors.New("none of the requested glob paths is searchable")
	}
	return domains, warnings, normalizeFilesystemReadPlan(plan), nil
}

func (ws *LocalWorkspace) globPatternDomain(input string) (globDomain, globTarget, error) {
	v := filepath.ToSlash(strings.TrimSpace(input))
	meta := strings.IndexAny(v, "*?[{")
	if meta < 0 {
		return globDomain{}, globTarget{}, fmt.Errorf("glob pattern has no wildcard syntax: %s", input)
	}
	anchor, pattern := ".", v
	if sep := strings.LastIndex(v[:meta], "/"); sep >= 0 {
		anchor, pattern = v[:sep], v[sep+1:]
		if anchor == "" {
			anchor = "/"
		} else if len(anchor) == 2 && anchor[1] == ':' {
			anchor += "/"
		}
	}
	if slicesContainsParent(pattern) || !doublestar.ValidatePathPattern(pattern) {
		return globDomain{}, globTarget{}, fmt.Errorf("glob pattern is invalid: %s", input)
	}
	res, err := ws.resolveReadPath(anchor, true)
	if err != nil {
		return globDomain{}, globTarget{}, fmt.Errorf("resolve glob root %s: %w", anchor, err)
	}
	if !res.info.IsDir() {
		return globDomain{}, globTarget{}, fmt.Errorf("glob root is not a directory: %s", res.display)
	}
	if res.scope == FilesystemScopeProject {
		val := pattern
		if res.relative != "." {
			val = path.Join(res.relative, pattern)
		}
		if !doublestar.ValidatePathPattern(val) {
			return globDomain{}, globTarget{}, fmt.Errorf("glob pattern is invalid: %s", input)
		}
		return globDomain{root: ws.root, identity: ws.rootIdentity, project: true}, globTarget{kind: globTargetPattern, value: val}, nil
	}
	g := FilesystemReadGrant{Path: filepath.ToSlash(res.absolute), Recursive: true}
	return globDomain{root: res.absolute, identity: res.info}, globTarget{kind: globTargetPattern, value: path.Clean(pattern), grant: &g}, nil
}

func appendGlobDomain(domains []globDomain, dom globDomain, tgt globTarget) []globDomain {
	for i := range domains {
		if domains[i].project == dom.project && sameFilesystemPath(domains[i].root, dom.root) {
			domains[i].targets = append(domains[i].targets, tgt)
			return domains
		}
	}
	dom.targets = []globTarget{tgt}
	return append(domains, dom)
}

func (d globDomain) display(rel string) string {
	if d.project {
		return rel
	}
	isDir := strings.HasSuffix(rel, "/")
	v := filepath.ToSlash(filepath.Join(d.root, filepath.FromSlash(strings.TrimSuffix(rel, "/"))))
	if isDir {
		v += "/"
	}
	return v
}

func verifyFilesystemRoot(root string, identity os.FileInfo) error {
	info, err := os.Stat(root)
	if err != nil {
		return fmt.Errorf("verify filesystem root %s: %w", filepath.ToSlash(root), err)
	}
	if identity == nil || !os.SameFile(identity, info) {
		return fmt.Errorf("filesystem root identity changed; resolve the path again: %s", filepath.ToSlash(root))
	}
	return nil
}

func matchesGlobTargets(cand string, targets []globTarget) bool {
	plain := strings.TrimSuffix(cand, "/")
	for _, t := range targets {
		switch t.kind {
		case globTargetFile:
			if plain == t.value {
				return true
			}
		case globTargetDirectory:
			if t.value == "." || strings.HasPrefix(plain, t.value+"/") {
				return true
			}
		case globTargetPattern:
			if ok, _ := doublestar.Match(t.value, plain); ok {
				return true
			}
		}
	}
	return false
}

func globCandidatePaths(file string) []string {
	res := []string{file}
	for dir := path.Dir(file); dir != "." && dir != "/"; dir = path.Dir(dir) {
		res = append(res, dir+"/")
	}
	return res
}

func hasGlobMeta(v string) bool { return strings.ContainsAny(v, "*?[{") }

func slicesContainsParent(v string) bool {
	for _, c := range strings.Split(filepath.ToSlash(v), "/") {
		if c == ".." {
			return true
		}
	}
	return false
}

// --- LocalWorkspace.Grep & grep cursors ---

func (ws *LocalWorkspace) Grep(ctx context.Context, req GrepRequest) (SearchResult, error) {
	if ws == nil || ws.Root() == "" {
		return SearchResult{}, errors.New("grep workspace is not configured")
	}
	req = normalizeGrepRequest(req)
	if req.Pattern == "" {
		return SearchResult{}, errors.New("grep pattern is required")
	}
	switch req.OutputMode {
	case "", "content", "files_with_matches", "count":
	default:
		return SearchResult{}, fmt.Errorf("unsupported grep output_mode %q", req.OutputMode)
	}
	if req.Context < 0 || req.Context > 20 {
		return SearchResult{}, fmt.Errorf("grep context %d must be between 0 and 20", req.Context)
	}
	resolvedPaths, warnings, _, err := ws.resolveGrepPaths(req.Paths)
	if err != nil {
		return SearchResult{}, err
	}
	fp := grepRequestFingerprint(req)
	cursor, err := decodeGrepCursorFingerprint(req.Cursor, fp)
	if err != nil {
		return SearchResult{}, err
	}
	limits := ws.Limits()
	limit := req.Limit
	if limit <= 0 {
		limit = limits.DefaultDirectoryItems
	}
	entries := make([]string, 0, min(limit, 64))
	seen := make(map[string]struct{}, min(limit, 64))
	eligible, outBytes, prefix := 0, 0, ""
	truncated, oversized, stale, prefixOK := false, false, false, cursor.Offset == 0

	consume := func(entry string) bool {
		entry = normalizeGrepEntry(entry)
		if entry == "" {
			return true
		}
		if _, dup := seen[entry]; dup {
			return true
		}
		seen[entry] = struct{}{}
		if eligible < cursor.Offset {
			eligible++
			prefix = advanceGrepPrefix(prefix, []string{entry})
			if eligible == cursor.Offset {
				if prefixOK = prefix == cursor.Prefix; !prefixOK {
					stale = true
					return false
				}
			}
			return true
		}
		if len(entries) >= limit {
			truncated = true
			return false
		}
		add := len(entry)
		if len(entries) > 0 {
			add++
		}
		if outBytes+add > limits.MaxResultBytes {
			oversized, truncated = len(entries) == 0, true
			return false
		}
		entries = append(entries, entry)
		outBytes += add
		eligible++
		return true
	}

	if err := ws.verifyRootIdentity(); err != nil {
		return SearchResult{}, err
	}
	groupsCtx := (req.OutputMode == "" || req.OutputMode == "content") && req.Context > 0
	var block strings.Builder
	stopped, err := ws.streamRipgrep(ctx, ws.root, ws.buildGrepArgs(req, resolvedPaths), '\n', limits.MaxResultBytes, func(line string) (bool, error) {
		if !groupsCtx {
			return line != "" && !consume(line), nil
		}
		if line == "--" {
			if block.Len() > 0 {
				text := block.String()
				block.Reset()
				return !consume(text), nil
			}
			return false, nil
		}
		extra := len(line)
		if block.Len() > 0 {
			extra++
		}
		if block.Len()+extra > limits.MaxResultBytes {
			return true, fmt.Errorf("grep context block exceeds the %d-byte result limit; reduce context or narrow the search", limits.MaxResultBytes)
		}
		if block.Len() > 0 {
			block.WriteByte('\n')
		}
		block.WriteString(line)
		return false, nil
	})
	if err != nil {
		return SearchResult{}, err
	}
	if !stopped && groupsCtx && block.Len() > 0 {
		consume(block.String())
	}
	if stale || !prefixOK {
		return SearchResult{}, errors.New("grep cursor is stale because preceding results changed; rerun without cursor")
	}
	if stopped {
		truncated = true
	}
	if oversized {
		return SearchResult{}, fmt.Errorf("grep result block exceeds the %d-byte result limit; reduce context or narrow the search", limits.MaxResultBytes)
	}
	res := SearchResult{Entries: entries, Truncated: truncated, Warnings: warnings}
	if truncated {
		if res.NextCursor, err = encodeGrepCursorFingerprint(grepCursorState{Offset: cursor.Offset + len(entries), Prefix: advanceGrepPrefix(cursor.Prefix, entries)}, fp); err != nil {
			return SearchResult{}, fmt.Errorf("encode grep cursor: %w", err)
		}
	}
	return res, nil
}

func (ws *LocalWorkspace) resolveGrepPaths(inputs []string) ([]string, []string, FilesystemReadPlan, error) {
	if len(inputs) == 0 {
		return nil, nil, FilesystemReadPlan{}, nil
	}
	resolved, seen := make([]string, 0, len(inputs)), make(map[string]struct{}, len(inputs))
	var warnings []string
	var plan FilesystemReadPlan
	for _, raw := range inputs {
		v := strings.TrimSpace(raw)
		if v == "" {
			continue
		}
		tgt, err := ws.resolveReadPath(v, true)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				warnings = append(warnings, fmt.Sprintf("skipped missing grep path: %s", filepath.ToSlash(v)))
				continue
			}
			return nil, nil, FilesystemReadPlan{}, err
		}
		p := tgt.relative
		if tgt.scope == FilesystemScopeExternal {
			p = tgt.absolute
			plan.External = append(plan.External, readGrant(tgt))
		} else if p == "" {
			p = "."
		}
		if _, dup := seen[p]; !dup {
			seen[p] = struct{}{}
			resolved = append(resolved, p)
		}
	}
	if len(resolved) == 0 {
		if len(inputs) == 1 {
			return nil, nil, FilesystemReadPlan{}, fmt.Errorf("grep path %q does not exist", inputs[0])
		}
		return nil, nil, FilesystemReadPlan{}, errors.New("none of the requested grep paths exists")
	}
	return resolved, warnings, normalizeFilesystemReadPlan(plan), nil
}

func (ws *LocalWorkspace) buildGrepArgs(req GrepRequest, resolvedPaths []string) []string {
	args := []string{"--no-config", "--no-messages", "--no-require-git", "--no-ignore-global", "--no-ignore-parent", "--color=never", "--path-separator=/", "--sort=path", "--glob", "!.git/**"}
	if req.Hidden {
		args = append(args, "--hidden")
	}
	if !req.Gitignore {
		args = append(args, "--no-ignore")
	}
	if req.IgnoreCase {
		args = append(args, "--ignore-case")
	}
	if req.FixedStrings {
		args = append(args, "--fixed-strings")
	}
	if req.Glob != "" {
		args = append(args, "--glob", req.Glob)
	}
	if req.Type != "" {
		args = append(args, "--type", req.Type)
	}
	switch req.OutputMode {
	case "files_with_matches":
		args = append(args, "--files-with-matches")
	case "count":
		args = append(args, "--count-matches")
	default:
		args = append(args, "--line-number", "--with-filename", "--no-heading")
		if req.Context > 0 {
			args = append(args, "--context", strconv.Itoa(req.Context))
		}
	}
	return append(append(args, "--", req.Pattern), resolvedPaths...)
}

func normalizeGrepEntry(entry string) string {
	lines := strings.Split(strings.ReplaceAll(entry, "\r\n", "\n"), "\n")
	for i, l := range lines {
		lines[i] = strings.TrimPrefix(l, "./")
	}
	return strings.Join(lines, "\n")
}

func normalizeGrepRequest(req GrepRequest) GrepRequest {
	req.Pattern, req.Glob, req.Type, req.Cursor = strings.TrimSpace(req.Pattern), strings.TrimSpace(req.Glob), strings.TrimSpace(req.Type), strings.TrimSpace(req.Cursor)
	if req.OutputMode = strings.ToLower(strings.TrimSpace(req.OutputMode)); req.OutputMode == "" {
		req.OutputMode = "content"
	}
	cleaned := make([]string, 0, len(req.Paths))
	for _, p := range req.Paths {
		if t := filepath.ToSlash(strings.TrimSpace(p)); t != "" {
			cleaned = append(cleaned, t)
		}
	}
	req.Paths = cleaned
	return req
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

func encodeGrepCursor(state grepCursorState, req GrepRequest) (string, error) {
	return encodeGrepCursorFingerprint(state, grepRequestFingerprint(req))
}
func encodeGrepCursorFingerprint(state grepCursorState, fp string) (string, error) {
	enc, err := json.Marshal(grepCursor{Version: 4, Offset: state.Offset, Prefix: state.Prefix, Fingerprint: fp})
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(enc), nil
}
func decodeGrepCursor(val string, req GrepRequest) (grepCursorState, error) {
	return decodeGrepCursorFingerprint(val, grepRequestFingerprint(req))
}
func decodeGrepCursorFingerprint(val, fp string) (grepCursorState, error) {
	if val = strings.TrimSpace(val); val == "" {
		return grepCursorState{}, nil
	}
	c, err := parseGrepCursor(val)
	if err != nil {
		return grepCursorState{}, err
	}
	if c.Fingerprint != fp {
		return grepCursorState{}, errors.New("grep cursor does not belong to this query")
	}
	return grepCursorState{Offset: c.Offset, Prefix: c.Prefix}, nil
}
func parseGrepCursor(val string) (grepCursor, error) {
	raw, err := base64.RawURLEncoding.DecodeString(val)
	if err != nil {
		return grepCursor{}, errors.New("grep cursor is invalid")
	}
	var c grepCursor
	if err := json.Unmarshal(raw, &c); err != nil || c.Version != 4 || c.Offset < 0 || strings.TrimSpace(c.Fingerprint) == "" ||
		(c.Offset == 0 && c.Prefix != "") || (c.Offset > 0 && c.Prefix == "") {
		return grepCursor{}, errors.New("grep cursor is invalid")
	}
	return c, nil
}
func grepProjectionCursor(req GrepRequest, res SearchResult) (grepCursorState, string, error) {
	var st grepCursorState
	fp := ""
	if cur := strings.TrimSpace(req.Cursor); cur != "" {
		c, err := parseGrepCursor(cur)
		if err != nil {
			return st, "", err
		}
		st, fp = grepCursorState{Offset: c.Offset, Prefix: c.Prefix}, c.Fingerprint
	}
	if cur := strings.TrimSpace(res.NextCursor); cur != "" {
		c, err := parseGrepCursor(cur)
		if err != nil {
			return st, "", fmt.Errorf("grep searcher returned an invalid next cursor: %w", err)
		}
		if fp != "" && fp != c.Fingerprint {
			return st, "", errors.New("grep searcher changed cursor identity within one query")
		}
		fp = c.Fingerprint
	}
	return st, fp, nil
}
func grepRequestFingerprint(req GrepRequest) string {
	req.Cursor, req.Limit = "", 0
	enc, _ := json.Marshal(struct {
		Contract int         `json:"contract"`
		Request  GrepRequest `json:"request"`
	}{grepToolContractVersion, req})
	h := sha256.Sum256(enc)
	return hex.EncodeToString(h[:16])
}
func advanceGrepPrefix(prefix string, entries []string) string {
	for _, entry := range entries {
		h := sha256.New()
		_, _ = fmt.Fprintf(h, "denova-grep-prefix-v1\x00%s\x00%d:", prefix, len(entry))
		_, _ = h.Write([]byte(entry))
		prefix = hex.EncodeToString(h.Sum(nil)[:16])
	}
	return prefix
}
