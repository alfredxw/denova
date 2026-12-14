// Package configresource exposes the typed config_read and config_apply tools.
package configresource

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"unicode/utf8"

	"denova/config"
	"denova/internal/localfs"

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
type readFailure struct {
	ID      string `json:"id"`
	Message string `json:"message"`
}
type mutationReceipt struct {
	Schema    string `json:"schema"`
	Status    string `json:"status"`
	Resource  string `json:"resource"`
	Operation string `json:"operation"`
	ID        string `json:"id"`
	Revision  string `json:"revision,omitempty"`
}
type resourceHandler struct {
	desc             descriptor
	leaseDir         string
	requiredScopeOps []string
	list             func(context.Context, configReadInput) ([]any, any, error)
	get              func(context.Context, configReadInput) (any, error)
	apply            func(context.Context, configApplyInput) (string, string, error)
}
type registry struct {
	handlers map[string]resourceHandler
	names    []string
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

func mapAny[T any](items []T, fn func(T) any) []any {
	out := make([]any, len(items))
	for i := range items {
		if fn != nil {
			out[i] = fn(items[i])
		} else {
			out[i] = items[i]
		}
	}
	return out
}

func (h resourceHandler) withLease(ctx context.Context, fn func() error) (err error) {
	if h.leaseDir == "" {
		return fn()
	}
	dir := strings.TrimSpace(h.leaseDir)
	if dir == "" {
		return errors.New("config resource storage directory is required")
	}
	release, err := localfs.AcquireLease(ctx, filepath.Join(dir, ".locks", "config-resources", h.desc.Name+".lock"))
	if err != nil {
		return fmt.Errorf("acquire config resource lease: %w", err)
	}
	defer func() { err = errors.Join(err, release()) }()
	return fn()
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
			s.Enum = mapAny(reg.names, nil)
		}
	})
	readTool, err1 := agenttool.InferTool("config_read",
		"Inspect, list, or read Denova configuration resources through one typed registry. List and large exact reads return stable continuation cursors. A single oversized item occupies its own page; when the result includes a complete-output artifact, use read on its path to retrieve the full page and continuation cursor. Exact reads return existing items plus missing_ids/failures; only an entirely unsuccessful completed request fails. Call operation=describe before using an unfamiliar resource and keep returned revisions for later mutations.",
		func(ctx context.Context, in configReadInput) (string, error) {
			val, err := reg.read(ctx, in, maxResultBytes)
			if err != nil {
				return "", err
			}
			b, err := json.Marshal(val)
			return string(b), err
		}, enumOpt)
	applyTool, err2 := agenttool.InferTool("config_apply",
		"Create, update, or delete exactly one Denova configuration resource. Updates, deletes, and agent_profile SubAgent creates require the latest revision from config_read; custom Agent creates use the same requirement. agent_profile deletes require value.kind. Resource-specific value shapes live in the configuration Skill references.",
		func(ctx context.Context, in configApplyInput) (agentschema.ToolResult, error) {
			rec, err := reg.apply(ctx, in)
			if err != nil {
				return agentschema.ToolResult{}, err
			}
			b, err := json.Marshal(rec)
			res := agentschema.TextToolResult(string(b))
			res.Details, res.Metadata.Target = b, rec.ID
			return res, err
		}, enumOpt)
	if err := cmp.Or(err1, err2); err != nil {
		return nil, err
	}
	rd := agenttool.ToolDescriptor{
		Source: agenttool.ToolSourceRead, Capability: config.AgentToolConfigRead, Execution: agenttool.ToolExecutionParallelRead,
		MutationScope: agenttool.ToolMutationNone, PostCheck: agenttool.ToolPostCheckNone, Recovery: agenttool.ToolRecoveryReadOnly,
		ResultRecoveryKind: agentschema.ToolResultRecoveryRerun, ResultProjection: agentschema.ToolResultBoundedModelContext,
		ResultRetention: agentschema.ToolResultDeferred, Steering: agenttool.SteeringFinishCurrent, MaxResultBytes: maxResultBytes,
	}
	wr := rd
	wr.Source, wr.Capability, wr.Execution, wr.MutationScope, wr.PostCheck, wr.Recovery, wr.ResultRecoveryKind, wr.ResultRetention =
		agenttool.ToolSourceWrite, config.AgentToolConfigApply, agenttool.ToolExecutionConfigExclusive, agenttool.ToolMutationConfig,
		agenttool.ToolPostCheckConfigRevision, agenttool.ToolRecoveryReconcilable, "", agentschema.ToolResultProtected
	defs := []agenttool.ToolDefinition{{Tool: readTool, Descriptor: rd}, {Tool: applyTool, Descriptor: wr}}
	if err := cmp.Or(defs[0].Validate(context.Background()), defs[1].Validate(context.Background())); err != nil {
		return nil, err
	}
	return defs, nil
}

