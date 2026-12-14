package preset

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"time"

	"denova/internal/presetlayout"
	"denova/internal/revisionfile"
	"denova/internal/revisionjson"
)

const (
	Version           = 2
	DefaultID         = "game-cg"
	MaxPromptChars    = 4000
	TargetAgentSystem = "agent_system"
	TargetToolRequest = "tool_request"
	defaultToolSlotID = "tool_request"
)

type Library struct{ novaDir string }

var ErrPresetRevisionConflict = errors.New("图像方案已被其他操作更新，请重新加载后再保存")

type Preset struct {
	Version           int    `json:"version"`
	ID                string `json:"id"`
	Name              string `json:"name"`
	Description       string `json:"description"`
	Prompt            string `json:"prompt,omitempty"`
	Slots             []Slot `json:"slots,omitempty"`
	Path              string `json:"path,omitempty"`
	Custom            bool   `json:"custom"`
	BuiltinOverridden bool   `json:"builtin_overridden,omitempty"`
	Invalid           bool   `json:"invalid,omitempty"`
	Error             string `json:"error,omitempty"`
	CreatedAt         string `json:"created_at,omitempty"`
	UpdatedAt         string `json:"updated_at,omitempty"`
	Revision          string `json:"revision,omitempty"`
}

type Slot struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Target  string `json:"target"`
	Enabled bool   `json:"enabled"`
	Content string `json:"content"`
}

func NewLibrary(novaDir string) *Library { return &Library{novaDir: novaDir} }
func (l *Library) dir() string           { return presetlayout.Image(l.novaDir) }
func DefaultPreset() Preset              { return builtinPresets[DefaultID] }
func IsBuiltinID(id string) bool         { _, ok := builtinPresets[NormalizeID(id)]; return ok }

func PreparePortable(value Preset) (Preset, error) {
	if err := validatePresetWriteBounds(value); err != nil {
		return Preset{}, err
	}
	value = normalizePreset(value)
	return value, validatePreset(value)
}

func (l *Library) List() ([]Preset, error) {
	if err := l.ensureBuiltins(); err != nil {
		return nil, err
	}
	files, err := filepath.Glob(filepath.Join(l.dir(), "*.json"))
	if err != nil {
		return nil, err
	}
	presets := make([]Preset, 0, len(files))
	for _, file := range files {
		if doc, err := presetFileStore(file).Read(context.Background()); err != nil {
			id := strings.TrimSuffix(filepath.Base(file), ".json")
			presets = append(presets, Preset{ID: id, Path: file, Invalid: true, Error: err.Error(), Custom: !IsBuiltinID(id)})
		} else {
			p := doc.Value
			p.Path, p.Revision = file, doc.Revision
			presets = append(presets, applyPresetOwnership(p))
		}
	}
	sort.Slice(presets, func(i, j int) bool {
		if presets[i].Custom != presets[j].Custom {
			return !presets[i].Custom
		}
		return presets[i].ID < presets[j].ID
	})
	return presets, nil
}

func (l *Library) Get(id string) (Preset, error) {
	if err := l.ensureBuiltins(); err != nil {
		return Preset{}, err
	}
	if id = NormalizeID(id); id == "" {
		id = DefaultID
	}
	if err := validateID(id); err != nil {
		return Preset{}, err
	}
	path := filepath.Join(l.dir(), id+".json")
	doc, err := presetFileStore(path).Read(context.Background())
	if err != nil {
		return Preset{}, err
	}
	p := doc.Value
	p.Path, p.Revision = path, doc.Revision
	return applyPresetOwnership(p), nil
}

func (l *Library) Create(p Preset) (Preset, error) {
	if err := l.ensureBuiltins(); err != nil {
		return Preset{}, err
	}
	if err := validatePresetWriteBounds(p); err != nil {
		return Preset{}, err
	}
	p = normalizePreset(p)
	if p.ID == "" {
		p.ID = fmt.Sprintf("image-preset-%d", time.Now().UTC().UnixNano())
	}
	p.BuiltinOverridden = false
	if err := validatePreset(p); err != nil {
		return Preset{}, err
	}
	path, now := filepath.Join(l.dir(), p.ID+".json"), time.Now().UTC().Format(time.RFC3339Nano)
	p.CreatedAt, p.UpdatedAt = now, now
	doc, err := presetFileStore(path).Create(context.Background(), p)
	if errors.Is(err, revisionjson.ErrAlreadyExists) {
		return Preset{}, fmt.Errorf("图像方案 ID 已存在: %s", p.ID)
	}
	if err != nil {
		return Preset{}, err
	}
	p = doc.Value
	p.Path, p.Revision = path, doc.Revision
	return applyPresetOwnership(p), nil
}

