package schema

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/invopop/jsonschema"
)

type DataType string

const (
	Object  DataType = "object"
	Number  DataType = "number"
	Integer DataType = "integer"
	String  DataType = "string"
	Array   DataType = "array"
	Null    DataType = "null"
	Boolean DataType = "boolean"
)

type ParameterInfo struct {
	Type      DataType
	ElemInfo  *ParameterInfo
	SubParams map[string]*ParameterInfo
	Desc      string
	Enum      []string
	Required  bool
}

type ParamsOneOf struct {
	params map[string]*ParameterInfo
	schema *jsonschema.Schema
}

func NewParamsOneOfByParams(params map[string]*ParameterInfo) *ParamsOneOf {
	return &ParamsOneOf{params: cloneParameterMap(params)}
}

func NewParamsOneOfByJSONSchema(s *jsonschema.Schema) *ParamsOneOf {
	return &ParamsOneOf{schema: cloneJSONSchema(s)}
}

func (params *ParamsOneOf) ToJSONSchema() (*jsonschema.Schema, error) {
	if params == nil {
		return nil, nil
	}
	if params.schema != nil {
		return cloneJSONSchema(params.schema), nil
	}
	props, req := parameterObjectMap(params.params)
	val := map[string]any{"type": string(Object), "properties": props}
	if len(req) > 0 {
		val["required"] = req
	}
	data, err := json.Marshal(val)
	if err != nil {
		return nil, fmt.Errorf("marshal compact parameter schema: %w", err)
	}
	out := &jsonschema.Schema{}
	if err := json.Unmarshal(data, out); err != nil {
		return nil, fmt.Errorf("decode compact parameter schema: %w", err)
	}
	return out, nil
}

func (params *ParamsOneOf) ToJSONSchemaMap() (map[string]any, error) {
	s, err := params.ToJSONSchema()
	if err != nil || s == nil {
		return nil, err
	}
	data, err := json.Marshal(s)
	if err != nil {
		return nil, fmt.Errorf("marshal JSON Schema: %w", err)
	}
	raw := map[string]json.RawMessage{}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("decode JSON Schema object: %w", err)
	}
	out := make(map[string]any, len(raw))
	for k, v := range raw {
		out[k] = v
	}
	return out, nil
}

func parameterObjectMap(params map[string]*ParameterInfo) (map[string]any, []string) {
	props := make(map[string]any, len(params))
	var req []string
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		p := params[k]
		props[k] = parameterSchemaMap(p)
		if p != nil && p.Required {
			req = append(req, k)
		}
	}
	return props, req
}

func parameterSchemaMap(p *ParameterInfo) map[string]any {
	if p == nil {
		return map[string]any{}
	}
	out := map[string]any{"type": string(p.Type)}
	if p.Desc != "" {
		out["description"] = p.Desc
	}
	if len(p.Enum) > 0 {
		out["enum"] = append([]string(nil), p.Enum...)
	}
	if p.ElemInfo != nil {
		out["items"] = parameterSchemaMap(p.ElemInfo)
	}
	if len(p.SubParams) > 0 {
		props, req := parameterObjectMap(p.SubParams)
		out["properties"] = props
		if len(req) > 0 {
			out["required"] = req
		}
	}
	return out
}

type ToolInfo struct {
	Name  string
	Desc  string
	Extra map[string]any
	*ParamsOneOf
}

type toolInfoJSON struct {
	Name           string                    `json:"name,omitempty"`
	Desc           string                    `json:"desc,omitempty"`
	Extra          map[string]any            `json:"extra,omitempty"`
	HasParamsOneOf bool                      `json:"has_params_one_of,omitempty"`
	Params         map[string]*ParameterInfo `json:"params,omitempty"`
	JSONSchema     *jsonschema.Schema        `json:"json_schema,omitempty"`
}

func (info *ToolInfo) MarshalJSON() ([]byte, error) {
	if info == nil {
		return []byte("null"), nil
	}
	w := toolInfoJSON{Name: info.Name, Desc: info.Desc, Extra: info.Extra}
	if info.ParamsOneOf != nil {
		w.HasParamsOneOf, w.Params, w.JSONSchema = true, info.ParamsOneOf.params, info.ParamsOneOf.schema
	}
	return json.Marshal(w)
}

