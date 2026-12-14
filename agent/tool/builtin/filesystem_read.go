package builtin

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
	"github.com/invopop/jsonschema"
)

const (
	readToolContractVersion      = 4
	maxReadImageBytes            = 20 << 20
	filesystemDirectoryReadBatch = 256
)

type ReadResult struct {
	Path           string
	Kind           string
	Content        string
	Attachments    []agentschema.Attachment
	Artifacts      []agentschema.ToolArtifactRef
	Offset         int
	ByteOffset     int
	Limit          int
	Total          int
	Truncated      bool
	NextOffset     int
	NextByteOffset int
	Unit           string
}

type ReadMatcher func(context.Context, string) (bool, error)

type ReadAdapter interface {
	Identity() agentschema.CapabilityIdentity
	Name() string
	Parameters() *jsonschema.Schema
	Match(context.Context, string) (bool, error)
	Read(context.Context, string) (ReadResult, error)
}

type typedReadAdapter[T any] struct {
	identity   agentschema.CapabilityIdentity
	name       string
	parameters *jsonschema.Schema
	match      ReadMatcher
	invoke     func(context.Context, T) (ReadResult, error)
}

func NewReadAdapter[T any](identity agentschema.CapabilityIdentity, name string, match ReadMatcher, invoke func(context.Context, T) (ReadResult, error)) (ReadAdapter, error) {
	if err := validateAdapterIdentity("read Adapter", identity); err != nil {
		return nil, err
	}
	name = strings.TrimSpace(name)
	if name == "" || match == nil || invoke == nil {
		return nil, fmt.Errorf("read adapter %q requires name, matcher, and implementation", name)
	}
	schema, err := reflectedToolSchema[T]()
	if err != nil {
		return nil, fmt.Errorf("build read adapter %q schema: %w", name, err)
	}
	return &typedReadAdapter[T]{identity: identity, name: name, parameters: schema, match: match, invoke: invoke}, nil
}

func (a *typedReadAdapter[T]) Identity() agentschema.CapabilityIdentity {
	if a == nil {
		return agentschema.CapabilityIdentity{}
	}
	return a.identity
}
func (a *typedReadAdapter[T]) Name() string { return a.name }
func (a *typedReadAdapter[T]) Parameters() *jsonschema.Schema {
	if a == nil || a.parameters == nil {
		return nil
	}
	p, _ := agentschema.NewParamsOneOfByJSONSchema(a.parameters).ToJSONSchema()
	return p
}
func (a *typedReadAdapter[T]) Match(ctx context.Context, p string) (bool, error) {
	if a == nil || a.match == nil {
		return false, errors.New("read adapter is not configured")
	}
	return a.match(ctx, p)
}
func (a *typedReadAdapter[T]) Read(ctx context.Context, args string) (ReadResult, error) {
	if a == nil || a.invoke == nil {
		return ReadResult{}, errors.New("read adapter is not configured")
	}
	in, err := normalizeAndDecode[T](args)
	if err != nil {
		return ReadResult{}, fmt.Errorf("decode %s read arguments: %w", a.name, err)
	}
	return a.invoke(ctx, in)
}

type readTool struct {
	adapters       []ReadAdapter
	schema         *jsonschema.Schema
	desc           string
	maxResultBytes int
}

func Read(adapters []ReadAdapter, options ...DefinitionOption) (agenttool.ToolDefinition, error) {
	desc := readDescriptor(options...)
	tool, err := newReadTool(adapters, desc.MaxResultBytes)
	if err != nil {
		return agenttool.ToolDefinition{}, err
	}
	ids := make([]agentschema.CapabilityIdentity, len(adapters))
	for i, a := range adapters {
		ids[i] = a.Identity()
	}
	return agenttool.ToolDefinition{
		Tool: tool, Descriptor: desc,
		ImplementationIdentity: toolsetIdentity("tools.read", struct {
			Contract int
			Adapters []agentschema.CapabilityIdentity
		}{readToolContractVersion, ids}),
	}, nil
}

