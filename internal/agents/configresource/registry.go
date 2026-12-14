// Package configresource exposes the typed config_read and config_apply tools.
package configresource

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"reflect"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"denova/config"

	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
	"github.com/invopop/jsonschema"
)

const (
	opDescribe, opList, opGet, opCreate, opUpdate, opDelete = "describe", "list", "get", "create", "update", "delete"
	defaultToolResultMaxBytes                               = config.DefaultAgentToolResultLimitKB * 1024
)

var (
	errMissing = errors.New("config resource not found")
	crudOps    = []string{opList, opGet, opCreate, opUpdate, opDelete}
)

type descriptor struct {
	Name          string   `json:"name"`
	Description   string   `json:"description"`
	Scopes        []string `json:"scopes,omitempty"`
	Operations    []string `json:"operations"`
	RevisionField string   `json:"revision_field,omitempty"`
	Reference     string   `json:"reference,omitempty"`
}

type readRequest struct {
	Operation, Resource, Scope, Query, Cursor string
	IDs                                       []string
	Limit, ResultMaxBytes                     int
}

type mutation struct {
	Operation, Resource, ID, Scope, Revision string
	Value                                    map[string]any
}

type catalog struct {
	Items    []any
	Metadata any
}

func newCatalog[T any](items []T) catalog {
	out := make([]any, len(items))
	for i := range items {
		out[i] = items[i]
	}
	return catalog{Items: out}
}

type readFailure struct {
	ID      string `json:"id"`
	Message string `json:"message"`
}

type mutationReceipt struct {
	Resource  string `json:"resource"`
	Operation string `json:"operation"`
	ID        string `json:"id"`
	Revision  string `json:"revision,omitempty"`
}

type resourceHandler struct {
	desc  descriptor
	list  func(context.Context, readRequest) (catalog, error)
	get   func(context.Context, readRequest) (any, error)
	apply func(context.Context, mutation) (mutationReceipt, error)
}

type registry struct {
	handlers map[string]resourceHandler
	names    []string
}

func newRegistry(handlers ...resourceHandler) *registry {
	r := &registry{handlers: make(map[string]resourceHandler, len(handlers)), names: make([]string, 0, len(handlers))}
	for _, h := range handlers {
		r.handlers[h.desc.Name] = h
		r.names = append(r.names, h.desc.Name)
	}
	sort.Strings(r.names)
	return r
}

type configReadInput struct {
	Operation string   `json:"operation" jsonschema:"enum=describe,enum=list,enum=get" jsonschema_description:"describe returns resource contracts; list returns a cursor-paginated catalog; get reads exact IDs with partial-success reporting."`
	Resource  string   `json:"resource,omitempty" jsonschema_description:"Exact registered resource name from the enum, not a UI page name. Omit only when operation=describe to inspect every available resource."`
	IDs       []string `json:"ids,omitempty" jsonschema_description:"Exact resource IDs for operation=get. There is no arbitrary item-count limit; large responses continue with next_cursor."`
	Scope     string   `json:"scope,omitempty" jsonschema_description:"Optional resource scope, such as user or workspace."`
	Query     string   `json:"query,omitempty" jsonschema_description:"Optional adapter-specific catalog filter."`
	Cursor    string   `json:"cursor,omitempty" jsonschema_description:"Opaque continuation cursor returned by an earlier identical list or get request."`
	Limit     int      `json:"limit,omitempty" jsonschema:"minimum=1" jsonschema_description:"Optional page size. The shared tool-result byte budget may return fewer items with next_cursor."`
}

type configApplyInput struct {
	Operation string         `json:"operation" jsonschema:"enum=create,enum=update,enum=delete" jsonschema_description:"One independently committed mutation."`
	Resource  string         `json:"resource" jsonschema_description:"Exact registered resource name from the enum and config_read describe, not a UI page name."`
	ID        string         `json:"id,omitempty" jsonschema_description:"Exact resource ID; required for update and delete."`
	Scope     string         `json:"scope,omitempty" jsonschema_description:"Required for scoped resources such as skill and agent_profile."`
	Revision  string         `json:"revision,omitempty" jsonschema_description:"Required for update and delete, and for agent_profile SubAgent create; custom Agent create has the same exact-scope revision requirement. Copy it from config_read."`
	Value     map[string]any `json:"value,omitempty" jsonschema_description:"Complete create/update value documented by the resource Skill reference; agent_profile delete requires value.kind."`
}

