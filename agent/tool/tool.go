// Package tool defines tool execution contracts, schemas, registration, argument
// validation, artifacts, and invocation services. Built-in tools live in tool/builtin.
package tool

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"

	agentschema "github.com/alfredxw/denova/agent/schema"
	"github.com/invopop/jsonschema"
)

const UnknownToolEffectResult = `{"schema":"agent.tool_result.recovery.v1","status":"effect_unknown","automatic_retry":false,"message":"The previous tool effect may have completed before the runtime stopped. Verify canonical state before deciding any next action; do not automatically retry."}`

type Toolset interface {
	Identity() agentschema.CapabilityIdentity
	PrepareTools(context.Context, ToolRequest) ([]ToolDefinition, error)
}

type ToolRequest struct {
	Session agentschema.SessionView
	Run     agentschema.RunView
	Input   agentschema.Input
}

type ToolOption struct {
	Key   string
	Value any
}

type InvokeFunc[T, D any] func(ctx context.Context, input T) (D, error)
type SchemaModifierFn func(jsonTagName string, fieldType reflect.Type, tag reflect.StructTag, schema *jsonschema.Schema)

type inferOptions struct {
	schemaModifier SchemaModifierFn
}

type InferOption func(*inferOptions)

func WithSchemaModifier(modifier SchemaModifierFn) InferOption {
	return func(o *inferOptions) { o.schemaModifier = modifier }
}

func collectInferOptions(opts []InferOption) *inferOptions {
	o := &inferOptions{}
	for _, opt := range opts {
		if opt != nil {
			opt(o)
		}
	}
	return o
}

func GoStruct2ParamsOneOf[T any](opts ...InferOption) (*agentschema.ParamsOneOf, error) {
	options := collectInferOptions(opts)
	typeOfT := reflect.TypeFor[T]()
	schema := (&jsonschema.Reflector{Anonymous: true, DoNotReference: true}).ReflectFromType(typeOfT)
	if schema == nil {
		return nil, fmt.Errorf("reflect tool schema for %v: empty schema", typeOfT)
	}
	schema.Version, schema.ID, schema.Ref, schema.Definitions = "", "", "", nil
	if options.schemaModifier != nil {
		applySchemaModifier(typeOfT, "", "_root", schema, options.schemaModifier)
	}
	return agentschema.NewParamsOneOfByJSONSchema(schema), nil
}

func GoStruct2ToolInfo[T any](name, description string, opts ...InferOption) (*agentschema.ToolInfo, error) {
	params, err := GoStruct2ParamsOneOf[T](opts...)
	if err != nil {
		return nil, err
	}
	return &agentschema.ToolInfo{Name: name, Desc: description, ParamsOneOf: params}, nil
}

func InferTool[T, D any](name, description string, invoke InvokeFunc[T, D], opts ...InferOption) (Tool, error) {
	if strings.TrimSpace(name) == "" {
		return nil, errors.New("infer tool: name is required")
	}
	if invoke == nil {
		return nil, fmt.Errorf("infer tool %q: invoke function is required", name)
	}
	info, err := GoStruct2ToolInfo[T](name, description, opts...)
	if err != nil {
		return nil, fmt.Errorf("infer tool %q: %w", name, err)
	}
	schema, err := info.ToJSONSchema()
	if err != nil {
		return nil, fmt.Errorf("infer tool %q schema: %w", name, err)
	}
	return &inferredTool[T, D]{info: info, schema: schema, invoke: invoke}, nil
}

func NewTool[T, D any](info *agentschema.ToolInfo, invoke InvokeFunc[T, D], opts ...InferOption) Tool {
	var schema *jsonschema.Schema
	if info != nil {
		schema, _ = info.ToJSONSchema()
	}
	return &inferredTool[T, D]{info: agentschema.CloneToolInfo(info), schema: schema, invoke: invoke}
}

type inferredTool[T, D any] struct {
	info   *agentschema.ToolInfo
	schema *jsonschema.Schema
	invoke InvokeFunc[T, D]
}

func (t *inferredTool[T, D]) Info(context.Context) (*agentschema.ToolInfo, error) {
	return agentschema.CloneToolInfo(t.info), nil
}