func (l *Library) Update(id string, p Preset, baseRevision string) (Preset, error) {
	if err := l.ensureBuiltins(); err != nil {
		return Preset{}, err
	}
	id = NormalizeID(id)
	if err := validateID(id); err != nil {
		return Preset{}, err
	}
	if err := validatePresetWriteBounds(p); err != nil {
		return Preset{}, err
	}
	p.ID = id
	p = normalizePreset(p)
	if err := validatePreset(p); err != nil {
		return Preset{}, err
	}
	path := filepath.Join(l.dir(), id+".json")
	doc, err := presetFileStore(path).Update(context.Background(), baseRevision, func(current Preset) (Preset, error) {
		p.CreatedAt, p.UpdatedAt, p.BuiltinOverridden = current.CreatedAt, time.Now().UTC().Format(time.RFC3339Nano), IsBuiltinID(id)
		return p, validatePreset(p)
	})
	if err != nil {
		if errors.Is(err, revisionfile.ErrRevisionConflict) || errors.Is(err, revisionjson.ErrRevisionRequired) {
			return Preset{}, fmt.Errorf("%w: %v", ErrPresetRevisionConflict, err)
		}
		return Preset{}, err
	}
	p = doc.Value
	p.Path, p.Revision = path, doc.Revision
	return applyPresetOwnership(p), nil
}

func (l *Library) Delete(id string) error {
	id = NormalizeID(id)
	if err := validateID(id); err != nil {
		return err
	}
	if builtin, ok := builtinPresets[id]; ok {
		if err := os.MkdirAll(l.dir(), 0o755); err != nil {
			return err
		}
		_, err := presetFileStore(filepath.Join(l.dir(), id+".json")).Replace(context.Background(), builtin)
		return err
	}
	return os.Remove(filepath.Join(l.dir(), id+".json"))
}

func (l *Library) ensureBuiltins() error {
	if err := os.MkdirAll(l.dir(), 0o755); err != nil {
		return err
	}
	for id, builtin := range builtinPresets {
		path := filepath.Join(l.dir(), id+".json")
		if raw, err := os.ReadFile(path); err == nil {
			var onDisk Preset
			if json.Unmarshal(raw, &onDisk) == nil && (onDisk.BuiltinOverridden || (onDisk.Version == Version && validatePreset(normalizePreset(onDisk)) == nil)) {
				continue
			}
		}
		if _, err := presetFileStore(path).Replace(context.Background(), builtin); err != nil {
			return err
		}
	}
	return nil
}

func presetFileStore(path string) revisionjson.Store[Preset] {
	return revisionjson.NewStore(path, revisionjson.Codec[Preset]{
		Decode: func(data []byte) (Preset, error) {
			var p Preset
			if err := json.Unmarshal(data, &p); err != nil {
				return Preset{}, fmt.Errorf("解析图像方案 JSON 失败: %w", err)
			}
			p = normalizePreset(p)
			return p, validatePreset(p)
		},
		Encode: func(p Preset) ([]byte, error) {
			p = normalizePreset(p)
			if err := validatePreset(p); err != nil {
				return nil, err
			}
			p.Path, p.Revision, p.Error, p.Invalid, p.Custom = "", "", "", false, false
			data, err := json.MarshalIndent(p, "", "  ")
			return append(data, '\n'), err
		},
	})
}

func normalizePreset(p Preset) Preset {
	p.Version, p.ID, p.Name, p.Description = Version, NormalizeID(p.ID), strings.TrimSpace(p.Name), strings.TrimSpace(p.Description)
	legacyPrompt := truncateRunes(strings.TrimSpace(p.Prompt), MaxPromptChars)
	out, seen := make([]Slot, 0, len(p.Slots)), map[string]bool{}
	for _, slot := range p.Slots {
		if slot.ID = NormalizeID(slot.ID); slot.ID == "" {
			slot.ID = fmt.Sprintf("slot-%d", len(out)+1)
		}
		if seen[slot.ID] {
			continue
		}
		seen[slot.ID] = true
		if slot.Name = strings.TrimSpace(slot.Name); slot.Name == "" {
			slot.Name = slot.ID
		}
		slot.Target, slot.Content = strings.TrimSpace(slot.Target), truncateRunes(strings.TrimSpace(slot.Content), MaxPromptChars)
		out = append(out, slot)
	}
	p.Slots = out
	if len(p.Slots) == 0 && legacyPrompt != "" {
		p.Slots = []Slot{defaultToolRequestSlot(legacyPrompt)}
	}
	p.Prompt = p.PromptForTargets(TargetToolRequest)
	return p
}

func applyPresetOwnership(p Preset) Preset {
	builtin, ok := builtinPresets[NormalizeID(p.ID)]
	if !ok {
		p.Custom, p.BuiltinOverridden = true, false
		return p
	}
	strip := func(v Preset) Preset {
		v = normalizePreset(v)
		v.Path, v.Error, v.CreatedAt, v.UpdatedAt, v.Revision, v.Custom, v.BuiltinOverridden, v.Invalid = "", "", "", "", "", false, false, false
		return v
	}
	p.Custom = false
	p.BuiltinOverridden = p.BuiltinOverridden || !reflect.DeepEqual(strip(p), strip(builtin))
	return p
}