func (info *ToolInfo) UnmarshalJSON(data []byte) error {
	var w toolInfoJSON
	if err := json.Unmarshal(data, &w); err != nil {
		return err
	}
	info.Name, info.Desc, info.Extra, info.ParamsOneOf = w.Name, w.Desc, w.Extra, nil
	if w.HasParamsOneOf {
		info.ParamsOneOf = &ParamsOneOf{params: w.Params, schema: w.JSONSchema}
		if info.ParamsOneOf.params == nil && info.ParamsOneOf.schema == nil {
			info.ParamsOneOf.params = map[string]*ParameterInfo{}
		}
	}
	return nil
}

func CloneToolInfos(values []*ToolInfo) []*ToolInfo {
	if values == nil {
		return nil
	}
	out := make([]*ToolInfo, len(values))
	for i, v := range values {
		out[i] = CloneToolInfo(v)
	}
	return out
}

func CloneToolInfo(info *ToolInfo) *ToolInfo {
	if info == nil {
		return nil
	}
	cp := *info
	cp.Extra = CloneStringAnyMap(info.Extra)
	if info.ParamsOneOf != nil {
		cp.ParamsOneOf = &ParamsOneOf{params: cloneParameterMap(info.ParamsOneOf.params), schema: cloneJSONSchema(info.ParamsOneOf.schema)}
	}
	return &cp
}

func cloneParameterMap(values map[string]*ParameterInfo) map[string]*ParameterInfo {
	if values == nil {
		return nil
	}
	out := make(map[string]*ParameterInfo, len(values))
	for k, v := range values {
		out[k] = cloneParameterInfo(v)
	}
	return out
}

func cloneParameterInfo(p *ParameterInfo) *ParameterInfo {
	if p == nil {
		return nil
	}
	cp := *p
	cp.Enum = append([]string(nil), p.Enum...)
	cp.ElemInfo = cloneParameterInfo(p.ElemInfo)
	cp.SubParams = cloneParameterMap(p.SubParams)
	return &cp
}

func cloneJSONSchema(s *jsonschema.Schema) *jsonschema.Schema {
	if s == nil {
		return nil
	}
	data, err := json.Marshal(s)
	if err != nil {
		return s
	}
	cp := &jsonschema.Schema{}
	if json.Unmarshal(data, cp) != nil {
		return s
	}
	return cp
}

type ToolResultProjection string

const ToolResultBoundedModelContext ToolResultProjection = "bounded_model_context"

type ToolResultRetentionMode string

const (
	ToolResultDeferred       ToolResultRetentionMode = "deferred"
	ToolResultEagerCandidate ToolResultRetentionMode = "eager_candidate"
	ToolResultProtected      ToolResultRetentionMode = "protected"
)

type ToolResultStatus string

const (
	ToolResultSuccess ToolResultStatus = "success"
	ToolResultError   ToolResultStatus = "error"
	ToolResultBlocked ToolResultStatus = "blocked"
	ToolResultSkipped ToolResultStatus = "skipped"
)

type ToolSyntheticReason string

const (
	ToolSyntheticUnknownTool         ToolSyntheticReason = "unknown_tool"
	ToolSyntheticInvalidCall         ToolSyntheticReason = "invalid_call"
	ToolSyntheticInvalidArguments    ToolSyntheticReason = "invalid_arguments"
	ToolSyntheticModelIncomplete     ToolSyntheticReason = "model_output_incomplete"
	ToolSyntheticPolicyBlocked       ToolSyntheticReason = "policy_blocked"
	ToolSyntheticSteeringBeforeStart ToolSyntheticReason = "steering_before_start"
	ToolSyntheticSteeringInterrupted ToolSyntheticReason = "steering_interrupted"
	ToolSyntheticEffectUnknown       ToolSyntheticReason = "effect_unknown"
)

type ToolResultMetadata struct {
	OriginalModelBytes   int                      `json:"original_model_bytes"`
	ReturnedModelBytes   int                      `json:"returned_model_bytes"`
	OriginalDisplayBytes int                      `json:"original_display_bytes"`
	ReturnedDisplayBytes int                      `json:"returned_display_bytes"`
	ModelTruncated       bool                     `json:"model_truncated"`
	DisplayTruncated     bool                     `json:"display_truncated"`
	Target               string                   `json:"target,omitempty"`
	IdempotencyKey       string                   `json:"idempotency_key,omitempty"`
	ArtifactPersistence  *ToolArtifactPersistence `json:"artifact_persistence,omitempty"`
}

