package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

type LocalWorkspace struct {
	root              string
	rootIdentity      os.FileInfo
	ripgrepExecutable string
	limits            WorkspaceLimits
}

type WorkspaceOptions struct {
	Root              string
	RipgrepExecutable string
	Limits            WorkspaceLimits
}

type WorkspaceLimits struct {
	MaxResultBytes        int
	MaxResultEntries      int
	DefaultReadLines      int
	DefaultDirectoryDepth int
	DefaultDirectoryItems int
	MaxDirectoryDepth     int
}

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
	if l.MaxResultBytes <= 0 {
		l.MaxResultBytes = defaultResultBytes
	}
	if l.MaxResultEntries <= 0 {
		l.MaxResultEntries = defaultResultEntries
	}
	if l.DefaultReadLines <= 0 {
		l.DefaultReadLines = defaultReadLines
	}
	l.DefaultReadLines = min(l.DefaultReadLines, l.MaxResultEntries)
	if l.DefaultDirectoryDepth <= 0 {
		l.DefaultDirectoryDepth = defaultDirectoryDepth
	}
	if l.DefaultDirectoryItems <= 0 {
		l.DefaultDirectoryItems = defaultDirectoryItems
	}
	if l.MaxDirectoryDepth <= 0 {
		l.MaxDirectoryDepth = defaultMaxDirectoryDepth
	}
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

func (w *LocalWorkspace) relative(input string, allowRoot bool) (string, error) {
	if w == nil || w.root == "" {
		return "", errors.New("workspace is not configured")
	}
	if input = strings.TrimSpace(input); input == "" {
		return "", errors.New("workspace path is required")
	}
	var rel string
	if filepath.IsAbs(input) {
		var err error
		if rel, err = filepath.Rel(w.root, filepath.Clean(input)); err != nil {
			return "", fmt.Errorf("resolve workspace-relative path: %w", err)
		}
	} else {
		rel = filepath.Clean(filepath.FromSlash(input))
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("path is outside the active workspace: %s", input)
	}
	if rel == "." && !allowRoot {
		return "", errors.New("path must identify an item inside the active workspace")
	}
	return filepath.ToSlash(rel), nil
}

func (w *LocalWorkspace) stat(input string, allowRoot bool) (string, os.FileInfo, error) {
	rel, err := w.relative(input, allowRoot)
	if err != nil {
		return "", nil, err
	}
	root, err := w.openRoot()
	if err != nil {
		return "", nil, err
	}
	defer root.Close()
	info, err := root.Stat(filepath.FromSlash(rel))
	if err != nil {
		return "", nil, fmt.Errorf("inspect workspace path %s: %w", rel, err)
	}
	return rel, info, nil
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

type FilesystemReadGrant struct {
	Path      string `json:"path"`
	Recursive bool   `json:"recursive,omitempty"`
}

type FilesystemReadPlan struct {
	External []FilesystemReadGrant `json:"external,omitempty"`
}

type resolvedReadPath struct {
	absolute string
	display  string
	relative string
	scope    FilesystemScope
	info     os.FileInfo
}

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
		return resolvedReadPath{absolute: canonical, display: filepath.ToSlash(rel), relative: filepath.ToSlash(rel), scope: FilesystemScopeProject, info: info}, nil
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
	if filepath.IsAbs(filepath.FromSlash(value)) || strings.HasPrefix(value, "/") || strings.HasPrefix(value, `\\`) {
		return true
	}
	return len(value) >= 3 && ((value[0] >= 'a' && value[0] <= 'z') || (value[0] >= 'A' && value[0] <= 'Z')) &&
		value[1] == ':' && (value[2] == '/' || value[2] == '\\')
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
		var in struct {
			Path string `json:"path"`
		}
		if err := json.Unmarshal([]byte(arguments), &in); err != nil {
			return FilesystemReadPlan{}, true, fmt.Errorf("decode read access: %w", err)
		}
		if hasResourceScheme(in.Path) {
			return FilesystemReadPlan{}, false, nil
		}
		target, err := w.resolveReadPath(in.Path, true)
		if err != nil {
			return FilesystemReadPlan{}, true, err
		}
		if target.scope == FilesystemScopeExternal {
			return FilesystemReadPlan{External: []FilesystemReadGrant{readGrant(target)}}, true, nil
		}
		return FilesystemReadPlan{}, true, nil
	case "glob":
		var in globInput
		if err := json.Unmarshal([]byte(arguments), &in); err != nil {
			return FilesystemReadPlan{}, true, fmt.Errorf("decode glob access: %w", err)
		}
		_, _, plan, err := w.globDomains(normalizeRequestedPaths(in.Paths))
		return normalizeFilesystemReadPlan(plan), true, err
	case "grep":
		var in grepInput
		if err := json.Unmarshal([]byte(arguments), &in); err != nil {
			return FilesystemReadPlan{}, true, fmt.Errorf("decode grep access: %w", err)
		}
		_, _, plan, err := w.resolveGrepPaths(in.toRequest().Paths)
		return plan, true, err
	default:
		return FilesystemReadPlan{}, false, nil
	}
}

