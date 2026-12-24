// Package delegation carries Denova's immutable child-Agent catalog between
// the builder and execution adapter.
package delegation

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/alfredxw/denova/agent"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
	agenttool "github.com/alfredxw/denova/agent/tool"
	publictools "github.com/alfredxw/denova/agent/tool/builtin"
)

const (
	ParentSessionAttribute = agent.ParentSessionAttribute
	ChildAgentAttribute    = "agent"
)

type Child struct {
	Name, Description string
	Definition        agent.Definition
	Identity          agentschema.CapabilityIdentity
}

type Config struct {
	Capability         string
	MaxResultBytes     int
	Parallelism        int
	ValidationIdentity agentschema.CapabilityIdentity
	Validate           func(context.Context, []agenttool.ToolDefinition) error `json:"-"`
}

type Catalog struct {
	base     agenttool.Toolset
	children []Child
	config   Config
	identity agentschema.CapabilityIdentity
}

type childIdentitySummary struct {
	Name, Description string
	Identity          agentschema.CapabilityIdentity
}

func NewCatalog(base agenttool.Toolset, cfg Config, children ...Child) (*Catalog, error) {
	if base == nil {
		var err error
		if base, err = agenttool.StaticTools(); err != nil {
			return nil, fmt.Errorf("construct empty delegation base Toolset: %w", err)
		}
	}
	cfg.Capability = strings.TrimSpace(cfg.Capability)
	if cfg.Capability == "" || cfg.MaxResultBytes <= 0 || cfg.Parallelism <= 0 || cfg.Validate == nil ||
		cfg.ValidationIdentity.Kind == "" || cfg.ValidationIdentity.Version == 0 {
		return nil, errors.New("delegation Catalog requires capability, positive result limit, positive parallelism, and identified manifest validation")
	}
	resolved, summaries, seen := make([]Child, len(children)), make([]childIdentitySummary, len(children)), make(map[string]struct{}, len(children))
	for i, child := range children {
		child.Name, child.Description = strings.TrimSpace(child.Name), strings.TrimSpace(child.Description)
		if child.Name == "" || child.Definition.Model == nil || child.Identity.Kind == "" || child.Identity.Version == 0 {
			return nil, fmt.Errorf("delegation child %d is incomplete", i)
		}
		if _, dup := seen[child.Name]; dup {
			return nil, fmt.Errorf("delegation child %q is duplicated", child.Name)
		}
		seen[child.Name] = struct{}{}
		resolved[i], summaries[i] = child, childIdentitySummary{child.Name, child.Description, child.Identity}
	}
	encoded, _ := json.Marshal(struct {
		Base               agentschema.CapabilityIdentity
		Capability         string
		MaxResultBytes     int
		Parallelism        int
		ValidationIdentity agentschema.CapabilityIdentity
		Children           []childIdentitySummary
	}{base.Identity(), cfg.Capability, cfg.MaxResultBytes, cfg.Parallelism, cfg.ValidationIdentity, summaries})
	digest := sha256.Sum256(encoded)
	return &Catalog{base: base, children: resolved, config: cfg, identity: agentschema.CapabilityIdentity{Kind: "denova.tools.tasks", Version: 1, ConfigHash: hex.EncodeToString(digest[:])}}, nil
}

func (c *Catalog) Identity() agentschema.CapabilityIdentity {
	if c == nil {
		return agentschema.CapabilityIdentity{}
	}
	return c.identity
}

func (*Catalog) PrepareTools(context.Context, agenttool.ToolRequest) ([]agenttool.ToolDefinition, error) {
	return nil, errors.New("Denova delegation Catalog is not bound to a durable Agent owner")
}

func (c *Catalog) Children() []Child {
	if c == nil {
		return nil
	}
	return append([]Child(nil), c.children...)
}

func (c *Catalog) Parallelism() int {
	if c == nil {
		return 0
	}
	return c.config.Parallelism
}

func (c *Catalog) MaxResultBytes() int {
	if c == nil {
		return 0
	}
	return c.config.MaxResultBytes
}

func (c *Catalog) Bind(executor publictools.TaskExecutor) (agenttool.Toolset, error) {
	if c == nil || executor == nil {
		return nil, errors.New("bind Denova delegation: Catalog and TaskExecutor are required")
	}
	return &boundCatalog{catalog: c, tasks: publictools.Tasks(executor)}, nil
}

type boundCatalog struct {
	catalog *Catalog
	tasks   agenttool.Toolset
}