type ToolArtifactPersistence struct {
	Attempted     bool   `json:"attempted"`
	Complete      bool   `json:"complete"`
	FailureReason string `json:"failure_reason,omitempty"`
}

const (
	ToolArtifactFailureStoreUnavailable = "store_unavailable"
	ToolArtifactFailureBegin            = "begin_failed"
	ToolArtifactFailureWrite            = "write_failed"
	ToolArtifactFailureCommit           = "commit_failed"
)

type ToolArtifactPurpose string

const (
	MaxToolResultArtifacts                  = 64
	MaxToolResultArtifactMetadataBytes      = 128 * 1024
	ToolArtifactPurposeCompleteModelOutput  ToolArtifactPurpose = "complete_model_output"
	ToolArtifactPurposeCompleteToolOutput   ToolArtifactPurpose = "complete_tool_output"
	ToolArtifactPurposeAttachment           ToolArtifactPurpose = "attachment"
)

type ToolArtifactRef struct {
	ID              string              `json:"id"`
	Purpose         ToolArtifactPurpose `json:"purpose,omitempty"`
	ReadablePath    string              `json:"readable_path,omitempty"`
	ContentType     string              `json:"content_type,omitempty"`
	EstimatedBytes  int64               `json:"estimated_bytes"`
	EstimatedTokens int                 `json:"estimated_tokens"`
	Complete        bool                `json:"complete"`
	SHA256          string              `json:"sha256,omitempty"`
}

type ToolResultRecoveryKind string

const (
	ToolResultRecoveryRead     ToolResultRecoveryKind = "read"
	ToolResultRecoveryRefetch  ToolResultRecoveryKind = "refetch"
	ToolResultRecoveryRerun    ToolResultRecoveryKind = "rerun"
	ToolResultRecoveryArtifact ToolResultRecoveryKind = "artifact"
)

type ToolResultRecoveryHint struct {
	Kind            ToolResultRecoveryKind `json:"kind,omitempty"`
	Reference       map[string]any         `json:"reference,omitempty"`
	ArtifactPath    string                 `json:"artifact_path,omitempty"`
	EstimatedBytes  int64                  `json:"estimated_bytes,omitempty"`
	EstimatedTokens int                    `json:"estimated_tokens,omitempty"`
}

type ToolResultContextValue string

const (
	ToolResultContextNormal      ToolResultContextValue = "normal"
	ToolResultContextDiscardable ToolResultContextValue = "discardable"
)

type ToolResultContextHints struct {
	Recovery        ToolResultRecoveryHint `json:"recovery,omitempty"`
	ContextValue    ToolResultContextValue `json:"context_value,omitempty"`
	SupersessionKey string                 `json:"supersession_key,omitempty"`
}

type ToolResultProtectedReceipt struct {
	SanitizedArguments string `json:"sanitized_arguments,omitempty"`
	Outcome            string `json:"outcome,omitempty"`
}

type ToolResult struct {
	ModelContent     string                      `json:"model_content"`
	DisplayContent   string                      `json:"display_content"`
	Attachments      []Attachment                `json:"attachments,omitempty"`
	Details          json.RawMessage             `json:"details,omitempty"`
	Status           ToolResultStatus            `json:"status"`
	SyntheticReason  ToolSyntheticReason         `json:"synthetic_reason,omitempty"`
	Metadata         ToolResultMetadata          `json:"metadata"`
	ResultRetention  ToolResultRetentionMode     `json:"result_retention"`
	ContextHints     *ToolResultContextHints     `json:"context_hints,omitempty"`
	ProtectedReceipt *ToolResultProtectedReceipt `json:"protected_receipt,omitempty"`
	Artifacts        []ToolArtifactRef           `json:"artifacts,omitempty"`
	Effects          []Effect                    `json:"effects,omitempty"`
}

func TextToolResult(content string) ToolResult {
	return ToolResult{ModelContent: content, DisplayContent: content, Status: ToolResultSuccess}
}

func (result ToolResult) IsError() bool { return result.Status != ToolResultSuccess }