func newReadTool(adapters []ReadAdapter, maxResultBytes int) (*readTool, error) {
	if len(adapters) == 0 {
		return nil, errors.New("read requires at least one adapter")
	}
	seen := make(map[string]struct{}, len(adapters))
	selected, names := make([]ReadAdapter, 0, len(adapters)), make([]string, 0, len(adapters))
	for _, a := range adapters {
		if a == nil {
			return nil, errors.New("read adapter is nil")
		}
		if err := validateAdapterIdentity("read Adapter", a.Identity()); err != nil {
			return nil, err
		}
		name := strings.TrimSpace(a.Name())
		if name == "" {
			return nil, errors.New("read adapter has no stable name")
		}
		if _, dup := seen[name]; dup {
			return nil, fmt.Errorf("duplicate read adapter %q", name)
		}
		if a.Parameters() == nil {
			return nil, fmt.Errorf("read adapter %q has no parameter schema", name)
		}
		seen[name] = struct{}{}
		selected, names = append(selected, a), append(names, name)
	}
	schema, err := readAdapterSchema(selected)
	if err != nil {
		return nil, err
	}
	sort.Strings(names)
	return &readTool{
		adapters: selected, schema: schema, maxResultBytes: maxResultBytes,
		desc: "Read one bounded resource using the parameters supported by its registered adapter. HTTP(S) URLs are not supported; use web_fetch. Available adapters: " + strings.Join(names, ", ") + ".",
	}, nil
}

func (t *readTool) Info(context.Context) (*agentschema.ToolInfo, error) {
	if t == nil || t.schema == nil {
		return nil, errors.New("read tool is not configured")
	}
	return &agentschema.ToolInfo{Name: "read", Desc: t.desc, ParamsOneOf: agentschema.NewParamsOneOfByJSONSchema(t.schema)}, nil
}

func (t *readTool) Run(ctx context.Context, args string, _ ...agenttool.ToolOption) (agentschema.ToolResult, error) {
	info, err := t.Info(ctx)
	if err != nil {
		return agentschema.ToolResult{}, err
	}
	if args, err = agenttool.NormalizeToolArguments(info, args); err != nil {
		return agentschema.ToolResult{}, fmt.Errorf("decode read arguments: %w", err)
	}
	resourcePath, err := readPathArgument(args)
	if err != nil {
		return agentschema.ToolResult{}, err
	}
	lower := strings.ToLower(resourcePath)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		return agentschema.ToolResult{}, errors.New("read does not support HTTP(S) resources; use web_fetch")
	}
	var matched ReadAdapter
	var matchErr, notFoundErr error
	for _, a := range t.adapters {
		owns, err := a.Match(ctx, resourcePath)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				if notFoundErr == nil {
					notFoundErr = err
				}
			} else if matchErr == nil {
				matchErr = err
			}
			continue
		}
		if !owns {
			continue
		}
		if matched != nil {
			return agentschema.ToolResult{}, fmt.Errorf("read path %q is ambiguous between adapters %q and %q", resourcePath, matched.Name(), a.Name())
		}
		matched = a
	}
	if matched == nil {
		if matchErr != nil {
			return agentschema.ToolResult{}, matchErr
		}
		if notFoundErr != nil {
			return projectReadNotFound(resourcePath, "unresolved", notFoundErr, t.maxResultBytes), nil
		}
		return agentschema.ToolResult{}, fmt.Errorf("no read adapter accepts path %q", resourcePath)
	}
	res, err := matched.Read(ctx, args)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return projectReadNotFound(resourcePath, matched.Name(), err, t.maxResultBytes), nil
		}
		return agentschema.ToolResult{}, err
	}
	if strings.TrimSpace(res.Path) == "" {
		res.Path = resourcePath
	}
	if strings.TrimSpace(res.Kind) == "" {
		res.Kind = matched.Name()
	}
	return projectReadResult(res, t.maxResultBytes)
}

