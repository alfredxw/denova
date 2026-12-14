package builtin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/alfredxw/denova/agent"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

type definitionToolset struct {
	build   func(context.Context) (agenttool.Toolset, error)
	once    sync.Once
	toolset agenttool.Toolset
	err     error
}

func defineToolset(build func(context.Context) (agenttool.Toolset, error)) agenttool.Toolset {
	return &definitionToolset{build: build}
}

func (definition *definitionToolset) InitializeDefinition(ctx context.Context) error {
	if definition == nil {
		return errors.New("toolset Definition is nil")
	}
	definition.once.Do(func() {
		if definition.build == nil {
			definition.err = errors.New("toolset Definition builder is nil")
			return
		}
		definition.toolset, definition.err = definition.build(ctx)
		if definition.err == nil && definition.toolset == nil {
			definition.err = errors.New("toolset Definition returned nil")
		}
	})
	return definition.err
}

func (definition *definitionToolset) Identity() agentschema.CapabilityIdentity {
	if err := definition.InitializeDefinition(context.Background()); err != nil {
		return agentschema.CapabilityIdentity{}
	}
	return definition.toolset.Identity()
}

func (definition *definitionToolset) PrepareTools(
	ctx context.Context,
	request agenttool.ToolRequest,
) ([]agenttool.ToolDefinition, error) {
	if err := definition.InitializeDefinition(ctx); err != nil {
		return nil, err
	}
	return definition.toolset.PrepareTools(ctx, request)
}

var _ agent.DefinitionInitializer = (*definitionToolset)(nil)
var _ agenttool.Toolset = (*definitionToolset)(nil)

func validateAdapterIdentity(name string, identity agentschema.CapabilityIdentity) error {
	if strings.TrimSpace(identity.Kind) == "" || identity.Version == 0 {
		return fmt.Errorf("%s requires a stable Identity", name)
	}
	return nil
}

func toolsetIdentity(kind string, config any) agentschema.CapabilityIdentity {
	encoded, err := json.Marshal(config)
	if err != nil {
		return agentschema.CapabilityIdentity{}
	}
	digest := sha256.Sum256(encoded)
	return agentschema.CapabilityIdentity{Kind: kind, Version: 1, ConfigHash: hex.EncodeToString(digest[:])}
}

func (workspace *LocalWorkspace) Identity() agentschema.CapabilityIdentity {
	if workspace == nil {
		return agentschema.CapabilityIdentity{}
	}
	return toolsetIdentity("tools.workspace.local", struct {
		Contract          int
		Root              string
		RipgrepExecutable string
		Limits            WorkspaceLimits
	}{2, workspace.Root(), workspace.ripgrepExecutable, workspace.Limits()})
}
