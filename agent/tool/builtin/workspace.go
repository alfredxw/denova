package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

type (
	LocalWorkspace struct {
		root              string
		rootIdentity      os.FileInfo
		ripgrepExecutable string
		limits            WorkspaceLimits
	}
	WorkspaceOptions struct {
		Root              string
		RipgrepExecutable string
		Limits            WorkspaceLimits
	}
	WorkspaceLimits struct {
		MaxResultBytes        int
		MaxResultEntries      int
		DefaultReadLines      int
		DefaultDirectoryDepth int
		DefaultDirectoryItems int
		MaxDirectoryDepth     int
	}
)

func OpenWorkspace(root string) (*LocalWorkspace, error) {
	return OpenWorkspaceWithOptions(WorkspaceOptions{Root: root})
}

func OpenWorkspaceWithOptions(options WorkspaceOptions) (*LocalWorkspace, error) {
	root := strings.TrimSpace(options.Root)
	if root == "" {
		return nil, errors.New("workspace path is required")
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("resolve workspace path: %w", err)
	}
	canonical, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return nil, fmt.Errorf("canonicalize workspace path: %w", err)
	}
	opened, err := os.OpenRoot(canonical)
	if err != nil {
		return nil, fmt.Errorf("open workspace: %w", err)
	}
	defer opened.Close()
	info, err := opened.Stat(".")
	if err != nil {
		return nil, fmt.Errorf("stat workspace: %w", err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("workspace path is not a directory: %s", canonical)
	}
	if options.Limits.MaxResultBytes > maxConfiguredResultBytes {
		return nil, fmt.Errorf("workspace result byte limit cannot exceed %d", maxConfiguredResultBytes)
	}
	if options.Limits.MaxResultEntries > maxConfiguredEntries {
		return nil, fmt.Errorf("workspace result entry limit cannot exceed %d", maxConfiguredEntries)
	}
	rgExec := "rg"
	if configured := strings.TrimSpace(options.RipgrepExecutable); configured != "" {
		if rgExec, err = validateExecutable(configured); err != nil {
			return nil, fmt.Errorf("validate ripgrep executable: %w", err)
		}
	}
	return &LocalWorkspace{
		root: filepath.Clean(canonical), rootIdentity: info, ripgrepExecutable: rgExec,
		limits: normalizeWorkspaceLimits(options.Limits),
	}, nil
}

func (w *LocalWorkspace) Root() string {
	if w == nil {
		return ""
	}
	return w.root
}

func (w *LocalWorkspace) Limits() WorkspaceLimits {
	if w == nil {
		return normalizeWorkspaceLimits(WorkspaceLimits{})
	}
	return w.limits
}

func normalizeWorkspaceLimits(l WorkspaceLimits) WorkspaceLimits {
	def := func(v *int, d int) {
		if *v <= 0 {
			*v = d
		}
	}
	def(&l.MaxResultBytes, defaultResultBytes)
	def(&l.MaxResultEntries, defaultResultEntries)
	def(&l.DefaultReadLines, defaultReadLines)
	def(&l.DefaultDirectoryDepth, defaultDirectoryDepth)
	def(&l.DefaultDirectoryItems, defaultDirectoryItems)
	def(&l.MaxDirectoryDepth, defaultMaxDirectoryDepth)
	l.DefaultReadLines = min(l.DefaultReadLines, l.MaxResultEntries)
	l.DefaultDirectoryDepth = min(l.DefaultDirectoryDepth, l.MaxDirectoryDepth)
	l.DefaultDirectoryItems = min(l.DefaultDirectoryItems, l.MaxResultEntries)
	return l
}

func (w *LocalWorkspace) openRoot() (*os.Root, error) {
	if w == nil || w.root == "" {
		return nil, errors.New("workspace is not configured")
	}
	root, err := os.OpenRoot(w.root)
	if err != nil {
		return nil, fmt.Errorf("open workspace root: %w", err)
	}
	info, err := root.Stat(".")
	if err != nil {
		root.Close()
		return nil, fmt.Errorf("verify workspace root identity: %w", err)
	}
	if w.rootIdentity == nil || !os.SameFile(w.rootIdentity, info) {
		root.Close()
		return nil, errors.New("workspace root identity changed; reopen the workspace before using tools")
	}
	return root, nil
}