func (t *inferredTool[T, D]) Run(ctx context.Context, arguments string, _ ...ToolOption) (agentschema.ToolResult, error) {
	name := ""
	if t.info != nil {
		name = t.info.Name
	}
	var input T
	normalized, err := normalizeToolArgumentsWithSchema(arguments, t.schema)
	if err != nil {
		return agentschema.ToolResult{}, fmt.Errorf("normalize arguments for tool %q: %w", name, err)
	}
	if err := json.Unmarshal([]byte(normalized), &input); err != nil {
		return agentschema.ToolResult{}, fmt.Errorf("decode arguments for tool %q: %w", name, err)
	}
	output, err := t.invoke(ctx, input)
	if err != nil {
		wrapped := fmt.Errorf("invoke tool %q: %w", name, err)
		if v, ok := any(output).(agentschema.ToolResult); ok {
			return v, wrapped
		}
		if v, ok := any(output).(*agentschema.ToolResult); ok && v != nil {
			return *v, wrapped
		}
		return agentschema.ToolResult{}, wrapped
	}
	switch v := any(output).(type) {
	case agentschema.ToolResult:
		return v, nil
	case *agentschema.ToolResult:
		if v == nil {
			return agentschema.ToolResult{}, fmt.Errorf("encode result for tool %q: nil ToolResult", name)
		}
		return *v, nil
	case string:
		return agentschema.TextToolResult(v), nil
	default:
		encoded, err := json.Marshal(output)
		if err != nil {
			return agentschema.ToolResult{}, fmt.Errorf("encode result for tool %q: %w", name, err)
		}
		return agentschema.TextToolResult(string(encoded)), nil
	}
}

func validateToolSchema(schema *jsonschema.Schema) error {
	if schema == nil {
		return nil
	}
	if _, err := compileToolSchema(schema); err != nil {
		return err
	}
	return checkSchemaBounds("$", schema)
}

func checkSchemaBounds(path string, s *jsonschema.Schema) error {
	if s == nil {
		return nil
	}
	if s.MinLength != nil && s.MaxLength != nil && *s.MinLength > *s.MaxLength {
		return fmt.Errorf("%s has minLength greater than maxLength", path)
	}
	if s.MinItems != nil && s.MaxItems != nil && *s.MinItems > *s.MaxItems {
		return fmt.Errorf("%s has minItems greater than maxItems", path)
	}
	if s.MinProperties != nil && s.MaxProperties != nil && *s.MinProperties > *s.MaxProperties {
		return fmt.Errorf("%s has minProperties greater than maxProperties", path)
	}
	for _, list := range [][]*jsonschema.Schema{s.AllOf, s.AnyOf, s.OneOf, s.PrefixItems} {
		for _, child := range list {
			if err := checkSchemaBounds(path, child); err != nil {
				return err
			}
		}
	}
	for _, child := range []*jsonschema.Schema{s.Not, s.If, s.Then, s.Else, s.Items, s.Contains, s.AdditionalProperties, s.PropertyNames, s.ContentSchema} {
		if err := checkSchemaBounds(path, child); err != nil {
			return err
		}
	}
	if s.Properties != nil {
		for p := s.Properties.Oldest(); p != nil; p = p.Next() {
			if err := checkSchemaBounds(path+"."+p.Key, p.Value); err != nil {
				return err
			}
		}
	}
	for _, m := range []map[string]*jsonschema.Schema{s.Definitions, s.DependentSchemas, s.PatternProperties} {
		for k, child := range m {
			if err := checkSchemaBounds(path+"."+k, child); err != nil {
				return err
			}
		}
	}
	return nil
}

