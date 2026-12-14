package tool

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	agentschema "github.com/alfredxw/denova/agent/schema"
	"github.com/invopop/jsonschema"
	"github.com/kaptinlin/jsonrepair"
	v6 "github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
	"golang.org/x/text/language"
	"golang.org/x/text/message"
)

const independentBatchComment = "agent:independent-batch-item"

var (
	compiledSchemaCache sync.Map // string(schemaJSON) -> *v6.Schema
	schemaErrorPrinter  = message.NewPrinter(language.English)
)

type ToolArgumentIssue struct {
	Code    string `json:"code"`
	Path    string `json:"path"`
	Message string `json:"message"`
}

type ToolArgumentsError struct {
	Issues []ToolArgumentIssue `json:"issues"`
}

func (e *ToolArgumentsError) Error() string {
	if e == nil || len(e.Issues) == 0 {
		return "invalid tool arguments"
	}
	return fmt.Sprintf("%s: %s", e.Issues[0].Path, e.Issues[0].Message)
}

func toolArgumentError(code, path, format string, values ...any) error {
	return &ToolArgumentsError{Issues: []ToolArgumentIssue{{Code: code, Path: path, Message: fmt.Sprintf(format, values...)}}}
}

func NormalizeToolArguments(info *agentschema.ToolInfo, arguments string) (string, error) {
	if info == nil {
		return "", toolArgumentError("schema_unavailable", "$", "tool info is nil")
	}
	schema, err := info.ToJSONSchema()
	if err != nil {
		return "", toolArgumentError("schema_unavailable", "$", "%v", err)
	}
	return normalizeToolArgumentsWithSchema(arguments, schema)
}

func normalizeToolArgumentsWithSchema(arguments string, schema *jsonschema.Schema) (string, error) {
	if strings.TrimSpace(arguments) == "" {
		return "", toolArgumentError("invalid_json", "$", "empty JSON input")
	}
	value, err := decodeToolArgumentsJSON(arguments)
	if err != nil {
		return "", toolArgumentError("invalid_json", "$", "%v", err)
	}
	norm, err := normalizeJSONValue("$", value, schema)
	if err != nil {
		return "", err
	}
	if err := validateWithCompiledSchema(norm, schema); err != nil {
		return "", err
	}
	enc, err := json.Marshal(norm)
	if err != nil {
		return "", toolArgumentError("invalid_json", "$", "encode normalized arguments: %v", err)
	}
	return string(enc), nil
}

func CanonicalizeToolArgumentsJSON(arguments string) (string, error) {
	if strings.TrimSpace(arguments) == "" {
		return "", toolArgumentError("invalid_json", "$", "empty JSON input")
	}
	value, err := decodeToolArgumentsJSON(arguments)
	if err != nil {
		return "", toolArgumentError("invalid_json", "$", "%v", err)
	}
	obj, ok := value.(map[string]any)
	if !ok || obj == nil {
		return "", toolArgumentError("type_conflict", "$", "tool arguments must be a JSON object")
	}
	enc, err := json.Marshal(obj)
	if err != nil {
		return "", toolArgumentError("invalid_json", "$", "encode canonical arguments: %v", err)
	}
	return string(enc), nil
}

func ValidateToolArgumentsJSON(arguments string) error {
	if arguments = strings.TrimSpace(arguments); arguments == "" {
		return nil
	}
	value, err := decodeJSONValue(arguments)
	if err != nil {
		return err
	}
	if obj, ok := value.(map[string]any); !ok || obj == nil {
		return errors.New("arguments must be a JSON object")
	}
	return nil
}