const (
	toolResultHintMaxDepth             = 6
	toolResultHintMaxCollectionEntries = 32
	toolResultHintMaxStringBytes       = 1024
	toolResultHintMaxPathBytes         = 4096
	toolResultHintMaxBytes             = 32 * 1024
	ToolResultHintRedactedValue        = "[REDACTED]"
	ToolResultHintTruncatedValue       = "[TRUNCATED]"
)

func NormalizeToolResultContextHints(hints *ToolResultContextHints) (*ToolResultContextHints, error) {
	if hints == nil {
		return nil, nil
	}
	norm := *hints
	switch norm.ContextValue {
	case "":
		norm.ContextValue = ToolResultContextNormal
	case ToolResultContextNormal, ToolResultContextDiscardable:
	default:
		return nil, fmt.Errorf("invalid tool result context value %q", norm.ContextValue)
	}
	rec := norm.Recovery
	switch rec.Kind {
	case "", ToolResultRecoveryRead, ToolResultRecoveryRefetch, ToolResultRecoveryRerun, ToolResultRecoveryArtifact:
	default:
		return nil, fmt.Errorf("invalid tool result recovery kind %q", rec.Kind)
	}
	if rec.EstimatedBytes < 0 || rec.EstimatedTokens < 0 {
		return nil, errors.New("tool result recovery estimates cannot be negative")
	}
	if rec.Reference != nil {
		enc, err := json.Marshal(rec.Reference)
		if err != nil {
			return nil, fmt.Errorf("encode tool result recovery reference: %w", err)
		}
		dec := json.NewDecoder(strings.NewReader(string(enc)))
		dec.UseNumber()
		var generic map[string]any
		if err := dec.Decode(&generic); err != nil {
			return nil, fmt.Errorf("decode tool result recovery reference: %w", err)
		}
		if rec.Reference, err = normalizeToolResultHintMap(generic, 1); err != nil {
			return nil, err
		}
	}
	rec.ArtifactPath = strings.TrimSpace(strings.ToValidUTF8(rec.ArtifactPath, "\uFFFD"))
	if len(rec.ArtifactPath) > toolResultHintMaxPathBytes || strings.ContainsRune(rec.ArtifactPath, '\x00') {
		return nil, errors.New("tool result artifact path is invalid")
	}
	if ContainsSensitiveToolContextMaterial(rec.ArtifactPath) {
		return nil, errors.New("tool result artifact path contains sensitive material")
	}
	if rec.Kind == "" && (len(rec.Reference) != 0 || rec.ArtifactPath != "" || rec.EstimatedBytes != 0 || rec.EstimatedTokens != 0) {
		return nil, errors.New("tool result recovery kind is required")
	}
	if rec.Kind != "" && len(rec.Reference) == 0 && rec.ArtifactPath == "" {
		return nil, errors.New("tool result recovery reference is required")
	}
	if rec.Kind == ToolResultRecoveryArtifact && rec.ArtifactPath == "" {
		return nil, errors.New("artifact recovery requires a readable path")
	}
	norm.Recovery = rec
	norm.SupersessionKey = normalizeToolResultSupersessionKey(hints.SupersessionKey)
	enc, err := json.Marshal(norm)
	if err != nil {
		return nil, fmt.Errorf("encode tool result context hints: %w", err)
	}
	if len(enc) > toolResultHintMaxBytes {
		return nil, fmt.Errorf("tool result context hints exceed %d bytes", toolResultHintMaxBytes)
	}
	return &norm, nil
}

func normalizeToolResultHintMap(values map[string]any, depth int) (map[string]any, error) {
	if depth > toolResultHintMaxDepth {
		return map[string]any{"_truncated": ToolResultHintTruncatedValue}, nil
	}
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	truncated := len(keys) > toolResultHintMaxCollectionEntries
	if truncated {
		keys = keys[:toolResultHintMaxCollectionEntries]
	}
	out := make(map[string]any, len(keys)+1)
	for _, k := range keys {
		v, err := normalizeToolResultHintValue(values[k], depth+1, IsSensitiveToolContextKey(k))
		if err != nil {
			return nil, err
		}
		out[boundedToolResultHintString(strings.ToValidUTF8(k, "\uFFFD"))] = v
	}
	if truncated {
		out["_truncated"] = ToolResultHintTruncatedValue
	}
	return out, nil
}