func projectReadNotFound(resourcePath, kind string, cause error, maxResultBytes int) agentschema.ToolResult {
	diag := strings.ToValidUTF8(cause.Error(), "\uFFFD")
	modelContent := diag
	var details json.RawMessage
	if enc, err := json.Marshal(readEnvelope{Schema: "resource.read.v1", Status: "not_found", Source: readSource{Kind: kind, Path: resourcePath}}); err == nil {
		details = enc
		if cand := string(enc) + "\n" + diag; maxResultBytes <= 0 || len(cand) <= maxResultBytes {
			modelContent = cand
		}
		if maxResultBytes > 0 && len(details) > maxResultBytes {
			details = nil
		}
	}
	if maxResultBytes > 0 && len(modelContent) > maxResultBytes {
		modelContent = truncateUTF8(modelContent, maxResultBytes)
	}
	return agentschema.ToolResult{ModelContent: modelContent, DisplayContent: modelContent, Details: details, Status: agentschema.ToolResultSuccess}
}

func encodeReadToolResult(projected ReadResult, content string) (agentschema.ToolResult, error) {
	enc, err := json.Marshal(readResultEnvelope(projected))
	if err != nil {
		return agentschema.ToolResult{}, fmt.Errorf("serialize read result: %w", err)
	}
	mc := string(enc)
	if content != "" {
		mc += "\n" + content
	}
	return agentschema.ToolResult{ModelContent: mc, DisplayContent: mc, Details: enc, Attachments: projected.Attachments, Artifacts: projected.Artifacts, Status: agentschema.ToolResultSuccess}, nil
}

func projectReadResult(result ReadResult, maxResultBytes int) (agentschema.ToolResult, error) {
	lines := splitResultLines(result.Content)
	returned := result.Limit
	if returned <= 0 || returned > len(lines) {
		returned = len(lines)
	}
	res, best, err := fitToolResultBudget(returned, maxResultBytes, func(visible int) (agentschema.ToolResult, error) {
		p := result
		p.Content, p.Limit, p.Truncated = strings.Join(lines[:visible], ""), visible, result.Truncated || visible < returned
		if visible < returned && p.Offset > 0 {
			p.NextOffset, p.NextByteOffset = p.Offset+visible, 0
		} else if !p.Truncated {
			p.NextOffset, p.NextByteOffset = 0, 0
		}
		content := p.Content
		if p.Offset > 0 {
			content = lineNumbers(content, p.Offset)
		}
		return encodeReadToolResult(p, content)
	})
	if err != nil {
		return agentschema.ToolResult{}, err
	}
	if best < 0 {
		return agentschema.ToolResult{}, fmt.Errorf("read result metadata exceeds the %d-byte result limit", maxResultBytes)
	}
	if returned > 0 && best == 0 {
		return projectReadLineFragment(result, lines[0], maxResultBytes)
	}
	return res, nil
}

func projectReadLineFragment(result ReadResult, line string, maxResultBytes int) (agentschema.ToolResult, error) {
	low, high, bestBytes := 1, len(line)-1, 0
	var best agentschema.ToolResult
	for low <= high {
		probe := low + (high-low)/2
		mid := probe
		for mid > 0 && !utf8.ValidString(line[:mid]) {
			mid--
		}
		if mid == 0 {
			low = probe + 1
			continue
		}
		p := result
		p.Content, p.Limit, p.Truncated, p.NextOffset, p.NextByteOffset = line[:mid], 1, true, result.Offset, result.ByteOffset+mid
		cand, err := encodeReadToolResult(p, lineNumbers(p.Content, p.Offset))
		if err != nil {
			return agentschema.ToolResult{}, err
		}
		if len(cand.ModelContent) <= maxResultBytes && len(cand.Details) <= maxResultBytes {
			best, bestBytes, low = cand, mid, probe+1
		} else {
			high = probe - 1
		}
	}
	if bestBytes == 0 {
		return agentschema.ToolResult{}, fmt.Errorf("read result metadata leaves no room for a UTF-8 line fragment within the %d-byte result limit", maxResultBytes)
	}
	return best, nil
}