func (w *LocalWorkspace) verifyRootIdentity() error {
	root, err := w.openRoot()
	if err != nil {
		return err
	}
	return root.Close()
}

func (w *LocalWorkspace) stat(input string, allowRoot bool) (string, os.FileInfo, error) {
	if w == nil || w.root == "" {
		return "", nil, errors.New("workspace is not configured")
	}
	if input = strings.TrimSpace(input); input == "" {
		return "", nil, errors.New("workspace path is required")
	}
	target := filepath.FromSlash(input)
	if !filepath.IsAbs(target) {
		target = filepath.Join(w.root, target)
	}
	rel, inside := relativeInside(w.root, target)
	if !inside {
		return "", nil, fmt.Errorf("path is outside the active workspace: %s", input)
	}
	if rel == "." && !allowRoot {
		return "", nil, errors.New("path must identify an item inside the active workspace")
	}
	relSlash := filepath.ToSlash(rel)
	root, err := w.openRoot()
	if err != nil {
		return "", nil, err
	}
	defer root.Close()
	info, err := root.Stat(filepath.FromSlash(relSlash))
	if err != nil {
		return "", nil, fmt.Errorf("inspect workspace path %s: %w", relSlash, err)
	}
	return relSlash, info, nil
}

func validateExecutable(input string) (string, error) {
	abs, err := filepath.Abs(strings.TrimSpace(input))
	if err != nil {
		return "", fmt.Errorf("resolve executable: %w", err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("stat executable: %w", err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("executable is not a regular file: %s", abs)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o111 == 0 {
		return "", fmt.Errorf("file is not executable: %s", abs)
	}
	return abs, nil
}

// --- Filesystem read access & external grant planning ---

type FilesystemScope string

const (
	FilesystemScopeProject  FilesystemScope = "project"
	FilesystemScopeExternal FilesystemScope = "external"
)

type (
	FilesystemReadGrant struct {
		Path      string `json:"path"`
		Recursive bool   `json:"recursive,omitempty"`
	}
	FilesystemReadPlan struct {
		External []FilesystemReadGrant `json:"external,omitempty"`
	}
	resolvedReadPath struct {
		absolute, display, relative string
		scope                       FilesystemScope
		info                        os.FileInfo
	}
)

func (w *LocalWorkspace) resolveReadPath(input string, allowProjectRoot bool) (resolvedReadPath, error) {
	if w == nil || w.root == "" {
		return resolvedReadPath{}, errors.New("filesystem Project root is not configured")
	}
	if input = strings.TrimSpace(input); input == "" {
		return resolvedReadPath{}, errors.New("filesystem path is required")
	}
	if hasResourceScheme(input) {
		return resolvedReadPath{}, fmt.Errorf("resource URI is not a local filesystem path: %s", input)
	}
	native := filepath.FromSlash(input)
	if isAbsoluteFilesystemPath(input) && !filepath.IsAbs(native) {
		return resolvedReadPath{}, fmt.Errorf("absolute path is not valid on this host: %s", input)
	}
	abs := native
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(w.root, abs)
	}
	abs = filepath.Clean(abs)
	canonical, err := filepath.EvalSymlinks(abs)
	if err != nil {
		if rel, inside := relativeInside(w.root, abs); inside {
			return resolvedReadPath{}, fmt.Errorf("inspect workspace path %s: %w", filepath.ToSlash(rel), err)
		}
		return resolvedReadPath{}, fmt.Errorf("resolve filesystem path %s: %w", filepath.ToSlash(abs), err)
	}
	info, err := os.Stat(canonical)
	if err != nil {
		return resolvedReadPath{}, fmt.Errorf("inspect filesystem path %s: %w", filepath.ToSlash(canonical), err)
	}
	canonical = filepath.Clean(canonical)
	if rel, inside := relativeInside(w.root, canonical); inside {
		if rel == "." && !allowProjectRoot {
			return resolvedReadPath{}, errors.New("path must identify an item inside the active Project")
		}
		if err := w.verifyRootIdentity(); err != nil {
			return resolvedReadPath{}, err
		}
		relSlash := filepath.ToSlash(rel)
		return resolvedReadPath{absolute: canonical, display: relSlash, relative: relSlash, scope: FilesystemScopeProject, info: info}, nil
	}
	return resolvedReadPath{absolute: canonical, display: filepath.ToSlash(canonical), scope: FilesystemScopeExternal, info: info}, nil
}

func relativeInside(root, target string) (string, bool) {
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(target))
	if err != nil || filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return rel, true
}

func isAbsoluteFilesystemPath(value string) bool {
	value = strings.TrimSpace(value)
	return filepath.IsAbs(filepath.FromSlash(value)) || strings.HasPrefix(value, "/") || strings.HasPrefix(value, `\\`) ||
		(len(value) >= 3 && ((value[0] >= 'a' && value[0] <= 'z') || (value[0] >= 'A' && value[0] <= 'Z')) && value[1] == ':' && (value[2] == '/' || value[2] == '\\'))
}

func readGrant(target resolvedReadPath) FilesystemReadGrant {
	return FilesystemReadGrant{Path: filepath.ToSlash(target.absolute), Recursive: target.info.IsDir()}
}

func normalizeFilesystemReadPlan(plan FilesystemReadPlan) FilesystemReadPlan {
	if len(plan.External) == 0 {
		return FilesystemReadPlan{}
	}
	grants := make([]FilesystemReadGrant, 0, len(plan.External))
	for _, g := range plan.External {
		if p := strings.TrimSpace(g.Path); p != "" {
			g.Path = filepath.ToSlash(filepath.Clean(filepath.FromSlash(p)))
			grants = append(grants, g)
		}
	}
	sort.Slice(grants, func(i, j int) bool {
		if grants[i].Path == grants[j].Path {
			return grants[i].Recursive && !grants[j].Recursive
		}
		return grants[i].Path < grants[j].Path
	})
	res := grants[:0]
	for _, g := range grants {
		if len(res) > 0 && res[len(res)-1].Path == g.Path {
			res[len(res)-1].Recursive = res[len(res)-1].Recursive || g.Recursive
		} else {
			res = append(res, g)
		}
	}
	return FilesystemReadPlan{External: append([]FilesystemReadGrant(nil), res...)}
}

func FilesystemReadGrantContains(grant, requested FilesystemReadGrant) bool {
	gp := filepath.Clean(filepath.FromSlash(strings.TrimSpace(grant.Path)))
	rp := filepath.Clean(filepath.FromSlash(strings.TrimSpace(requested.Path)))
	if gp == "." || rp == "." || !filepath.IsAbs(gp) || !filepath.IsAbs(rp) {
		return false
	}
	if !grant.Recursive {
		return !requested.Recursive && sameFilesystemPath(gp, rp)
	}
	_, inside := relativeInside(gp, rp)
	return inside
}

func sameFilesystemPath(left, right string) bool {
	rel, err := filepath.Rel(filepath.Clean(left), filepath.Clean(right))
	return err == nil && rel == "."
}

func PlanFilesystemRead(projectRoot, toolName, arguments string) (FilesystemReadPlan, bool, error) {
	w, err := OpenWorkspace(projectRoot)
	if err != nil {
		return FilesystemReadPlan{}, true, err
	}
	switch strings.ToLower(strings.TrimSpace(toolName)) {
	case "read":
		fields, err := decodeExactJSONObjectFields(arguments, "path")
		if err != nil {
			return FilesystemReadPlan{}, true, fmt.Errorf("decode read access: %w", err)
		}
		path, err := decodeOptionalJSONString(fields["path"])
		if err != nil {
			return FilesystemReadPlan{}, true, fmt.Errorf("decode read access: %w", err)
		}
		if hasResourceScheme(path) {
			return FilesystemReadPlan{}, false, nil
		}
		target, err := w.resolveReadPath(path, true)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				plan, missErr := w.planMissingReadPath(path)
				return plan, true, missErr
			}
			return FilesystemReadPlan{}, true, err
		}
		if target.scope != FilesystemScopeExternal {
			return FilesystemReadPlan{}, true, nil
		}
		return FilesystemReadPlan{External: []FilesystemReadGrant{readGrant(target)}}, true, nil
	case "glob":
		fields, err := decodeExactJSONObjectFields(arguments, "paths")
		if err != nil {
			return FilesystemReadPlan{}, true, fmt.Errorf("decode glob access: %w", err)
		}
		paths, err := decodeOptionalJSONStringSlice(fields["paths"])
		if err != nil {
			return FilesystemReadPlan{}, true, fmt.Errorf("decode glob access: %w", err)
		}
		normPaths := normalizeRequestedPaths(paths)
		_, _, plan, err := w.globDomains(normPaths)
		if err != nil && errors.Is(err, os.ErrNotExist) && len(normPaths) == 1 && !strings.ContainsAny(normPaths[0], "*?[{") {
			missPlan, missErr := w.planMissingReadPath(normPaths[0])
			return normalizeFilesystemReadPlan(missPlan), true, missErr
		}
		return normalizeFilesystemReadPlan(plan), true, err
	case "grep":
		fields, err := decodeExactJSONObjectFields(arguments, "path", "paths")
		if err != nil {
			return FilesystemReadPlan{}, true, fmt.Errorf("decode grep access: %w", err)
		}
		singlePath, err := decodeOptionalJSONString(fields["path"])
		if err != nil {
			return FilesystemReadPlan{}, true, fmt.Errorf("decode grep access: %w", err)
		}
		listPaths, err := decodeOptionalJSONStringSlice(fields["paths"])
		if err != nil {
			return FilesystemReadPlan{}, true, fmt.Errorf("decode grep access: %w", err)
		}
		reqPaths := (grepInput{Path: singlePath, Paths: listPaths}).toRequest().Paths
		var plan FilesystemReadPlan
		for _, raw := range reqPaths {
			v := strings.TrimSpace(raw)
			if v == "" {
				continue
			}
			tgt, err := w.resolveReadPath(v, true)
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					missPlan, missErr := w.planMissingReadPath(v)
					if missErr != nil {
						return FilesystemReadPlan{}, true, missErr
					}
					plan.External = append(plan.External, missPlan.External...)
					continue
				}
				return FilesystemReadPlan{}, true, err
			}
			if tgt.scope == FilesystemScopeExternal {
				plan.External = append(plan.External, readGrant(tgt))
			}
		}
		return normalizeFilesystemReadPlan(plan), true, nil
	default:
		return FilesystemReadPlan{}, false, nil
	}
}