func applySchemaModifier(t reflect.Type, tag reflect.StructTag, name string, schema *jsonschema.Schema, modifier SchemaModifierFn) {
	if schema == nil || t == nil {
		return
	}
	modifier(name, t, tag, schema)
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() == reflect.Slice || t.Kind() == reflect.Array {
		applySchemaModifier(t.Elem(), tag, name, schema.Items, modifier)
		return
	}
	if t.Kind() != reflect.Struct || schema.Properties == nil {
		return
	}
	for i := 0; i < t.NumField(); i++ {
		field := t.Field(i)
		if field.PkgPath != "" {
			continue
		}
		jsonName := strings.Split(field.Tag.Get("json"), ",")[0]
		if jsonName == "-" {
			continue
		}
		if jsonName == "" {
			jsonName = field.Name
		}
		if prop, ok := schema.Properties.Get(jsonName); ok {
			applySchemaModifier(field.Type, field.Tag, jsonName, prop, modifier)
		}
	}
}

// --- Control errors, nested tool calls, Registry, and Toolsets ---

type ToolControlError struct{ Err error }

func (e *ToolControlError) Error() string {
	if e == nil || e.Err == nil {
		return "tool control failure"
	}
	return e.Err.Error()
}
func (e *ToolControlError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}
func MarkToolControlError(err error) error {
	if err == nil || IsToolControlError(err) {
		return err
	}
	return &ToolControlError{Err: err}
}
func IsToolControlError(err error) bool {
	var c *ToolControlError
	return errors.As(err, &c)
}

type NestedToolCall struct {
	Name      string
	Arguments json.RawMessage
}

type NestedToolOutcome struct {
	Name      string
	Status    agentschema.ToolResultStatus
	Reason    agentschema.ToolSyntheticReason
	Output    json.RawMessage
	Truncated bool
	Artifacts []agentschema.ToolArtifactRef
}

type nestedToolInvoker func(context.Context, []NestedToolCall) ([]NestedToolOutcome, error)
type nestedToolInvokerContextKey struct{}

func ContextWithNestedToolInvoker(ctx context.Context, invoke nestedToolInvoker) context.Context {
	return context.WithValue(ctx, nestedToolInvokerContextKey{}, invoke)
}

func CallNestedTools(ctx context.Context, calls []NestedToolCall) ([]NestedToolOutcome, error) {
	if ctx == nil {
		return nil, errors.New("nested tool calls require an execution context")
	}
	invoke, _ := ctx.Value(nestedToolInvokerContextKey{}).(nestedToolInvoker)
	if invoke == nil {
		return nil, errors.New("nested tool calls are unavailable outside an Agent tool execution")
	}
	if len(calls) == 0 {
		return []NestedToolOutcome{}, nil
	}
	cloned := make([]NestedToolCall, len(calls))
	for i, c := range calls {
		cloned[i] = NestedToolCall{Name: c.Name, Arguments: append(json.RawMessage(nil), c.Arguments...)}
	}
	return invoke(ctx, cloned)
}

type Registry struct {
	mu          sync.RWMutex
	definitions map[string]ToolDefinition
	snapshots   map[string]ToolDefinitionSnapshot
	ordered     []string
}

func NewRegistry(ctx context.Context, definitions ...ToolDefinition) (*Registry, error) {
	r := &Registry{}
	for _, d := range definitions {
		if err := r.Register(ctx, d); err != nil {
			return nil, err
		}
	}
	return r, nil
}

func (r *Registry) Register(ctx context.Context, def ToolDefinition) error {
	snap, err := def.snapshot(ctx)
	if err != nil {
		return fmt.Errorf("register tool definition: %w", err)
	}
	name := snap.Info.Name
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.definitions == nil {
		r.definitions = make(map[string]ToolDefinition)
		r.snapshots = make(map[string]ToolDefinitionSnapshot)
	}
	if _, dup := r.definitions[name]; dup {
		return fmt.Errorf("register tool %q: duplicate name", name)
	}
	r.definitions[name], r.snapshots[name] = def, snap
	r.ordered = append(r.ordered, name)
	return nil
}