func (b *boundCatalog) InitializeDefinition(ctx context.Context) error {
	if b == nil || b.tasks == nil {
		return errors.New("bound Denova delegation Catalog is incomplete")
	}
	if init, ok := b.tasks.(agent.DefinitionInitializer); ok {
		return init.InitializeDefinition(ctx)
	}
	return nil
}

func (b *boundCatalog) Identity() agentschema.CapabilityIdentity {
	if b == nil {
		return agentschema.CapabilityIdentity{}
	}
	return b.catalog.Identity()
}

func (b *boundCatalog) PrepareTools(ctx context.Context, req agenttool.ToolRequest) ([]agenttool.ToolDefinition, error) {
	if b == nil || b.catalog == nil || b.tasks == nil {
		return nil, errors.New("Denova delegation Catalog binding is incomplete")
	}
	base, err := b.catalog.base.PrepareTools(ctx, req)
	if err != nil {
		return nil, err
	}
	tasks, err := b.tasks.PrepareTools(ctx, req)
	if err != nil {
		return nil, err
	}
	for i := range tasks {
		if tasks[i].Tool == nil {
			return nil, fmt.Errorf("delegated Agent tool %d is nil", i)
		}
		tasks[i].Descriptor.Capability = b.catalog.config.Capability
		tasks[i].Descriptor.MaxResultBytes = b.catalog.config.MaxResultBytes
	}
	defs := append(base, tasks...)
	if err := b.catalog.config.Validate(ctx, defs); err != nil {
		return nil, fmt.Errorf("validate delegated Agent tool manifest: %w", err)
	}
	return defs, nil
}

func AsCatalog(toolset agenttool.Toolset) (*Catalog, bool) {
	c, ok := toolset.(*Catalog)
	return c, ok && c != nil
}

func ChildDefinition(definition agent.Definition, name string) (agent.Definition, error) {
	catalog, ok := AsCatalog(definition.Tools)
	if !ok {
		return agent.Definition{}, errors.New("Agent Definition has no delegated child catalog")
	}
	name = strings.TrimSpace(name)
	for _, child := range catalog.children {
		if child.Name == name {
			return child.Definition, nil
		}
	}
	return agent.Definition{}, fmt.Errorf("delegated Agent %q was not found", name)
}

func ParentAttributes(parent agentsession.Key) (map[string]string, error) {
	return agent.ChildSessionAttributes(parent)
}

type RunBinding struct {
	ParentRunID string          `json:"parent_run_id"`
	ParentCycle int             `json:"parent_cycle"`
	HostData    *agent.HostData `json:"host_data"`
}

func BindRun(parent agentschema.RunView, route *agent.HostData) (*agent.HostData, error) {
	if parent.ID == "" || parent.Cycle < 1 || route == nil {
		return nil, errors.New("delegated Run requires current parent Run ownership")
	}
	encoded, err := json.Marshal(RunBinding{ParentRunID: parent.ID, ParentCycle: parent.Cycle, HostData: route})
	if err != nil {
		return nil, err
	}
	return &agent.HostData{Type: "denova.delegated_run", Version: 1, Data: encoded}, nil
}

func DecodeRunBinding(data *agent.HostData) (RunBinding, error) {
	var b RunBinding
	if data == nil || data.Type != "denova.delegated_run" || data.Version != 1 {
		return b, errors.New("delegated Run ownership is unavailable")
	}
	if err := json.Unmarshal(data.Data, &b); err != nil {
		return b, err
	}
	if b.ParentRunID == "" || b.ParentCycle < 1 || b.HostData == nil || !json.Valid(b.HostData.Data) {
		return b, errors.New("delegated Run ownership is invalid")
	}
	return b, nil
}

func ParentSession(child agentsession.Key) (agentsession.Key, error) {
	if !strings.HasPrefix(child.Namespace, "task.") {
		return agentsession.Key{}, errors.New("Session is not a delegated task")
	}
	parent, err := agent.ParentSessionKey(child)
	if err != nil {
		return agentsession.Key{}, fmt.Errorf("decode delegated parent Session: %w", err)
	}
	return parent, nil
}

func ChildName(child agentsession.Key) (string, error) {
	name := strings.TrimSpace(child.Attributes[ChildAgentAttribute])
	if name == "" || child.Namespace != "task."+name {
		return "", errors.New("delegated task Agent identity is invalid")
	}
	return name, nil
}