// NewTools constructs the shared configuration tools over the typed resource registry.
func NewTools(cfg *config.Config, maxResultBytes int) ([]agenttool.ToolDefinition, error) {
	if cfg == nil {
		cfg = &config.Config{}
	}
	if maxResultBytes <= 0 {
		maxResultBytes = defaultToolResultMaxBytes
	}
	reg := buildRegistry(cfg)
	enumOpt := agenttool.WithSchemaModifier(func(name string, _ reflect.Type, _ reflect.StructTag, s *jsonschema.Schema) {
		if name == "resource" {
			s.Enum = make([]any, len(reg.names))
			for i, n := range reg.names {
				s.Enum[i] = n
			}
		}
	})
	readTool, err := agenttool.InferTool("config_read",
		"Inspect, list, or read Denova configuration resources through one typed registry. List and large exact reads return stable continuation cursors. A single oversized item occupies its own page; when the result includes a complete-output artifact, use read on its path to retrieve the full page and continuation cursor. Exact reads return existing items plus missing_ids/failures; only an entirely unsuccessful completed request fails. Call operation=describe before using an unfamiliar resource and keep returned revisions for later mutations.",
		func(ctx context.Context, in configReadInput) (string, error) {
			val, err := reg.read(ctx, readRequest{in.Operation, in.Resource, in.Scope, in.Query, in.Cursor, in.IDs, in.Limit, maxResultBytes})
			if err != nil {
				return "", err
			}
			b, err := json.Marshal(val)
			return string(b), err
		}, enumOpt)
	if err != nil {
		return nil, err
	}
	applyTool, err := agenttool.InferTool("config_apply",
		"Create, update, or delete exactly one Denova configuration resource. Updates, deletes, and agent_profile SubAgent creates require the latest revision from config_read; custom Agent creates use the same requirement. agent_profile deletes require value.kind. Resource-specific value shapes live in the configuration Skill references.",
		func(ctx context.Context, in configApplyInput) (agentschema.ToolResult, error) {
			rec, err := reg.apply(ctx, mutation{in.Operation, in.Resource, in.ID, in.Scope, in.Revision, in.Value})
			if err != nil {
				return agentschema.ToolResult{}, err
			}
			b, err := json.Marshal(struct {
				Schema string `json:"schema"`
				Status string `json:"status"`
				mutationReceipt
			}{"config.mutation_receipt.v1", "applied", rec})
			if err != nil {
				return agentschema.ToolResult{}, err
			}
			res := agentschema.TextToolResult(string(b))
			res.Details, res.Metadata.Target = b, rec.ID
			return res, nil
		}, enumOpt)
	if err != nil {
		return nil, err
	}
	defs := []agenttool.ToolDefinition{
		{Tool: readTool, Descriptor: agenttool.ToolDescriptor{
			Source: agenttool.ToolSourceRead, Capability: config.AgentToolConfigRead, Execution: agenttool.ToolExecutionParallelRead,
			MutationScope: agenttool.ToolMutationNone, PostCheck: agenttool.ToolPostCheckNone, Recovery: agenttool.ToolRecoveryReadOnly,
			ResultRecoveryKind: agentschema.ToolResultRecoveryRerun, ResultProjection: agentschema.ToolResultBoundedModelContext,
			ResultRetention: agentschema.ToolResultDeferred, Steering: agenttool.SteeringFinishCurrent, MaxResultBytes: maxResultBytes,
		}},
		{Tool: applyTool, Descriptor: agenttool.ToolDescriptor{
			Source: agenttool.ToolSourceWrite, Capability: config.AgentToolConfigApply, Execution: agenttool.ToolExecutionConfigExclusive,
			MutationScope: agenttool.ToolMutationConfig, PostCheck: agenttool.ToolPostCheckConfigRevision, Recovery: agenttool.ToolRecoveryReconcilable,
			ResultProjection: agentschema.ToolResultBoundedModelContext, ResultRetention: agentschema.ToolResultProtected,
			Steering: agenttool.SteeringFinishCurrent, MaxResultBytes: maxResultBytes,
		}},
	}
	for i := range defs {
		if err := defs[i].Validate(context.Background()); err != nil {
			return nil, err
		}
	}
	return defs, nil
}