// planMissingReadPath classifies a non-existent path by resolving its deepest
// existing ancestor so missing project paths fail naturally in the tool while
// external or symlink-escaped paths remain subject to permission checks.
func (w *LocalWorkspace) planMissingReadPath(input string) (FilesystemReadPlan, error) {
	if w == nil || w.root == "" {
		return FilesystemReadPlan{}, errors.New("filesystem Project root is not configured")
	}
	if input = strings.TrimSpace(input); input == "" {
		return FilesystemReadPlan{}, errors.New("filesystem path is required")
	}
	native := filepath.FromSlash(input)
	if isAbsoluteFilesystemPath(input) && !filepath.IsAbs(native) {
		return FilesystemReadPlan{}, fmt.Errorf("absolute path is not valid on this host: %s", input)
	}
	abs := native
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(w.root, abs)
	}
	abs = filepath.Clean(abs)
	existing := abs
	var tail []string
	for {
		if _, err := os.Lstat(existing); err == nil {
			canonical, err := filepath.EvalSymlinks(existing)
			if err != nil {
				return FilesystemReadPlan{}, fmt.Errorf("resolve filesystem path %s: %w", filepath.ToSlash(abs), err)
			}
			canonical = filepath.Clean(canonical)
			for i := len(tail) - 1; i >= 0; i-- {
				canonical = filepath.Join(canonical, tail[i])
			}
			if _, inside := relativeInside(w.root, canonical); inside {
				if err := w.verifyRootIdentity(); err != nil {
					return FilesystemReadPlan{}, err
				}
				return FilesystemReadPlan{}, nil
			}
			return FilesystemReadPlan{External: []FilesystemReadGrant{{Path: filepath.ToSlash(canonical)}}}, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return FilesystemReadPlan{}, fmt.Errorf("inspect filesystem path %s: %w", filepath.ToSlash(abs), err)
		}
		parent := filepath.Dir(existing)
		if parent == existing {
			return FilesystemReadPlan{}, fmt.Errorf("resolve filesystem path %s: %w", filepath.ToSlash(abs), os.ErrNotExist)
		}
		tail = append(tail, filepath.Base(existing))
		existing = parent
	}
}