func normalizeToolResultHintValue(value any, depth int, redact bool) (any, error) {
	if redact {
		return ToolResultHintRedactedValue, nil
	}
	if depth > toolResultHintMaxDepth {
		return ToolResultHintTruncatedValue, nil
	}
	switch typed := value.(type) {
	case nil, bool, json.Number:
		return typed, nil
	case string:
		if ContainsSensitiveToolContextMaterial(typed) {
			return ToolResultHintRedactedValue, nil
		}
		return boundedToolResultHintString(strings.ToValidUTF8(typed, "\uFFFD")), nil
	case map[string]any:
		return normalizeToolResultHintMap(typed, depth)
	case []any:
		limit := min(len(typed), toolResultHintMaxCollectionEntries)
		out := make([]any, 0, limit+1)
		for i := range limit {
			v, err := normalizeToolResultHintValue(typed[i], depth+1, false)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		if len(typed) > limit {
			out = append(out, ToolResultHintTruncatedValue)
		}
		return out, nil
	default:
		return nil, fmt.Errorf("unsupported tool result recovery value %T", value)
	}
}

func boundedToolResultHintString(value string) string {
	if len(value) <= toolResultHintMaxStringBytes {
		return value
	}
	const marker = "...[truncated]"
	end := toolResultHintMaxStringBytes - len(marker)
	for end > 0 && !utf8.RuneStart(value[end]) {
		end--
	}
	return value[:end] + marker
}

func normalizeToolResultSupersessionKey(value string) string {
	value = strings.TrimSpace(strings.ToValidUTF8(value, "\uFFFD"))
	if value == "" {
		return ""
	}
	low := strings.ToLower(value)
	for _, m := range []string{"authorization", "password", "secret", "cookie", "api_key", "apikey", "token", "bearer"} {
		if strings.Contains(low, m) {
			digest := sha256.Sum256([]byte(value))
			return "redacted:" + hex.EncodeToString(digest[:8])
		}
	}
	return boundedToolResultHintString(value)
}

func IsSensitiveToolContextKey(key string) bool {
	norm := strings.Map(func(r rune) rune {
		switch {
		case r >= 'A' && r <= 'Z':
			return r + ('a' - 'A')
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			return r
		default:
			return -1
		}
	}, strings.TrimSpace(key))
	for _, m := range []string{"authorization", "authentication", "password", "passwd", "secret", "token", "apikey", "cookie", "credential", "privatekey", "accesskey", "sessionkey", "signingkey", "bearer"} {
		if strings.Contains(norm, m) {
			return true
		}
	}
	return norm == "auth" || strings.HasSuffix(norm, "auth")
}

func ContainsSensitiveToolContextMaterial(value string) bool {
	low := strings.ToLower(value)
	for _, m := range []string{
		"authorization=", "authorization:", "password=", "password:", "passwd=", "passwd:",
		"secret=", "secret:", "cookie=", "cookie:", "token=", "token:", "api_key=", "api_key:",
		"apikey=", "apikey:", "credential=", "credential:", "private_key=", "private_key:",
		"access_key=", "access_key:", "session_key=", "session_key:",
	} {
		if strings.Contains(low, m) {
			return true
		}
	}
	fields := strings.Fields(low)
	for i := 0; i+1 < len(fields); i++ {
		if strings.Trim(fields[i], " :\t\r\n") == "bearer" && strings.TrimSpace(fields[i+1]) != "" {
			return true
		}
	}
	return false
}

func ValidateToolArtifactPersistence(p ToolArtifactPersistence) error {
	if !p.Attempted {
		return errors.New("tool artifact persistence must be marked attempted")
	}
	if p.Complete {
		if p.FailureReason != "" {
			return errors.New("complete tool artifact persistence cannot have a failure reason")
		}
		return nil
	}
	switch p.FailureReason {
	case ToolArtifactFailureStoreUnavailable, ToolArtifactFailureBegin, ToolArtifactFailureWrite, ToolArtifactFailureCommit:
		return nil
	default:
		return fmt.Errorf("invalid tool artifact persistence failure %q", p.FailureReason)
	}
}

func EstimateToolResultTokens(byteCount int64) int {
	if byteCount <= 0 {
		return 0
	}
	est := (byteCount + 3) / 4
	if maxInt := int64(^uint(0) >> 1); est > maxInt {
		return int(maxInt)
	}
	return int(est)
}