func (r *registry) resolve(name, op, scope string) (resourceHandler, error) {
	if name = strings.TrimSpace(name); name == "" {
		return resourceHandler{}, errors.New("config resource is required")
	}
	h, ok := r.handlers[name]
	if !ok {
		return resourceHandler{}, fmt.Errorf("unknown config resource %q; available: %s", name, strings.Join(r.names, ", "))
	}
	if op != "" && !slices.Contains(h.desc.Operations, op) {
		return resourceHandler{}, fmt.Errorf("config resource %q does not support operation %q", name, op)
	}
	if scope != "" && len(h.desc.Scopes) != 0 && !slices.Contains(h.desc.Scopes, scope) {
		return resourceHandler{}, fmt.Errorf("config resource %q does not support scope %q; available: %s", name, scope, strings.Join(h.desc.Scopes, ", "))
	}
	return h, nil
}

func (r *registry) read(ctx context.Context, req readRequest) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if req.Operation = strings.TrimSpace(req.Operation); req.Operation == "" {
		req.Operation = opList
	}
	req.Resource, req.Scope, req.Query, req.Cursor = strings.TrimSpace(req.Resource), strings.TrimSpace(req.Scope), strings.TrimSpace(req.Query), strings.TrimSpace(req.Cursor)
	seen := make(map[string]bool, len(req.IDs))
	ids := make([]string, 0, len(req.IDs))
	for _, v := range req.IDs {
		if v = strings.TrimSpace(v); v != "" && !seen[v] {
			seen[v] = true
			ids = append(ids, v)
		}
	}
	req.IDs = ids
	if req.Limit < 0 {
		return nil, errors.New("config_read limit cannot be negative")
	}
	if req.Operation == opDescribe {
		if req.Resource != "" {
			h, err := r.resolve(req.Resource, "", "")
			return []descriptor{h.desc}, err
		}
		out := make([]descriptor, len(r.names))
		for i, n := range r.names {
			out[i] = r.handlers[n].desc
		}
		return out, nil
	}
	if req.Operation != opList && req.Operation != opGet {
		return nil, fmt.Errorf("unsupported config read operation %q", req.Operation)
	}
	if req.Operation == opGet && len(req.IDs) == 0 {
		return nil, errors.New("config_read get requires at least one id")
	}
	h, err := r.resolve(req.Resource, req.Operation, req.Scope)
	if err != nil {
		return nil, err
	}
	return paginateRead(ctx, h, req)
}

func (r *registry) apply(ctx context.Context, m mutation) (mutationReceipt, error) {
	if err := ctx.Err(); err != nil {
		return mutationReceipt{}, err
	}
	m.Operation, m.Resource = strings.TrimSpace(m.Operation), strings.TrimSpace(m.Resource)
	m.ID, m.Scope, m.Revision = strings.TrimSpace(m.ID), strings.TrimSpace(m.Scope), strings.TrimSpace(m.Revision)
	switch m.Operation {
	case opCreate:
		if len(m.Value) == 0 {
			return mutationReceipt{}, errors.New("config_apply create requires value")
		}
	case opUpdate:
		if m.ID == "" || m.Revision == "" || len(m.Value) == 0 {
			return mutationReceipt{}, errors.New("config_apply update requires id, revision from config_read, and value")
		}
	case opDelete:
		if m.ID == "" || m.Revision == "" {
			return mutationReceipt{}, errors.New("config_apply delete requires id and revision from config_read")
		}
	default:
		return mutationReceipt{}, fmt.Errorf("unsupported config mutation operation %q", m.Operation)
	}
	h, err := r.resolve(m.Resource, m.Operation, m.Scope)
	if err != nil {
		return mutationReceipt{}, err
	}
	return h.apply(ctx, m)
}

type readCursor struct {
	V  int    `json:"v"`
	Op string `json:"op"`
	O  int    `json:"o"`
	S  int    `json:"s,omitempty"`
	F  string `json:"f"`
	H  string `json:"h,omitempty"`
}

type readPage struct {
	Schema     string        `json:"schema"`
	Status     string        `json:"status"`
	Resource   string        `json:"resource"`
	Scope      string        `json:"scope,omitempty"`
	Metadata   any           `json:"metadata,omitempty"`
	Items      []any         `json:"items"`
	MissingIDs []string      `json:"missing_ids,omitempty"`
	Failures   []readFailure `json:"failures,omitempty"`
	Returned   *int          `json:"returned,omitempty"`
	Processed  *int          `json:"processed,omitempty"`
	Total      int           `json:"total"`
	Truncated  bool          `json:"truncated"`
	NextCursor string        `json:"next_cursor,omitempty"`
}