func validatePreset(p Preset) error {
	if err := validateID(p.ID); err != nil {
		return err
	}
	if p.Name == "" {
		return errors.New("图像方案名称不能为空")
	}
	if len(p.Slots) == 0 {
		return errors.New("图像方案至少需要一个注入规则")
	}
	hasEnabled := false
	for _, slot := range p.Slots {
		if slot.Target != TargetAgentSystem && slot.Target != TargetToolRequest {
			return fmt.Errorf("图像方案规则 %q 使用了无效注入位置 %q，仅支持 agent_system、tool_request", slot.Name, slot.Target)
		}
		if slot.Enabled && strings.TrimSpace(slot.Content) != "" {
			hasEnabled = true
		}
	}
	if !hasEnabled {
		return errors.New("图像方案至少需要一个启用且非空的注入规则")
	}
	return nil
}

func validatePresetWriteBounds(p Preset) error {
	if len([]rune(strings.TrimSpace(p.Prompt))) > MaxPromptChars {
		return fmt.Errorf("prompt 超过 %d 个字符 / exceeds %d characters", MaxPromptChars, MaxPromptChars)
	}
	for i, slot := range p.Slots {
		if len([]rune(strings.TrimSpace(slot.Content))) > MaxPromptChars {
			return fmt.Errorf("slots[%d].content 超过 %d 个字符 / exceeds %d characters", i, MaxPromptChars, MaxPromptChars)
		}
	}
	return nil
}

func validateID(id string) error {
	if strings.TrimSpace(id) == "" {
		return fmt.Errorf("图像方案 ID 不能为空")
	}
	if NormalizeID(id) != id {
		return fmt.Errorf("图像方案 ID 包含非法字符: %s", id)
	}
	return nil
}

func NormalizeID(id string) string {
	var sb strings.Builder
	for _, r := range strings.TrimSpace(id) {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			sb.WriteRune(r)
		}
	}
	return sb.String()
}

func truncateRunes(value string, max int) string {
	if max <= 0 {
		return ""
	}
	if runes := []rune(value); len(runes) > max {
		return string(runes[:max])
	}
	return value
}

func (p Preset) PromptForTargets(targets ...string) string {
	allowed := map[string]bool{}
	for _, t := range targets {
		allowed[strings.TrimSpace(t)] = true
	}
	if len(p.Slots) == 0 && allowed[TargetToolRequest] && strings.TrimSpace(p.Prompt) != "" {
		p.Slots = []Slot{defaultToolRequestSlot(p.Prompt)}
	}
	var sb strings.Builder
	for _, slot := range p.Slots {
		if slot.Enabled && allowed[slot.Target] && strings.TrimSpace(slot.Content) != "" {
			fmt.Fprintf(&sb, "## %s（%s）\n\n%s\n\n", slot.Name, slot.Target, strings.TrimSpace(slot.Content))
		}
	}
	return strings.TrimSpace(sb.String())
}

var builtinPresets = map[string]Preset{
	DefaultID: builtinPreset(DefaultID, "游戏CG", "偏互动游戏事件图、角色立绘与关键场景 CG",
		"以高质量插画 CG 视觉呈现，大师级作品，高细节，虚幻5：主体清晰，镜头有戏剧张力，构图服务行动与场景信息；角色服装、道具、环境细节要贴合已发生剧情。光影偏电影化，色彩饱满但不过曝，画面可作为互动剧情关键回合插图。避免文字、水印、logo、UI 面板和未来剧情剧透。"),
	"realistic": builtinPreset("realistic", "写实", "偏摄影感、真实材质和自然光影",
		"以写实摄影感呈现：强调真实材质、自然光影、可信空间关系和克制的戏剧化处理。人物表情、姿态和环境痕迹应符合当前情境，避免夸张二次元比例、过度滤镜、塑料质感和不必要的幻想装饰。避免文字、水印、logo 和未来剧情剧透。"),
	"2d-illustration": builtinPreset("2d-illustration", "2D插画", "偏小说插图、手绘感与清晰氛围表达",
		"以精致 2D 插画呈现：线条干净，色块和光影层次清晰，适合小说章节插图和角色场景氛围图。构图要突出主体与情绪，背景保留足够叙事信息但不喧宾夺主。避免过度写实摄影质感、3D 渲染感、文字、水印、logo 和未来剧情剧透。"),
}

func builtinPreset(id, name, description, prompt string) Preset {
	return normalizePreset(Preset{Version: Version, ID: id, Name: name, Description: description, Slots: []Slot{defaultToolRequestSlot(prompt)}})
}

func defaultToolRequestSlot(prompt string) Slot {
	return Slot{ID: defaultToolSlotID, Name: "图像请求 Prompt", Target: TargetToolRequest, Enabled: true, Content: truncateRunes(strings.TrimSpace(prompt), MaxPromptChars)}
}
