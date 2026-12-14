package preset

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"denova/internal/interactive/modulelib"
	"denova/internal/presetlayout"
)

const (
	Version           = 2
	DefaultID         = "game-cg"
	MaxPromptChars    = 4000
	TargetAgentSystem = "agent_system"
	TargetToolRequest = "tool_request"
)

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

type Library struct{ *modulelib.Library[Preset] }

func NewLibrary(novaDir string) *Library {
	return &Library{Library: modulelib.New(modulelib.Spec[Preset]{
		Dir: presetlayout.Image(novaDir), DefaultID: DefaultID, TypeLabel: "image preset",
		RevisionConflictErr: ErrPresetRevisionConflict,
		Builtins:            func() []Preset { return append([]Preset(nil), builtinPresetList...) },
		NormalizeID:         NormalizeID, ValidateID: validateID,
		NewID:         func(Preset) string { return fmt.Sprintf("image-preset-%d", time.Now().UTC().UnixNano()) },
		ValidateWrite: validatePresetWriteBounds, Normalize: normalizePreset, Validate: validatePreset,
		KeepBuiltin: func(cur, _ Preset, rawVer int, _ func() bool) bool { return cur.BuiltinOverridden || rawVer == Version },
		Less: func(a, b Preset, _ map[string]int) bool {
			if a.Custom != b.Custom {
				return !a.Custom
			}
			return a.ID < b.ID
		},
	})}
}

func DefaultPreset() Preset { return builtinPresetList[0] }

func PreparePortable(value Preset) (Preset, error) {
	if err := validatePresetWriteBounds(value); err != nil {
		return Preset{}, err
	}
	value = normalizePreset(value)
	return value, validatePreset(value)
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

func (p Preset) PromptForTargets(targets ...string) string {
	allowed := make(map[string]bool, len(targets))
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

func normalizePreset(p Preset) Preset {
	p.Version, p.ID, p.Name, p.Description = Version, NormalizeID(p.ID), strings.TrimSpace(p.Name), strings.TrimSpace(p.Description)
	legacyPrompt := truncateRunes(p.Prompt, MaxPromptChars)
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
		slot.Target, slot.Content = strings.TrimSpace(slot.Target), truncateRunes(slot.Content, MaxPromptChars)
		out = append(out, slot)
	}
	p.Slots = out
	if len(p.Slots) == 0 && legacyPrompt != "" {
		p.Slots = []Slot{defaultToolRequestSlot(legacyPrompt)}
	}
	p.Prompt = p.PromptForTargets(TargetToolRequest)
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
		hasEnabled = hasEnabled || (slot.Enabled && strings.TrimSpace(slot.Content) != "")
	}
	if !hasEnabled {
		return errors.New("图像方案至少需要一个启用且非空的注入规则")
	}
	return nil
}

func validatePresetWriteBounds(p Preset) error {
	if utf8.RuneCountInString(strings.TrimSpace(p.Prompt)) > MaxPromptChars {
		return fmt.Errorf("prompt exceeds %d characters", MaxPromptChars)
	}
	for i, slot := range p.Slots {
		if utf8.RuneCountInString(strings.TrimSpace(slot.Content)) > MaxPromptChars {
			return fmt.Errorf("slots[%d].content exceeds %d characters", i, MaxPromptChars)
		}
	}
	return nil
}

func validateID(id string) error {
	if strings.TrimSpace(id) == "" {
		return errors.New("图像方案 ID 不能为空")
	}
	if NormalizeID(id) != id {
		return fmt.Errorf("图像方案 ID 包含非法字符: %s", id)
	}
	return nil
}

func truncateRunes(value string, maximum int) string {
	value = strings.TrimSpace(value)
	if runes := []rune(value); len(runes) > maximum {
		return string(runes[:max(maximum, 0)])
	}
	return value
}

func defaultToolRequestSlot(prompt string) Slot {
	return Slot{ID: TargetToolRequest, Name: "图像请求 Prompt", Target: TargetToolRequest, Enabled: true, Content: truncateRunes(prompt, MaxPromptChars)}
}

func builtinPreset(id, name, description, prompt string) Preset {
	return normalizePreset(Preset{Version: Version, ID: id, Name: name, Description: description, Slots: []Slot{defaultToolRequestSlot(prompt)}})
}

var builtinPresetList = []Preset{
	builtinPreset(DefaultID, "游戏CG", "偏互动游戏事件图、角色立绘与关键场景 CG",
		"以高质量插画 CG 视觉呈现，大师级作品，高细节，虚幻5：主体清晰，镜头有戏剧张力，构图服务行动与场景信息；角色服装、道具、环境细节要贴合已发生剧情。光影偏电影化，色彩饱满但不过曝，画面可作为互动剧情关键回合插图。避免文字、水印、logo、UI 面板和未来剧情剧透。"),
	builtinPreset("realistic", "写实", "偏摄影感、真实材质和自然光影",
		"以写实摄影感呈现：强调真实材质、自然光影、可信空间关系和克制的戏剧化处理。人物表情、姿态和环境痕迹应符合当前情境，避免夸张二次元比例、过度滤镜、塑料质感和不必要的幻想装饰。避免文字、水印、logo 和未来剧情剧透。"),
	builtinPreset("2d-illustration", "2D插画", "偏小说插图、手绘感与清晰氛围表达",
		"以精致 2D 插画呈现：线条干净，色块和光影层次清晰，适合小说章节插图和角色场景氛围图。构图要突出主体与情绪，背景保留足够叙事信息但不喧宾夺主。避免过度写实摄影质感、3D 渲染感、文字、水印、logo 和未来剧情剧透。"),
}