func (r *registry) resolve(name, op, scope string) (h resourceHandler, err error) {
	if name = strings.TrimSpace(name); name == "" {
		return h, errors.New("config resource is required")
	}
	h, ok := r.handlers[name]
	switch {
	case !ok:
		return h, fmt.Errorf("unknown config resource %q; available: %s", name, strings.Join(r.names, ", "))
	case op != "" && !slices.Contains(h.desc.Operations, op):
		return h, fmt.Errorf("config resource %q does not support operation %q", name, op)
	case scope == "" && slices.Contains(h.requiredScopeOps, op):
		return h, fmt.Errorf("%s scope must be %s", name, strings.Join(h.desc.Scopes, " or "))
	case scope != "" && len(h.desc.Scopes) != 0 && !slices.Contains(h.desc.Scopes, scope):
		return h, fmt.Errorf("config resource %q does not support scope %q; available: %s", name, scope, strings.Join(h.desc.Scopes, ", "))
	}
	return h, nil
}

func (r *registry) read(ctx context.Context, req configReadInput, maxBytes int) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	req.Operation, req.Resource, req.Scope, req.Query, req.Cursor =
		cmp.Or(strings.TrimSpace(req.Operation), opList), strings.TrimSpace(req.Resource), strings.TrimSpace(req.Scope), strings.TrimSpace(req.Query), strings.TrimSpace(req.Cursor)
	ids := req.IDs[:0]
	for _, v := range req.IDs {
		if v = strings.TrimSpace(v); v != "" && !slices.Contains(ids, v) {
			ids = append(ids, v)
		}
	}
	req.IDs = ids
	switch {
	case req.Limit < 0:
		return nil, errors.New("config_read limit cannot be negative")
	case req.Operation == opDescribe:
		if req.Resource != "" {
			h, err := r.resolve(req.Resource, "", "")
			return []descriptor{h.desc}, err
		}
		return mapAny(r.names, func(n string) any { return r.handlers[n].desc }), nil
	case req.Operation == opGet && len(req.IDs) == 0:
		return nil, errors.New("config_read get requires at least one id")
	case req.Operation != opGet && req.Operation != opList:
		return nil, fmt.Errorf("unsupported config read operation %q", req.Operation)
	}
	h, err := r.resolve(req.Resource, req.Operation, req.Scope)
	if err != nil {
		return nil, err
	}
	return paginateRead(ctx, h, req, maxBytes)
}