func paginateRead(ctx context.Context, h resourceHandler, req readRequest) (readPage, error) {
	isList := req.Operation == opList
	var cat catalog
	var catHash string
	total := len(req.IDs)
	if isList {
		var err error
		if cat, err = h.list(ctx, req); err != nil {
			return readPage{}, err
		}
		if catHash, err = shortHash(cat); err != nil {
			return readPage{}, err
		}
		total = len(cat.Items)
	}
	fp, _ := shortHash([]any{req.Operation, req.Resource, req.IDs, req.Scope, req.Query})
	cur := readCursor{V: 1, Op: req.Operation, F: fp}
	if req.Cursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(req.Cursor)
		if err != nil || json.Unmarshal(raw, &cur) != nil || cur.V != 1 || cur.Op != req.Operation || cur.O < 0 || cur.S < 0 {
			return readPage{}, errors.New("config_read cursor is invalid")
		}
		if cur.F != fp {
			return readPage{}, errors.New("config_read cursor does not belong to this request")
		}
		if isList && cur.H != "" && cur.H != catHash {
			return readPage{}, errors.New("config_read cursor is stale because the catalog changed; restart list from the first page")
		}
		if cur.O > total {
			return readPage{}, errors.New("config_read cursor is outside the current result set")
		}
	}
	encCur := func(off, ok int) string {
		b, _ := json.Marshal(readCursor{1, req.Operation, off, ok, fp, catHash})
		return base64.RawURLEncoding.EncodeToString(b)
	}
	setN := func(p *readPage, n int) {
		v := n
		if isList {
			p.Returned = &v
		} else {
			p.Processed = &v
		}
	}
	page := readPage{Schema: "config.read.v1", Status: "success", Resource: req.Resource, Scope: req.Scope, Items: []any{}, Total: total}
	if isList {
		page.Schema, page.Metadata = "config.catalog.v1", cat.Metadata
	}
	setN(&page, 0)

	count, successes := 0, cur.S
	for i := cur.O; i < total && (req.Limit <= 0 || count < req.Limit); i++ {
		cand := page
		cand.Items, cand.MissingIDs, cand.Failures = append([]any(nil), page.Items...), append([]string(nil), page.MissingIDs...), append([]readFailure(nil), page.Failures...)
		candOK := successes
		if isList {
			cand.Items = append(cand.Items, cat.Items[i])
		} else {
			id := req.IDs[i]
			item, err := h.get(ctx, readRequest{Operation: req.Operation, Resource: req.Resource, IDs: []string{id}, Scope: req.Scope, Query: req.Query})
			switch {
			case err == nil:
				cand.Items, candOK = append(cand.Items, item), candOK+1
			case errors.Is(err, errMissing) || errors.Is(err, fs.ErrNotExist):
				cand.MissingIDs = append(cand.MissingIDs, id)
			default:
				cand.Failures = append(cand.Failures, readFailure{ID: id, Message: boundedError(err)})
			}
		}
		setN(&cand, count+1)
		cand.Truncated = i+1 < total
		cand.Status, cand.NextCursor = "success", ""
		if cand.Truncated {
			cand.Status, cand.NextCursor = "partial", encCur(i+1, candOK)
		}
		if req.ResultMaxBytes > 0 {
			if b, err := json.Marshal(cand); err != nil || len(b) > req.ResultMaxBytes {
				if count == 0 {
					page, count, successes = cand, 1, candOK
				}
				break
			}
		}
		page, count, successes = cand, count+1, candOK
	}
	page.Truncated = cur.O+count < total
	page.Status, page.NextCursor = "success", ""
	if page.Truncated {
		page.Status, page.NextCursor = "partial", encCur(cur.O+count, successes)
	} else if !isList && (len(page.MissingIDs) > 0 || len(page.Failures) > 0) {
		page.Status = "partial"
	}
	if !isList && !page.Truncated && successes == 0 {
		return readPage{}, fmt.Errorf("config_read found none of the %d requested %s ids", total, req.Resource)
	}
	return page, nil
}

func boundedError(err error) string {
	msg := strings.TrimSpace(err.Error())
	if len(msg) <= 4096 {
		return msg
	}
	msg = msg[:4096]
	for len(msg) > 0 && !utf8.ValidString(msg) {
		msg = msg[:len(msg)-1]
	}
	return msg + "…"
}

func shortHash(v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:16]), nil
}