func (r *Registry) Lookup(name string) (ToolDefinition, bool) {
	if r == nil {
		return ToolDefinition{}, false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	d, ok := r.definitions[name]
	return d, ok
}

func (r *Registry) Snapshot(name string) (ToolDefinitionSnapshot, bool) {
	if r == nil {
		return ToolDefinitionSnapshot{}, false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	s, ok := r.snapshots[name]
	s.Info = agentschema.CloneToolInfo(s.Info)
	return s, ok
}

func (r *Registry) Schemas() []*agentschema.ToolInfo {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	res := make([]*agentschema.ToolInfo, 0, len(r.ordered))
	for _, name := range r.ordered {
		res = append(res, agentschema.CloneToolInfo(r.snapshots[name].Info))
	}
	return res
}

func (r *Registry) Definitions() []ToolDefinition {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	res := make([]ToolDefinition, 0, len(r.ordered))
	for _, name := range r.ordered {
		res = append(res, r.definitions[name])
	}
	return res
}

func (r *Registry) Snapshots() []ToolDefinitionSnapshot {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	res := make([]ToolDefinitionSnapshot, 0, len(r.ordered))
	for _, name := range r.ordered {
		s := r.snapshots[name]
		s.Info = agentschema.CloneToolInfo(s.Info)
		res = append(res, s)
	}
	return res
}

func (r *Registry) Len() int {
	if r == nil {
		return 0
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.ordered)
}

type staticToolset struct {
	definitions []ToolDefinition
	identity    agentschema.CapabilityIdentity
}

func StaticTools(definitions ...ToolDefinition) (Toolset, error) {
	return StaticToolsIdentified(agentschema.CapabilityIdentity{Kind: "tools.static", Version: 1}, definitions...)
}

func StaticToolsIdentified(identity agentschema.CapabilityIdentity, definitions ...ToolDefinition) (Toolset, error) {
	cloned := append([]ToolDefinition(nil), definitions...)
	if err := identity.Validate("static Toolset"); err != nil {
		return nil, err
	}
	reg, err := NewRegistry(context.Background(), cloned...)
	if err != nil {
		return nil, fmt.Errorf("construct static Toolset: %w", err)
	}
	impls := make([]agentschema.CapabilityIdentity, len(cloned))
	for i, d := range cloned {
		impls[i] = d.ImplementationIdentity
	}
	enc, err := json.Marshal(struct {
		Identity        agentschema.CapabilityIdentity
		Implementations []agentschema.CapabilityIdentity
		Tools           []ToolDefinitionSnapshot
	}{identity, impls, reg.Snapshots()})
	if err != nil {
		return nil, fmt.Errorf("encode static Toolset identity: %w", err)
	}
	h := sha256.Sum256(enc)
	return staticToolset{definitions: cloned, identity: agentschema.CapabilityIdentity{Kind: identity.Kind, Version: identity.Version, ConfigHash: hex.EncodeToString(h[:])}}, nil
}

func (s staticToolset) Identity() agentschema.CapabilityIdentity { return s.identity }
func (s staticToolset) PrepareTools(context.Context, ToolRequest) ([]ToolDefinition, error) {
	return append([]ToolDefinition(nil), s.definitions...), nil
}

type combinedToolset struct {
	sets     []Toolset
	identity agentschema.CapabilityIdentity
}

func CombineToolsets(sets ...Toolset) (Toolset, error) {
	var filtered []Toolset
	var ids []agentschema.CapabilityIdentity
	for i, s := range sets {
		if s == nil {
			continue
		}
		id := s.Identity()
		if err := id.Validate(fmt.Sprintf("combined Toolset %d", i)); err != nil {
			return nil, err
		}
		filtered, ids = append(filtered, s), append(ids, id)
	}
	enc, err := json.Marshal(ids)
	if err != nil {
		return nil, fmt.Errorf("encode combined Toolset identity: %w", err)
	}
	h := sha256.Sum256(enc)
	return combinedToolset{sets: filtered, identity: agentschema.CapabilityIdentity{Kind: "tools.combined", Version: 1, ConfigHash: hex.EncodeToString(h[:])}}, nil
}

func (c combinedToolset) Identity() agentschema.CapabilityIdentity { return c.identity }
func (c combinedToolset) PrepareTools(ctx context.Context, req ToolRequest) ([]ToolDefinition, error) {
	var defs []ToolDefinition
	for i, s := range c.sets {
		p, err := s.PrepareTools(ctx, req)
		if err != nil {
			return nil, fmt.Errorf("prepare Toolset %d: %w", i, err)
		}
		defs = append(defs, p...)
	}
	return defs, nil
}