func splitResultLines(content string) []string {
	if content == "" {
		return nil
	}
	lines := strings.SplitAfter(content, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

type readSource struct {
	Kind string `json:"kind"`
	Path string `json:"path"`
}
type readLimits struct {
	Offset         int    `json:"offset,omitempty"`
	ByteOffset     int    `json:"byte_offset,omitempty"`
	Returned       int    `json:"returned,omitempty"`
	Total          int    `json:"total,omitempty"`
	Truncated      bool   `json:"truncated"`
	NextOffset     int    `json:"next_offset,omitempty"`
	NextByteOffset int    `json:"next_byte_offset,omitempty"`
	Unit           string `json:"unit,omitempty"`
}
type readRecovery struct {
	Retryable  bool   `json:"retryable"`
	Suggestion string `json:"suggestion"`
}
type readEnvelope struct {
	Schema   string        `json:"schema"`
	Status   string        `json:"status"`
	Source   readSource    `json:"source"`
	Limits   readLimits    `json:"limits"`
	Recovery *readRecovery `json:"recovery,omitempty"`
}

func readResultEnvelope(r ReadResult) readEnvelope {
	status, rec := "success", (*readRecovery)(nil)
	if r.Truncated {
		status = "partial"
		sug := "Narrow the resource path or requested limit."
		if r.NextOffset > 0 && r.NextByteOffset > 0 {
			sug = fmt.Sprintf("Continue with offset=%d and byte_offset=%d.", r.NextOffset, r.NextByteOffset)
		} else if r.NextOffset > 0 {
			sug = fmt.Sprintf("Continue with offset=%d.", r.NextOffset)
		}
		rec = &readRecovery{Retryable: true, Suggestion: sug}
	}
	return readEnvelope{
		Schema: "resource.read.v1", Status: status, Source: readSource{Kind: r.Kind, Path: r.Path},
		Limits: readLimits{Offset: r.Offset, ByteOffset: r.ByteOffset, Returned: r.Limit, Total: r.Total, Truncated: r.Truncated, NextOffset: r.NextOffset, NextByteOffset: r.NextByteOffset, Unit: r.Unit},
		Recovery: rec,
	}
}

func readAdapterSchema(adapters []ReadAdapter) (*jsonschema.Schema, error) {
	merged, err := reflectedToolSchema[struct{}]()
	if err != nil {
		return nil, err
	}
	type propContract struct {
		adapter, schema string
		param           *jsonschema.Schema
		required        bool
		count           int
		descs           []string
	}
	contracts := make(map[string]propContract)
	for _, a := range adapters {
		s := a.Parameters()
		if s == nil || s.Type != "object" || s.Properties == nil || len(s.OneOf) != 0 || len(s.AnyOf) != 0 || len(s.AllOf) != 0 {
			return nil, fmt.Errorf("read adapter %q must expose object properties directly", a.Name())
		}
		req := make(map[string]bool, len(s.Required))
		for _, k := range s.Required {
			req[k] = true
		}
		for p := s.Properties.Oldest(); p != nil; p = p.Next() {
			enc, err := canonicalReadPropertySchema(p.Value)
			if err != nil {
				return nil, fmt.Errorf("canonicalize read adapter %q parameter %q: %w", a.Name(), p.Key, err)
			}
			c, exists := contracts[p.Key]
			if exists && (c.schema != enc || c.required != req[p.Key]) {
				return nil, fmt.Errorf("read parameter %q has conflicting contracts in adapters %q and %q", p.Key, c.adapter, a.Name())
			}
			if !exists {
				c = propContract{adapter: a.Name(), schema: enc, param: p.Value, required: req[p.Key]}
			}
			c.count++
			if p.Value != nil && p.Value.Description != "" {
				c.descs = append(c.descs, a.Name()+": "+p.Value.Description)
			}
			contracts[p.Key] = c
		}
	}
	names := make([]string, 0, len(contracts))
	for k := range contracts {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		c := contracts[k]
		if c.param != nil {
			sort.Strings(c.descs)
			c.param.Description = strings.Join(c.descs, "\n")
		}
		merged.Properties.Set(k, c.param)
		if c.required && c.count == len(adapters) {
			merged.Required = append(merged.Required, k)
		}
	}
	return merged, nil
}

func canonicalReadPropertySchema(s *jsonschema.Schema) (string, error) {
	if s == nil {
		return "null", nil
	}
	cp := *s
	cp.Title, cp.Description = "", ""
	enc, err := json.Marshal(&cp)
	return string(enc), err
}

func readPathArgument(args string) (string, error) {
	var in struct{ Path string `json:"path"` }
	if err := json.Unmarshal([]byte(args), &in); err != nil {
		return "", fmt.Errorf("decode read path: %w", err)
	}
	if in.Path = strings.TrimSpace(in.Path); in.Path == "" {
		return "", errors.New("read path is required")
	}
	return in.Path, nil
}

// --- LocalFileAdapter, DirectoryAdapter, Image reading & Directory scan ---

type localFileReadInput struct {
	Path       string `json:"path" jsonschema_description:"Project-relative or absolute local file path. Reads UTF-8 text or views PNG, JPEG, GIF, and WebP images (up to 20 MiB). Image bytes are sent to the model; line parameters apply only to text. External paths remain subject to permission."`
	Offset     int    `json:"offset,omitempty" jsonschema:"minimum=1" jsonschema_description:"One-based first line to return; defaults to 1."`
	ByteOffset int    `json:"byte_offset,omitempty" jsonschema:"minimum=0" jsonschema_description:"Zero-based UTF-8 byte offset within the selected first line, used only with an exact next_byte_offset continuation."`
	Limit      int    `json:"limit,omitempty" jsonschema:"minimum=1" jsonschema_description:"Maximum selected lines to return; defaults to 2000."`
}

func LocalFileAdapter(ws *LocalWorkspace) (ReadAdapter, error) {
	if ws == nil {
		return nil, errors.New("local file adapter workspace is nil")
	}
	return NewReadAdapter(toolsetIdentity("tools.read.local_file", ws.Identity()), "local_file", func(ctx context.Context, in string) (bool, error) {
		if err := contextError(ctx); err != nil || hasResourceScheme(in) {
			return false, err
		}
		t, err := ws.resolveReadPath(in, false)
		return err == nil && t.info.Mode().IsRegular(), err
	}, ws.readFile)
}

func (ws *LocalWorkspace) readFile(ctx context.Context, in localFileReadInput) (ReadResult, error) {
	tgt, err := ws.resolveReadPath(in.Path, false)
	if err != nil {
		return ReadResult{}, err
	}
	if !tgt.info.Mode().IsRegular() {
		return ReadResult{}, fmt.Errorf("read local_file only supports regular files: %s", tgt.display)
	}
	limits := ws.Limits()
	offset, limit := max(1, in.Offset), in.Limit
	if limit <= 0 {
		limit = limits.DefaultReadLines
	}
	f, err := os.Open(tgt.absolute)
	if err != nil {
		return ReadResult{}, fmt.Errorf("open filesystem file %s: %w", tgt.display, err)
	}
	defer f.Close()
	var hdr [512]byte
	n, err := f.ReadAt(hdr[:], 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return ReadResult{}, fmt.Errorf("inspect filesystem file %s: %w", tgt.display, err)
	}
	if agentschema.IsNativeImageMediaType(http.DetectContentType(hdr[:n])) {
		return readLocalImage(ctx, tgt, f)
	}
	sel, err := selectReadWindow(ctx, f, offset, in.ByteOffset, limit, limits.MaxResultBytes)
	if err != nil {
		return ReadResult{}, err
	}
	if !utf8.ValidString(sel.content) {
		return ReadResult{}, fmt.Errorf("read local_text only supports UTF-8 text files: %s", tgt.display)
	}
	return ReadResult{
		Path: tgt.display, Kind: "local_text", Content: sel.content, Offset: offset, ByteOffset: in.ByteOffset,
		Limit: sel.returned, Truncated: sel.truncated, NextOffset: sel.nextOffset, NextByteOffset: sel.nextByteOffset,
	}, nil
}

func readLocalImage(ctx context.Context, tgt resolvedReadPath, f *os.File) (ReadResult, error) {
	if tgt.info.Size() > maxReadImageBytes {
		return ReadResult{}, fmt.Errorf("image %s exceeds the %d-byte read limit", tgt.display, maxReadImageBytes)
	}
	store := agenttool.ToolArtifactStoreFromContext(ctx)
	resolver, ok := store.(agenttool.ToolArtifactPathResolver)
	if store == nil || !ok {
		return ReadResult{}, errors.New("image reading requires an artifact store with local path resolution")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxReadImageBytes+1))
	if err != nil {
		return ReadResult{}, fmt.Errorf("read image %s: %w", tgt.display, err)
	}
	if len(data) > maxReadImageBytes {
		return ReadResult{}, fmt.Errorf("image %s exceeds the %d-byte read limit", tgt.display, maxReadImageBytes)
	}
	dim, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || dim.Width <= 0 || dim.Height <= 0 || !agentschema.IsNativeImageMediaType("image/"+format) {
		return ReadResult{}, fmt.Errorf("image %s has invalid or unsupported image data", tgt.display)
	}
	if err := contextError(ctx); err != nil {
		return ReadResult{}, err
	}
	w, err := store.BeginToolArtifact(ctx, agenttool.ToolArtifactRequest{
		ToolName: "read", Purpose: agentschema.ToolArtifactPurposeAttachment, MIMEType: "image/" + format, Extension: format,
		Description: "Immutable image observed by a read tool call",
	})
	if err != nil {
		return ReadResult{}, fmt.Errorf("begin image snapshot: %w", err)
	}
	if _, err := w.Write(data); err != nil {
		_ = w.Abort()
		return ReadResult{}, fmt.Errorf("write image snapshot: %w", err)
	}
	if err := contextError(ctx); err != nil {
		_ = w.Abort()
		return ReadResult{}, err
	}
	ref, err := w.Commit()
	if err != nil {
		_ = w.Abort()
		return ReadResult{}, fmt.Errorf("commit image snapshot: %w", err)
	}
	ref.EstimatedTokens = 0
	rtPath, err := resolver.ResolveToolArtifactPath(ctx, ref.ReadablePath)
	if err != nil {
		return ReadResult{}, fmt.Errorf("resolve image snapshot: %w", err)
	}
	slog.InfoContext(ctx, "read image snapshot", "path", tgt.display, "width", dim.Width, "height", dim.Height, "bytes", len(data))
	return ReadResult{
		Path: tgt.display, Kind: "local_image",
		Content: fmt.Sprintf("Image loaded for visual inspection (%d x %d). Immutable copy: %s", dim.Width, dim.Height, ref.ReadablePath),
		Attachments: []agentschema.Attachment{{
			ID: ref.ID, Name: filepath.Base(tgt.absolute), MediaType: ref.ContentType, Size: ref.EstimatedBytes,
			Path: ref.ReadablePath, RuntimePath: rtPath, SHA256: ref.SHA256,
		}},
		Artifacts: []agentschema.ToolArtifactRef{ref},
	}, nil
}

type directoryReadInput struct {
	Path   string `json:"path" jsonschema_description:"Project-relative or absolute local directory path to read. External paths remain subject to permission."`
	Depth  int    `json:"depth,omitempty" jsonschema:"minimum=1" jsonschema_description:"Maximum directory depth; defaults to the filesystem read policy."`
	Hidden bool   `json:"hidden,omitempty" jsonschema_description:"Include dot-prefixed entries; defaults to false."`
	Limit  int    `json:"limit,omitempty" jsonschema:"minimum=1" jsonschema_description:"Maximum returned entries; defaults to the filesystem read policy."`
}

func DirectoryAdapter(ws *LocalWorkspace) (ReadAdapter, error) {
	if ws == nil {
		return nil, errors.New("directory adapter workspace is nil")
	}
	return NewReadAdapter(toolsetIdentity("tools.read.directory", ws.Identity()), "directory", func(ctx context.Context, in string) (bool, error) {
		if err := contextError(ctx); err != nil || hasResourceScheme(in) {
			return false, err
		}
		t, err := ws.resolveReadPath(in, true)
		return err == nil && t.info.IsDir(), err
	}, ws.readDirectory)
}

func (ws *LocalWorkspace) readDirectory(ctx context.Context, in directoryReadInput) (ReadResult, error) {
	if strings.TrimSpace(in.Path) == "" {
		in.Path = "."
	}
	tgt, err := ws.resolveReadPath(in.Path, true)
	if err != nil {
		return ReadResult{}, err
	}
	if !tgt.info.IsDir() {
		return ReadResult{}, fmt.Errorf("read directory adapter requires a directory: %s", tgt.display)
	}
	limits := ws.Limits()
	depth, limit := in.Depth, in.Limit
	if depth <= 0 {
		depth = limits.DefaultDirectoryDepth
	}
	if depth > limits.MaxDirectoryDepth {
		return ReadResult{}, fmt.Errorf("directory depth cannot exceed %d", limits.MaxDirectoryDepth)
	}
	if limit <= 0 {
		limit = limits.DefaultDirectoryItems
	}
	if limit > limits.MaxResultEntries {
		return ReadResult{}, fmt.Errorf("directory limit cannot exceed %d", limits.MaxResultEntries)
	}
	rootPath, startDir := ws.root, tgt.relative
	if tgt.scope == FilesystemScopeExternal {
		rootPath, startDir = tgt.absolute, "."
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return ReadResult{}, fmt.Errorf("open filesystem directory %s: %w", tgt.display, err)
	}
	defer root.Close()
	entries, outBytes, truncated, budget := make([]string, 0, min(limit, defaultDirectoryItems)), 0, false, &filesystemScanBudget{}
	var walk func(string, int) error
	walk = func(dir string, level int) error {
		children, err := readFilesystemDirectory(ctx, root, dir, budget)
		if err != nil {
			return fmt.Errorf("read filesystem directory %s: %w", dir, err)
		}
		for _, ch := range children {
			if err := contextError(ctx); err != nil {
				return err
			}
			if !in.Hidden && strings.HasPrefix(ch.Name(), ".") {
				continue
			}
			if !utf8.ValidString(ch.Name()) {
				return fmt.Errorf("directory contains a non-UTF-8 entry under %s", dir)
			}
			if len(entries) >= limit {
				truncated = true
				return nil
			}
			childPath := ch.Name()
			if dir != "." {
				childPath = path.Join(dir, ch.Name())
			}
			entry := childPath
			if tgt.scope == FilesystemScopeExternal {
				entry = filepath.ToSlash(filepath.Join(tgt.absolute, filepath.FromSlash(childPath)))
			}
			if ch.IsDir() {
				entry += "/"
			}
			add := len(entry)
			if len(entries) > 0 {
				add++
			}
			if outBytes+add > limits.MaxResultBytes {
				if len(entries) == 0 {
					return fmt.Errorf("directory entry exceeds the %d-byte result limit", limits.MaxResultBytes)
				}
				truncated = true
				return nil
			}
			entries, outBytes = append(entries, entry), outBytes+add
			if ch.IsDir() && level < depth {
				if err := walk(childPath, level+1); err != nil || truncated {
					return err
				}
			}
		}
		return nil
	}
	if err := walk(startDir, 1); err != nil {
		return ReadResult{}, err
	}
	res := ReadResult{Path: tgt.display, Kind: "directory", Content: strings.Join(entries, "\n"), Limit: len(entries), Truncated: truncated}
	if !truncated {
		res.Total = len(entries)
	}
	return res, nil
}

type filesystemScanBudget struct{ entries int }

func readFilesystemDirectory(ctx context.Context, root *os.Root, dir string, budget *filesystemScanBudget) ([]fs.DirEntry, error) {
	if err := contextError(ctx); err != nil {
		return nil, err
	}
	f, err := root.Open(filepath.FromSlash(dir))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	entries := make([]fs.DirEntry, 0, filesystemDirectoryReadBatch)
	for {
		if err := contextError(ctx); err != nil {
			return nil, err
		}
		batch, rerr := f.ReadDir(filesystemDirectoryReadBatch)
		if len(batch) > 0 {
			budget.entries += len(batch)
			if budget.entries > maxFilesystemScanEntries {
				return nil, fmt.Errorf("filesystem directory scan exceeds %d entries; narrow the path", maxFilesystemScanEntries)
			}
			entries = append(entries, batch...)
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			return nil, rerr
		}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	return entries, nil
}

type readWindowSelection struct {
	content                                string
	returned, nextOffset, nextByteOffset   int
	truncated                              bool
}

func selectReadWindow(ctx context.Context, src io.Reader, offset, byteOffset, limit, maxBytes int) (readWindowSelection, error) {
	reader := bufio.NewReaderSize(src, 64*1024)
	var selected strings.Builder
	for line, selLines := 1, 0; ; {
		if err := contextError(ctx); err != nil {
			return readWindowSelection{}, err
		}
		selecting := line >= offset && selLines < limit
		var cur strings.Builder
		lineBytes := 0
		for {
			frag, err := reader.ReadSlice('\n')
			fragStart := lineBytes
			lineBytes += len(frag)
			if selecting && len(frag) > 0 {
				vis, visStart := frag, fragStart
				if line == offset && byteOffset > fragStart {
					drop := min(byteOffset-fragStart, len(frag))
					vis, visStart = frag[drop:], visStart+drop
				}
				if line == offset && visStart == byteOffset && len(vis) > 0 && !utf8.RuneStart(vis[0]) {
					return readWindowSelection{}, fmt.Errorf("read byte_offset=%d is not on a UTF-8 boundary", byteOffset)
				}
				if len(vis) > maxBytes-selected.Len()-cur.Len() {
					combined := cur.String() + string(vis)
					pref := min(maxBytes-selected.Len(), len(combined))
					for pref > 0 && !utf8.ValidString(combined[:pref]) {
						pref--
					}
					if pref == 0 && selLines > 0 {
						return readWindowSelection{content: selected.String(), returned: selLines, truncated: true, nextOffset: line}, nil
					}
					if pref == 0 {
						return readWindowSelection{}, fmt.Errorf("read result budget %d leaves no room for one UTF-8 character", maxBytes)
					}
					visBase := 0
					if line == offset {
						visBase = byteOffset
					}
					selected.WriteString(combined[:pref])
					return readWindowSelection{content: selected.String(), returned: selLines + 1, truncated: true, nextOffset: line, nextByteOffset: visBase + pref}, nil
				}
				cur.Write(vis)
			}
			lineEnded := len(frag) > 0 && frag[len(frag)-1] == '\n'
			if lineEnded || (errors.Is(err, io.EOF) && len(frag) > 0) {
				if selecting {
					bodyBytes := lineBytes
					if lineEnded {
						bodyBytes--
					}
					if line == offset && byteOffset > bodyBytes {
						return readWindowSelection{}, fmt.Errorf("read byte_offset=%d exceeds line %d length", byteOffset, offset)
					}
					selected.WriteString(cur.String())
					selLines++
				}
				line++
			}
			if err == nil || errors.Is(err, bufio.ErrBufferFull) {
				if lineEnded {
					break
				}
				continue
			}
			if !errors.Is(err, io.EOF) {
				return readWindowSelection{}, fmt.Errorf("read filesystem file: %w", err)
			}
			if len(frag) == 0 {
				return readWindowSelection{content: selected.String(), returned: selLines}, nil
			}
			break
		}
		if selLines >= limit {
			_, peekErr := reader.Peek(1)
			sel := readWindowSelection{content: selected.String(), returned: selLines, truncated: peekErr == nil}
			if sel.truncated {
				sel.nextOffset = line
			}
			return sel, nil
		}
	}
}

func hasResourceScheme(v string) bool {
	v = strings.TrimSpace(v)
	sep := strings.Index(v, "://")
	if sep <= 0 {
		return false
	}
	for _, ch := range v[:sep] {
		if !((ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '+' || ch == '-' || ch == '.') {
			return false
		}
	}
	return true
}
