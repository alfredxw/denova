// Package state defines the durable and model-facing mutation contract used by
// interactive stories. It is deliberately independent from story storage and
// Actor schema compilation so both layers can depend on one canonical format.
package state

import (
	"encoding/json"
	"fmt"
	"strings"
)

const (
	SourceTurnResult = "turn_result"

	Replace = "replace"
	Delta   = "delta"
	Create  = "create"
	Archive = "archive"
	Restore = "restore"
)

// Op is the replayable state reducer input persisted with a story event.
type Op struct {
	Op           string `json:"op"`
	Path         string `json:"path"`
	Value        any    `json:"value,omitempty"`
	Reason       string `json:"reason,omitempty"`
	SourceTurnID string `json:"source_turn_id,omitempty"`
	SourceKind   string `json:"source_kind,omitempty"`
	SourceID     string `json:"source_id,omitempty"`
}

// Update is the small, model-facing state mutation contract. Path is an RFC
// 6901 JSON Pointer whose first segment is a stable Actor ID.
type Update struct {
	Op    string `json:"op" jsonschema:"enum=replace,enum=delta,enum=create,enum=archive,enum=restore" jsonschema_description:"State operation: replace/delta updates a field, create adds an Actor, and archive/restore changes runtime participation."`
	Path  string `json:"path" jsonschema_description:"Schema-bound JSON Pointer beginning with a stable actor_id, for example /protagonist/health."`
	Value any    `json:"value" jsonschema_description:"Target value for replace/create, or numeric change for delta."`
}

// NormalizeUpdates canonicalizes operation names and pointer whitespace while
// preserving the complete submitted list and values.
func NormalizeUpdates(updates []Update) []Update {
	if updates == nil {
		return []Update{}
	}
	result := make([]Update, len(updates))
	for i, u := range updates {
		u.Op, u.Path = strings.ToLower(strings.TrimSpace(u.Op)), strings.TrimSpace(u.Path)
		result[i] = u
	}
	return result
}

// ValidateUpdate validates the transport shape before schema-aware compiling.
func ValidateUpdate(u Update) error {
	switch u.Op {
	case Replace, Delta, Create, Archive, Restore:
	default:
		return fmt.Errorf("op 必须是 replace、delta、create、archive 或 restore")
	}
	if _, err := ParsePath(u.Path); err != nil {
		return err
	}
	if u.Value == nil {
		return fmt.Errorf("value 不能为空")
	}
	if u.Op == Delta {
		switch u.Value.(type) {
		case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64, json.Number:
		default:
			return fmt.Errorf("delta 的 value 必须是 number")
		}
	}
	return nil
}

// ParsePath parses an RFC 6901 JSON Pointer into non-empty unescaped segments.
func ParsePath(path string) ([]string, error) {
	if !strings.HasPrefix(path, "/") || path == "/" {
		return nil, fmt.Errorf("path 必须是以 / 开头的非空 JSON Pointer")
	}
	rawSegments := strings.Split(path[1:], "/")
	segments := make([]string, 0, len(rawSegments))
	for _, raw := range rawSegments {
		var sb strings.Builder
		for i := 0; i < len(raw); i++ {
			if raw[i] != '~' {
				sb.WriteByte(raw[i])
				continue
			}
			if i+1 >= len(raw) {
				return nil, fmt.Errorf("JSON Pointer 包含无效的 ~ 转义")
			}
			i++
			switch raw[i] {
			case '0':
				sb.WriteByte('~')
			case '1':
				sb.WriteByte('/')
			default:
				return nil, fmt.Errorf("JSON Pointer 只允许 ~0 和 ~1 转义")
			}
		}
		if sb.Len() == 0 {
			return nil, fmt.Errorf("状态路径不能包含空段")
		}
		segments = append(segments, sb.String())
	}
	return segments, nil
}

func FormatPath(segments []string) string {
	escaped := make([]string, len(segments))
	for i, seg := range segments {
		escaped[i] = strings.ReplaceAll(strings.ReplaceAll(seg, "~", "~0"), "/", "~1")
	}
	return "/" + strings.Join(escaped, "/")
}

func OverlappingPath(existing [][]string, candidate []string) string {
	for _, cur := range existing {
		limit := min(len(cur), len(candidate))
		matches := true
		for i := 0; i < limit && matches; i++ {
			matches = cur[i] == candidate[i]
		}
		if matches {
			return FormatPath(cur)
		}
	}
	return ""
}

func CloneObject(value any) (map[string]any, bool) {
	obj, ok := value.(map[string]any)
	if !ok {
		return nil, false
	}
	data, err := json.Marshal(obj)
	if err != nil {
		return nil, false
	}
	out := map[string]any{}
	return out, json.Unmarshal(data, &out) == nil
}

func NestedValue(root map[string]any, path []string) (any, bool) {
	cur := any(root)
	for _, seg := range path {
		obj, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		if cur, ok = obj[seg]; !ok {
			return nil, false
		}
	}
	return cur, true
}

func SetNestedValue(root map[string]any, path []string, value any, requireExisting bool) error {
	cur := root
	for i, seg := range path {
		if i == len(path)-1 {
			if _, exists := cur[seg]; requireExisting && !exists {
				return fmt.Errorf("目标叶子不存在")
			}
			cur[seg] = value
			return nil
		}
		next, exists := cur[seg]
		if !exists {
			if requireExisting {
				return fmt.Errorf("目标子路径不存在: %s", seg)
			}
			next = map[string]any{}
			cur[seg] = next
		}
		child, ok := next.(map[string]any)
		if !ok {
			return fmt.Errorf("目标子路径不是 object: %s", seg)
		}
		cur = child
	}
	return fmt.Errorf("目标子路径不能为空")
}