func NormalizeToolCallForModelContext(call agentschema.ToolCall, result *agentschema.ToolResultSummary) (agentschema.ToolCall, error) {
	callID, toolName, callType := strings.TrimSpace(call.ID), strings.TrimSpace(call.Function.Name), strings.TrimSpace(call.Type)
	if callID == "" || call.ID != callID || toolName == "" || call.Function.Name != toolName {
		return agentschema.ToolCall{}, errors.New("tool call requires canonical id and function name")
	}
	if call.Type != callType || (callType != "" && callType != "function") {
		return agentschema.ToolCall{}, fmt.Errorf("tool call has unsupported type %q", call.Type)
	}
	if call.Index != nil && *call.Index < 0 {
		return agentschema.ToolCall{}, errors.New("tool call index cannot be negative")
	}
	if err := ValidateToolArgumentsJSON(call.Function.Arguments); err != nil {
		if result == nil || (result.SyntheticReason != agentschema.ToolSyntheticInvalidArguments && result.SyntheticReason != agentschema.ToolSyntheticModelIncomplete) {
			return agentschema.ToolCall{}, fmt.Errorf("tool call arguments: %w", err)
		}
		call.Function.Arguments = `{}`
	}
	return call, nil
}

func decodeToolArgumentsJSON(arguments string) (any, error) {
	if value, err := decodeJSONValue(arguments); err == nil {
		return value, nil
	} else {
		repaired, repairErr := jsonrepair.Repair(arguments)
		if repairErr != nil {
			return nil, fmt.Errorf("strict JSON decode failed: %v; automatic repair failed: %w", err, repairErr)
		}
		val, repErr := decodeJSONValue(repaired)
		if repErr != nil {
			return nil, fmt.Errorf("strict JSON decode failed: %v; repaired JSON is still invalid: %w", err, repErr)
		}
		return val, nil
	}
}

func decodeJSONValue(arguments string) (any, error) {
	dec := json.NewDecoder(strings.NewReader(arguments))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return nil, err
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err == nil {
			return nil, errors.New("multiple JSON values are not allowed")
		}
		return nil, fmt.Errorf("invalid trailing JSON: %w", err)
	}
	return value, nil
}

func normalizeJSONValue(path string, value any, schema *jsonschema.Schema) (any, error) {
	if schema == nil || schema.Comments == independentBatchComment {
		return cloneJSONValue(value), nil
	}
	cur := cloneJSONValue(value)
	for _, cand := range schema.AllOf {
		var err error
		if cur, err = normalizeJSONValue(path, cur, cand); err != nil {
			return nil, err
		}
	}
	if len(schema.OneOf) != 0 {
		if norm, ok := normalizeMatchingBranch(path, cur, schema.OneOf, true); ok {
			cur = norm
		}
	}
	if len(schema.AnyOf) != 0 {
		if norm, ok := normalizeMatchingBranch(path, cur, schema.AnyOf, false); ok {
			cur = norm
		}
	}
	cur = coerceJSONPrimitive(cur, schema)
	switch typed := cur.(type) {
	case map[string]any:
		if schema.Type != "" && schema.Type != "object" {
			return typed, nil
		}
		return normalizeJSONObject(path, typed, schema)
	case []any:
		if schema.Type != "" && schema.Type != "array" {
			return typed, nil
		}
		res := make([]any, len(typed))
		for i, item := range typed {
			itemSchema := schema.Items
			if i < len(schema.PrefixItems) {
				itemSchema = schema.PrefixItems[i]
			}
			var err error
			if res[i], err = normalizeJSONValue(fmt.Sprintf("%s[%d]", path, i), item, itemSchema); err != nil {
				return nil, err
			}
		}
		return res, nil
	default:
		return cur, nil
	}
}

func normalizeMatchingBranch(path string, value any, branches []*jsonschema.Schema, exactlyOne bool) (any, bool) {
	var matched []any
	for _, b := range branches {
		if norm, err := normalizeJSONValue(path, value, b); err == nil && validateWithCompiledSchema(norm, b) == nil {
			matched = append(matched, norm)
		}
	}
	if len(matched) == 1 {
		return matched[0], true
	}
	if !exactlyOne && len(matched) > 1 {
		first, _ := json.Marshal(matched[0])
		for _, cand := range matched[1:] {
			if enc, _ := json.Marshal(cand); !bytes.Equal(first, enc) {
				return nil, false
			}
		}
		return matched[0], true
	}
	return nil, false
}