// decodeExactJSONObjectFields parses one strict JSON object and rejects
// duplicate keys or case-folded collisions against security-sensitive fields.
func decodeExactJSONObjectFields(raw string, securityFields ...string) (map[string]json.RawMessage, error) {
	dec := json.NewDecoder(strings.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return nil, fmt.Errorf("decode JSON object: %w", err)
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return nil, errors.New("tool arguments must be a JSON object")
	}
	out := make(map[string]json.RawMessage, len(securityFields))
	seen := make(map[string]struct{})
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, fmt.Errorf("decode JSON object key: %w", err)
		}
		key, ok := keyTok.(string)
		if !ok {
			return nil, errors.New("JSON object key must be a string")
		}
		if _, dup := seen[key]; dup {
			return nil, fmt.Errorf("duplicate JSON property %q", key)
		}
		seen[key] = struct{}{}
		var val json.RawMessage
		if err := dec.Decode(&val); err != nil {
			return nil, fmt.Errorf("decode JSON property %q: %w", key, err)
		}
		for _, field := range securityFields {
			if key == field {
				out[field] = val
			} else if strings.EqualFold(key, field) {
				return nil, fmt.Errorf("ambiguous case-folded JSON property %q conflicts with %q", key, field)
			}
		}
	}
	endTok, err := dec.Token()
	if err != nil {
		return nil, fmt.Errorf("decode JSON object end: %w", err)
	}
	if delim, ok := endTok.(json.Delim); !ok || delim != '}' {
		return nil, errors.New("expected end of JSON object")
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		if err == nil {
			return nil, errors.New("unexpected trailing JSON content")
		}
		return nil, fmt.Errorf("unexpected trailing JSON content: %w", err)
	}
	return out, nil
}