func (r *registry) apply(ctx context.Context, m configApplyInput) (rec mutationReceipt, err error) {
	if err = ctx.Err(); err != nil {
		return rec, err
	}
	m.Operation, m.Resource, m.ID, m.Scope, m.Revision = strings.TrimSpace(m.Operation), strings.TrimSpace(m.Resource), strings.TrimSpace(m.ID), strings.TrimSpace(m.Scope), strings.TrimSpace(m.Revision)
	switch {
	case m.Operation == opCreate && len(m.Value) == 0:
		return rec, errors.New("config_apply create requires value")
	case m.Operation == opUpdate && (m.ID == "" || m.Revision == "" || len(m.Value) == 0):
		return rec, errors.New("config_apply update requires id, revision from config_read, and value")
	case m.Operation == opDelete && (m.ID == "" || m.Revision == ""):
		return rec, errors.New("config_apply delete requires id and revision from config_read")
	case m.Operation != opCreate && m.Operation != opUpdate && m.Operation != opDelete:
		return rec, fmt.Errorf("unsupported config mutation operation %q", m.Operation)
	}
	h, err := r.resolve(m.Resource, m.Operation, m.Scope)
	if err != nil {
		return rec, err
	}
	var id, rev string
	err = h.withLease(ctx, func() (aErr error) { id, rev, aErr = h.apply(ctx, m); return aErr })
	return mutationReceipt{"config.mutation_receipt.v1", "applied", m.Resource, m.Operation, id, rev}, err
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

func paginateRead(ctx context.Context, h resourceHandler, req configReadInput, maxBytes int) (page readPage, err error) {
	isList, total := req.Operation == opList, len(req.IDs)
	var catItems []any
	var catMeta any
	var catHash string
	if isList {
		if err = h.withLease(ctx, func() (lErr error) { catItems, catMeta, lErr = h.list(ctx, req); return lErr }); err != nil {
			return page, err
		}
		if catHash, err = shortHash([2]any{catItems, catMeta}); err != nil {
			return page, err
		}
		total = len(catItems)
	}
	fp, _ := shortHash([]any{req.Operation, req.Resource, req.IDs, req.Scope, req.Query})
	cur := readCursor{V: 1, Op: req.Operation, F: fp}
	if req.Cursor != "" {
		raw, decErr := base64.RawURLEncoding.DecodeString(req.Cursor)
		switch {
		case decErr != nil || json.Unmarshal(raw, &cur) != nil || cur.V != 1 || cur.Op != req.Operation || cur.O < 0 || cur.S < 0:
			return page, errors.New("config_read cursor is invalid")
		case cur.F != fp:
			return page, errors.New("config_read cursor does not belong to this request")
		case isList && cur.H != "" && cur.H != catHash:
			return page, errors.New("config_read cursor is stale because the catalog changed; restart list from the first page")
		case cur.O > total:
			return page, errors.New("config_read cursor is outside the current result set")
		}
	}
	page = readPage{Schema: "config.read.v1", Status: "success", Resource: req.Resource, Scope: req.Scope, Items: []any{}, Total: total}
	if isList {
		page.Schema, page.Metadata = "config.catalog.v1", catMeta
	}
	finalize := func(count, okCount int) {
		if isList {
			page.Returned = &count
		} else {
			page.Processed = &count
		}
		page.Truncated, page.Status, page.NextCursor = cur.O+count < total, "success", ""
		if page.Truncated {
			b, _ := json.Marshal(readCursor{1, req.Operation, cur.O + count, okCount, fp, catHash})
			page.Status, page.NextCursor = "partial", base64.RawURLEncoding.EncodeToString(b)
		} else if !isList && (len(page.MissingIDs) > 0 || len(page.Failures) > 0) {
			page.Status = "partial"
		}
	}
	count, successes := 0, cur.S
	finalize(0, successes)
	for i := cur.O; i < total && (req.Limit <= 0 || count < req.Limit); i++ {
		nItems, nMiss, nFail, prevOK := len(page.Items), len(page.MissingIDs), len(page.Failures), successes
		if isList {
			page.Items = append(page.Items, catItems[i])
		} else {
			id, itemReq := req.IDs[i], req
			itemReq.IDs = []string{id}
			var item any
			getErr := h.withLease(ctx, func() (gErr error) { item, gErr = h.get(ctx, itemReq); return gErr })
			switch {
			case getErr == nil:
				page.Items, successes = append(page.Items, item), successes+1
			case errors.Is(getErr, errMissing) || errors.Is(getErr, fs.ErrNotExist):
				page.MissingIDs = append(page.MissingIDs, id)
			default:
				msg := strings.TrimSpace(getErr.Error())
				if len(msg) > 4096 {
					for msg = msg[:4096]; !utf8.ValidString(msg); msg = msg[:len(msg)-1] {
					}
					msg += "…"
				}
				page.Failures = append(page.Failures, readFailure{id, msg})
			}
		}
		finalize(count+1, successes)
		if maxBytes > 0 {
			if b, mErr := json.Marshal(page); mErr != nil || len(b) > maxBytes {
				if count > 0 {
					page.Items, page.MissingIDs, page.Failures, successes = page.Items[:nItems], page.MissingIDs[:nMiss], page.Failures[:nFail], prevOK
					finalize(count, successes)
				}
				break
			}
		}
		count++
	}
	if !isList && !page.Truncated && successes == 0 {
		return readPage{}, fmt.Errorf("config_read found none of the %d requested %s ids", total, req.Resource)
	}
	return page, nil
}

func shortHash(v any) (string, error) {
	b, err := json.Marshal(v)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:16]), err
}