func coerceJSONPrimitive(value any, schema *jsonschema.Schema) any {
	if schema == nil || schema.Type == "" || len(schema.Enum) != 0 || schema.Const != nil {
		return value
	}
	if num, ok := value.(json.Number); ok && schema.Type == "integer" {
		if r, ok := new(big.Rat).SetString(num.String()); ok && r.IsInt() {
			return json.Number(r.Num().String())
		}
		return value
	}
	text, ok := value.(string)
	if !ok {
		return value
	}
	trimmed := strings.TrimSpace(text)
	switch schema.Type {
	case "boolean":
		if trimmed == "true" {
			return true
		}
		if trimmed == "false" {
			return false
		}
	case "number", "integer":
		v, err := decodeJSONValue(trimmed)
		if err != nil {
			return value
		}
		if _, ok := v.(json.Number); !ok {
			return value
		}
		r, valid := new(big.Rat).SetString(trimmed)
		if !valid {
			return value
		}
		if schema.Type == "integer" {
			if !r.IsInt() {
				return value
			}
			return json.Number(r.Num().String())
		}
		return json.Number(trimmed)
	}
	return value
}

func normalizeJSONObject(path string, value map[string]any, schema *jsonschema.Schema) (map[string]any, error) {
	res := make(map[string]any, len(value))
	recognized := 0
	var dropped []string
	for k, child := range value {
		prop, matched := schemaProperty(schema, k)
		if !matched && schema.AdditionalProperties != nil {
			if enc, err := json.Marshal(schema.AdditionalProperties); err == nil && string(enc) == "false" {
				dropped = append(dropped, k)
				continue
			}
			prop, matched = schema.AdditionalProperties, true
		}
		if !matched {
			res[k] = cloneJSONValue(child)
			continue
		}
		recognized++
		norm, err := normalizeJSONValue(path+"."+k, child, prop)
		if err != nil {
			return nil, err
		}
		res[k] = norm
	}
	if len(value) > 0 && recognized == 0 && len(dropped) > 0 {
		sort.Strings(dropped)
		return nil, toolArgumentError("unsupported_arguments", path, "no supported properties were provided; unsupported: %s", strings.Join(dropped, ", "))
	}
	if schema.Properties != nil {
		for pair := schema.Properties.Oldest(); pair != nil; pair = pair.Next() {
			if _, ok := res[pair.Key]; ok || pair.Value == nil || pair.Value.Default == nil {
				continue
			}
			enc, err := json.Marshal(pair.Value.Default)
			if err != nil {
				return nil, toolArgumentError("invalid_default", path+"."+pair.Key, "%v", err)
			}
			dec, err := decodeJSONValue(string(enc))
			if err != nil {
				return nil, toolArgumentError("invalid_default", path+"."+pair.Key, "%v", err)
			}
			norm, err := normalizeJSONValue(path+"."+pair.Key, dec, pair.Value)
			if err != nil {
				return nil, toolArgumentError("invalid_default", path+"."+pair.Key, "%v", err)
			}
			res[pair.Key] = norm
		}
	}
	return res, nil
}

func validateWithCompiledSchema(value any, schema *jsonschema.Schema) error {
	if schema == nil || schema.Comments == independentBatchComment {
		return nil
	}
	compiled, err := compileToolSchema(schema)
	if err != nil {
		return toolArgumentError("schema_unavailable", "$", "%v", err)
	}
	if err := compiled.Validate(value); err != nil {
		return validationErrorToToolError(err)
	}
	return nil
}