// --- Workspace write & edit tools ---

type WriteRequest struct {
	Path    string
	Content string
}

type EditReplacement struct {
	OldString  string
	NewString  string
	ReplaceAll bool
}

type EditOperation string

const (
	EditOperationReplace EditOperation = "replace"
	EditOperationDelete  EditOperation = "delete"
)

type EditRequest struct {
	Path             string
	Operation        EditOperation
	Edits            []EditReplacement
	IgnoredEditCount int
}

type MutationAdapter interface {
	Identity() agentschema.CapabilityIdentity
	Write(context.Context, WriteRequest) (agentschema.ToolResult, error)
	Edit(context.Context, EditRequest) (agentschema.ToolResult, error)
}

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
		path := strings.TrimSpace(input.Path)
		if path == "" {
			return agentschema.ToolResult{}, errors.New("write path is required")
		}
		if len(input.Content) > maxMutationFileBytes {
			return agentschema.ToolResult{}, fmt.Errorf("write content exceeds the %d-byte mutation limit", maxMutationFileBytes)
		}
		res, err := adapter.Write(ctx, WriteRequest{Path: path, Content: input.Content})
		if err == nil && res.Status == "" {
			res.Status = agentschema.ToolResultSuccess
		}
		return res, err
	})
	return agenttool.ToolDefinition{Tool: tool, Descriptor: writeDescriptor(options...), ImplementationIdentity: toolsetIdentity("tools.write", adapter.Identity())}, err
}

type editInput struct {
	Path      string           `json:"path" jsonschema:"maxLength=4096" jsonschema_description:"Project-relative path, or absolute path inside the current Project, of the single file to edit or delete. Emit this field before operation or edits."`
	Operation EditOperation    `json:"operation,omitempty" jsonschema:"enum=replace,enum=delete" jsonschema_description:"Optional operation. Omit for replace. Explicit delete takes precedence over edits."`
	Edits     []editEntryInput `json:"edits,omitempty" jsonschema:"minItems=1,maxItems=256" jsonschema_description:"Required for replace: non-overlapping exact replacements evaluated against the same original file snapshot and committed together. When operation=delete, supplied edits are ignored and reported in the successful result."`
}

type editEntryInput struct {
	OldString  string `json:"old_string" jsonschema:"maxLength=4194304" jsonschema_description:"Exact non-empty text to replace in the original file snapshot."`
	NewString  string `json:"new_string" jsonschema:"maxLength=4194304" jsonschema_description:"Replacement text; an empty string deletes the matched text."`
	ReplaceAll bool   `json:"replace_all,omitempty" jsonschema_description:"Replace every exact occurrence in the original snapshot; otherwise old_string must match exactly once."`
}

func Edit(adapter MutationAdapter, options ...DefinitionOption) (agenttool.ToolDefinition, error) {
	if adapter == nil {
		return agenttool.ToolDefinition{}, errors.New("edit MutationAdapter is nil")
	}
	if err := validateAdapterIdentity("edit MutationAdapter", adapter.Identity()); err != nil {
		return agenttool.ToolDefinition{}, err
	}
	tool, err := agenttool.InferTool("edit", "Replace text in or delete one workspace file as one atomic, reviewable change. Omit operation for ordinary replacement and provide edits. Explicit operation=delete takes precedence: the file is deleted, supplied edits are ignored, and the successful result reports that normalization. For replacement, every edits item is matched against the same current file snapshot, not against earlier replacements in the list. Without replace_all, old_string must occur exactly once. All ranges must be non-overlapping; if any item is invalid, the file is not changed. The file may have changed since an earlier read as long as every old_string still matches the current content exactly as required.", func(ctx context.Context, input editInput) (agentschema.ToolResult, error) {
		path := strings.TrimSpace(input.Path)
		if path == "" {
			return agentschema.ToolResult{}, errors.New("edit path is required")
		}
		op := EditOperation(strings.TrimSpace(string(input.Operation)))
		ignored := 0
		switch op {
		case "", EditOperationReplace:
			op = EditOperationReplace
			if len(input.Edits) == 0 {
				return agentschema.ToolResult{}, errors.New("edit replace requires at least one edits item")
			}
			if len(input.Edits) > maxMutationEdits {
				return agentschema.ToolResult{}, fmt.Errorf("edit exceeds the %d-item mutation limit", maxMutationEdits)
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
		res, err := adapter.Edit(ctx, EditRequest{Path: path, Operation: op, Edits: reps, IgnoredEditCount: ignored})
		if err == nil && res.Status == "" {
			res.Status = agentschema.ToolResultSuccess
		}
		return res, err
	})
	return agenttool.ToolDefinition{Tool: tool, Descriptor: writeDescriptor(options...), ImplementationIdentity: toolsetIdentity("tools.edit", adapter.Identity())}, err
}
