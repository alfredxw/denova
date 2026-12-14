package skills

import (
	"fmt"
	"regexp"
	"strings"

	"denova/config"
	"denova/internal/portablepath"

	"gopkg.in/yaml.v3"
)

const (
	SkillFileName             = "SKILL.md"
	ScopeBuiltin   Scope      = "builtin"
	ScopeUser      Scope      = "user"
	ScopeWorkspace Scope      = "workspace"
	ScopeShared    Scope      = "shared"
	CategoryGeneral           = "general"
	CategoryWriting           = "writing"
	CategoryGame              = "game"
	CategoryImage             = "image"
	CategoryResearch          = "research"
	CategoryConfiguration     = "configuration"
	CapabilityWritingWorkflow = "writing-workflow"
)

type Scope string
type ContextMode string

const (
	ContextModeFork            ContextMode = "fork"
	ContextModeForkWithContext ContextMode = "fork_with_context"
)

type FrontMatter struct {
	Name         string      `yaml:"name"`
	Description  string      `yaml:"description"`
	Category     string      `yaml:"category"`
	Capabilities []string    `yaml:"capabilities"`
	Context      ContextMode `yaml:"context"`
	Agent        string      `yaml:"agent"`
	Model        string      `yaml:"model"`
}

func (f FrontMatter) HasCapability(capability string) bool {
	capability = strings.TrimSpace(capability)
	for _, c := range f.Capabilities {
		if strings.TrimSpace(c) == capability {
			return true
		}
	}
	return false
}

type CreateMetadata struct {
	Description  string
	Agents       []string
	Category     string
	Capabilities []string
}

type Skill struct {
	FrontMatter
	Content       string
	BaseDirectory string
}

type ReferenceRead struct {
	URI     string
	Content string
	Offset  int
	Limit   int
	Total   int
}

type Directory struct {
	Scope          Scope  `json:"scope"`
	Path           string `json:"path"`
	Writable       bool   `json:"writable"`
	settingsRoot   string
	disabled       bool
	disabledSkills map[string]bool
}

type ScopeInfo struct {
	Scope    Scope  `json:"scope"`
	Path     string `json:"path"`
	Writable bool   `json:"writable"`
}

type SkillSummary struct {
	Name         string   `json:"name"`
	Description  string   `json:"description"`
	Category     string   `json:"category"`
	Capabilities []string `json:"capabilities,omitempty"`
	Context      string   `json:"context,omitempty"`
	Agent        string   `json:"agent,omitempty"`
	Model        string   `json:"model,omitempty"`
	Scope        Scope    `json:"scope"`
	Path         string   `json:"path"`
	Editable     bool     `json:"editable"`
	Active       bool     `json:"active"`
	Enabled      bool     `json:"enabled"`
	UpdatedAt    string   `json:"updated_at,omitempty"`
}

type SkillFile struct {
	Path      string `json:"path"`
	Size      int64  `json:"size"`
	Entry     bool   `json:"entry"`
	Editable  bool   `json:"editable"`
	UpdatedAt string `json:"updated_at,omitempty"`
}

type Snapshot struct {
	Scopes        []ScopeInfo    `json:"scopes"`
	Skills        []SkillSummary `json:"skills"`
	SharedEnabled bool           `json:"shared_enabled"`
}

type Document struct {
	SkillSummary
	Content  string      `json:"content"`
	Revision string      `json:"revision"`
	Files    []SkillFile `json:"files,omitempty"`
}

type FileDocument struct {
	Skill    SkillSummary `json:"skill"`
	File     SkillFile    `json:"file"`
	Content  string       `json:"content"`
	Revision string       `json:"revision"`
}

type DeletedFile struct {
	Skill    SkillSummary `json:"skill"`
	Path     string       `json:"path"`
	Revision string       `json:"revision"`
}

var skillNamePattern = regexp.MustCompile(`^[\p{L}\p{N}][\p{L}\p{N}\p{M}\x{200C}\x{200D}_-]{0,63}$`)

func ValidateName(name string) error {
	name = strings.TrimSpace(name)
	if !skillNamePattern.MatchString(name) || len(name) > portablepath.MaxComponentBytes {
		return fmt.Errorf("skill name must contain 1-64 Unicode letters, numbers, combining marks, joiners, underscores or hyphens, start with a letter or number, and fit within %d UTF-8 bytes", portablepath.MaxComponentBytes)
	}
	return nil
}

func ResolveWritingSkillName(cfg *config.Config, selected string) string {
	if name := strings.TrimSpace(selected); name != "" {
		return name
	}
	if cfg != nil {
		if name := strings.TrimSpace(cfg.WritingSkillDefault); name != "" {
			return name
		}
	}
	return config.DefaultWritingSkillName
}

func DefaultContent(name, description string, agents ...string) string {
	return DefaultContentWithMetadata(name, CreateMetadata{Description: description, Agents: agents})
}

func DefaultContentWithMetadata(name string, meta CreateMetadata) string {
	desc := strings.TrimSpace(meta.Description)
	if desc == "" {
		desc = fmt.Sprintf("Use this skill when the user asks for %s-specific guidance.", name)
	}
	raw, _ := yaml.Marshal(struct {
		Name         string   `yaml:"name"`
		Description  string   `yaml:"description"`
		Category     string   `yaml:"category,omitempty"`
		Capabilities []string `yaml:"capabilities,omitempty"`
		Agent        string   `yaml:"agent,omitempty"`
	}{name, desc, normalizeCategory(meta.Category), uniqueTrimmed(meta.Capabilities), strings.Join(uniqueTrimmed(meta.Agents), ",")})
	return fmt.Sprintf("---\n%s---\n\n# %s\n\nDescribe when to use this skill, what context to gather, and the concrete workflow the agent should follow.\n", string(raw), name)
}

func RenameDocument(content, name string) (string, error) {
	if err := ValidateName(name); err != nil {
		return "", err
	}
	fm, body, err := parseFrontmatter(content)
	if err != nil {
		return "", err
	}
	var node yaml.Node
	if err := yaml.Unmarshal([]byte(fm), &node); err != nil {
		return "", err
	}
	if len(node.Content) != 1 || node.Content[0].Kind != yaml.MappingNode {
		return "", fmt.Errorf("Skill frontmatter must be a mapping")
	}
	mapping, found := node.Content[0], false
	for i := 0; i < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == "name" {
			mapping.Content[i+1] = &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: name}
			found = true
			break
		}
	}
	if !found {
		return "", fmt.Errorf("Skill frontmatter name is required")
	}
	raw, err := yaml.Marshal(&node)
	if err != nil {
		return "", err
	}
	return "---\n" + string(raw) + "---\n" + body, nil
}

func parseFrontmatter(data string) (string, string, error) {
	data = strings.TrimSpace(data)
	if !strings.HasPrefix(data, "---") {
		return "", "", fmt.Errorf("file does not start with frontmatter delimiter")
	}
	rest := data[3:]
	end := strings.Index(rest, "\n---")
	if end == -1 {
		return "", "", fmt.Errorf("frontmatter closing delimiter not found")
	}
	return strings.TrimSpace(rest[:end]), strings.TrimPrefix(rest[end+4:], "\n"), nil
}

func normalizeCategory(c string) string {
	if c = strings.TrimSpace(c); c != "" {
		return c
	}
	return CategoryGeneral
}

func uniqueTrimmed(values []string) []string {
	seen := make(map[string]bool, len(values))
	out := make([]string, 0, len(values))
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}