func decodeOptionalJSONString(raw json.RawMessage) (string, error) {
	if len(raw) == 0 || strings.TrimSpace(string(raw)) == "null" {
		return "", nil
	}
	var out string
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", err
	}
	return out, nil
}

func decodeOptionalJSONStringSlice(raw json.RawMessage) ([]string, error) {
	if len(raw) == 0 || strings.TrimSpace(string(raw)) == "null" {
		return nil, nil
	}
	var out []string
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// --- Workspace write & edit tools ---

type EditOperation string

const (
	EditOperationReplace EditOperation = "replace"
	EditOperationDelete  EditOperation = "delete"
)

type (
	WriteRequest    struct{ Path, Content string }
	EditReplacement struct {
		OldString, NewString string
		ReplaceAll           bool
	}
	EditRequest struct {
		Path             string
		Operation        EditOperation
		Edits            []EditReplacement
		IgnoredEditCount int
	}
	MutationAdapter interface {
		Identity() agentschema.CapabilityIdentity
		Write(context.Context, WriteRequest) (agentschema.ToolResult, error)
		Edit(context.Context, EditRequest) (agentschema.ToolResult, error)
	}
)

type writeInput struct {
	Path    string `json:"path" jsonschema:"maxLength=4096" jsonschema_description:"Project-relative path, or absolute path inside the current Project, of the file to create or completely replace. Emit this field before content."`
	Content string `json:"content" jsonschema:"maxLength=16777216" jsonschema_description:"Complete new file content, up to the mutation safety limit."`
}

func Write(adapter MutationAdapter, options ...DefinitionOption) (agenttool.ToolDefinition, error) {
	if adapter == nil {
		return agenttool.ToolDefinition{}, errors.New("write MutationAdapter is nil")
	}
	if err := validateAdapterIdentity("write MutationAdapter", adapter.Identity()); err != nil {
		return agenttool.ToolDefinition{}, err
	}
	tool, err := agenttool.InferTool("write", "Create or completely replace one workspace file through the configured mutation adapter. Use edit for localized changes.", func(ctx context.Context, input writeInput) (agentschema.ToolResult, error) {
		p := strings.TrimSpace(input.Path)
		if p == "" {
			return agentschema.ToolResult{}, errors.New("write path is required")
		}
		if len(input.Content) > maxMutationFileBytes {
			return agentschema.ToolResult{}, fmt.Errorf("write content exceeds the %d-byte mutation limit", maxMutationFileBytes)
		}
		res, err := adapter.Write(ctx, WriteRequest{Path: p, Content: input.Content})
		if err == nil && res.Status == "" {
			res.Status = agentschema.ToolResultSuccess
		}
		return res, err
	})
	return agenttool.ToolDefinition{Tool: tool, Descriptor: writeDescriptor(options...), ImplementationIdentity: toolsetIdentity("tools.write", adapter.Identity())}, err
}

type (
	editInput struct {
		Path      string           `json:"path" jsonschema:"maxLength=4096" jsonschema_description:"Project-relative path, or absolute path inside the current Project, of the single file to edit or delete. Emit this field before operation or edits."`
		Operation EditOperation    `json:"operation,omitempty" jsonschema:"enum=replace,enum=delete" jsonschema_description:"Optional operation. Omit for replace. Explicit delete takes precedence over edits."`
		Edits     []editEntryInput `json:"edits,omitempty" jsonschema:"minItems=1,maxItems=256" jsonschema_description:"Required for replace: non-overlapping exact replacements evaluated against the same original file snapshot and committed together. When operation=delete, supplied edits are ignored and reported in the successful result."`
	}
	editEntryInput struct {
		OldString  string `json:"old_string" jsonschema:"maxLength=4194304" jsonschema_description:"Exact non-empty text to replace in the original file snapshot."`
		NewString  string `json:"new_string" jsonschema:"maxLength=4194304" jsonschema_description:"Replacement text; an empty string deletes the matched text."`
		ReplaceAll bool   `json:"replace_all,omitempty" jsonschema_description:"Replace every exact occurrence in the original snapshot; otherwise old_string must match exactly once."`
	}
)

func Edit(adapter MutationAdapter, options ...DefinitionOption) (agenttool.ToolDefinition, error) {
	if adapter == nil {
		return agenttool.ToolDefinition{}, errors.New("edit MutationAdapter is nil")
	}
	if err := validateAdapterIdentity("edit MutationAdapter", adapter.Identity()); err != nil {
		return agenttool.ToolDefinition{}, err
	}
	tool, err := agenttool.InferTool("edit", "Replace text in or delete one workspace file as one atomic, reviewable change. Omit operation for ordinary replacement and provide edits. Explicit operation=delete takes precedence: the file is deleted, supplied edits are ignored, and the successful result reports that normalization. For replacement, every edits item is matched against the same current file snapshot, not against earlier replacements in the list. Without replace_all, old_string must occur exactly once. All ranges must be non-overlapping; if any item is invalid, the file is not changed. The file may have changed since an earlier read as long as every old_string still matches the current content exactly as required.", func(ctx context.Context, input editInput) (agentschema.ToolResult, error) {
		p := strings.TrimSpace(input.Path)
		if p == "" {
			return agentschema.ToolResult{}, errors.New("edit path is required")
		}
		op, ignored := EditOperation(strings.TrimSpace(string(input.Operation))), 0
		switch op {
		case "", EditOperationReplace:
			op = EditOperationReplace
			if len(input.Edits) == 0 || len(input.Edits) > maxMutationEdits {
				return agentschema.ToolResult{}, fmt.Errorf("edit replace requires 1..%d edits items", maxMutationEdits)
			}
		case EditOperationDelete:
			ignored, input.Edits = len(input.Edits), nil
		default:
			return agentschema.ToolResult{}, fmt.Errorf("unsupported edit operation %q", op)
		}
		reps := make([]EditReplacement, len(input.Edits))
		for i, e := range input.Edits {
			reps[i] = EditReplacement{OldString: e.OldString, NewString: e.NewString, ReplaceAll: e.ReplaceAll}
		}
		res, err := adapter.Edit(ctx, EditRequest{Path: p, Operation: op, Edits: reps, IgnoredEditCount: ignored})
		if err == nil && res.Status == "" {
			res.Status = agentschema.ToolResultSuccess
		}
		return res, err
	})
	return agenttool.ToolDefinition{Tool: tool, Descriptor: writeDescriptor(options...), ImplementationIdentity: toolsetIdentity("tools.edit", adapter.Identity())}, err
}