func compileToolSchema(schema *jsonschema.Schema) (*v6.Schema, error) {
	raw, err := json.Marshal(schema)
	if err != nil {
		return nil, err
	}
	key := string(raw)
	if cached, ok := compiledSchemaCache.Load(key); ok {
		return cached.(*v6.Schema), nil
	}
	doc, err := v6.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	doc = stripIndependentBatchSubschemas(doc)
	c := v6.NewCompiler()
	if err := c.AddResource("schema.json", doc); err != nil {
		return nil, err
	}
	compiled, err := c.Compile("schema.json")
	if err != nil {
		return nil, err
	}
	compiledSchemaCache.Store(key, compiled)
	return compiled, nil
}

func stripIndependentBatchSubschemas(node any) any {
	switch t := node.(type) {
	case map[string]any:
		if comment, _ := t["$comment"].(string); comment == independentBatchComment {
			return map[string]any{}
		}
		for k, v := range t {
			t[k] = stripIndependentBatchSubschemas(v)
		}
	case []any:
		for i, v := range t {
			t[i] = stripIndependentBatchSubschemas(v)
		}
	}
	return node
}

func validationErrorToToolError(err error) error {
	var verr *v6.ValidationError
	if !errors.As(err, &verr) {
		return toolArgumentError("constraint_violation", "$", "%v", err)
	}
	leaf := verr
	for len(leaf.Causes) > 0 {
		switch k := leaf.ErrorKind.(type) {
		case *kind.OneOf:
			if len(k.Subschemas) > 1 {
				goto done
			}
			leaf = leaf.Causes[0]
		case *kind.AnyOf, *kind.AllOf, *kind.Schema, *kind.Group, *kind.Reference:
			leaf = leaf.Causes[0]
		default:
			goto done
		}
	}
done:
	path := formatInstancePath(leaf.InstanceLocation)
	switch k := leaf.ErrorKind.(type) {
	case *kind.Required:
		if len(k.Missing) > 0 {
			return toolArgumentError("missing_required", path+"."+k.Missing[0], "required property is missing")
		}
		return toolArgumentError("missing_required", path, "%s", k.LocalizedString(schemaErrorPrinter))
	case *kind.Type:
		return toolArgumentError("type_conflict", path, "%s", k.LocalizedString(schemaErrorPrinter))
	case *kind.OneOf:
		if len(k.Subschemas) > 1 {
			return toolArgumentError("branch_ambiguity", path, "matches %d oneOf branches", len(k.Subschemas))
		}
		return toolArgumentError("branch_no_match", path, "%s", k.LocalizedString(schemaErrorPrinter))
	case *kind.AnyOf:
		return toolArgumentError("branch_no_match", path, "%s", k.LocalizedString(schemaErrorPrinter))
	case *kind.FalseSchema:
		return toolArgumentError("schema_rejected", path, "value is not allowed by schema")
	default:
		return toolArgumentError("constraint_violation", path, "%s", leaf.ErrorKind.LocalizedString(schemaErrorPrinter))
	}
}

func formatInstancePath(location []string) string {
	if len(location) == 0 {
		return "$"
	}
	var b strings.Builder
	b.WriteByte('$')
	for _, seg := range location {
		if _, err := strconv.Atoi(seg); err == nil {
			b.WriteByte('[')
			b.WriteString(seg)
			b.WriteByte(']')
		} else {
			b.WriteByte('.')
			b.WriteString(seg)
		}
	}
	return b.String()
}

func schemaProperty(schema *jsonschema.Schema, key string) (*jsonschema.Schema, bool) {
	if schema.Properties != nil {
		if p, ok := schema.Properties.Get(key); ok {
			return p, true
		}
	}
	for pattern, prop := range schema.PatternProperties {
		if re, err := regexp.Compile(pattern); err == nil && re.MatchString(key) {
			return prop, true
		}
	}
	return nil, false
}

func cloneJSONValue(value any) any {
	switch t := value.(type) {
	case map[string]any:
		res := make(map[string]any, len(t))
		for k, v := range t {
			res[k] = cloneJSONValue(v)
		}
		return res
	case []any:
		res := make([]any, len(t))
		for i, v := range t {
			res[i] = cloneJSONValue(v)
		}
		return res
	default:
		return t
	}
}
