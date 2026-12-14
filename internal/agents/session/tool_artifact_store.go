package session

import (
	"context"
	"fmt"
	"path/filepath"

	"denova/internal/agents/toolartifact"

	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

const sessionToolArtifactDirectorySuffix = ".artifacts"

// ToolArtifactStore returns the filesystem adapter bound to this canonical
// session. Artifact lifetime follows the session journal lifetime. The shared
// store implementation applies the same boundary and publication rules used
// by writing and game conversations.
func (s *Session) ToolArtifactStore() agenttool.ToolArtifactBackend {
	basePath := s.artifactBasePath()
	if basePath == "" {
		return nil
	}
	store, err := toolartifact.NewBoundedStore(
		filepath.Dir(basePath),
		sessionToolArtifactDirectory(basePath),
	)
	if err != nil {
		return failedToolArtifactStore{err: err}
	}
	return store
}

type failedToolArtifactStore struct{ err error }

func (store failedToolArtifactStore) BeginToolArtifact(context.Context, agenttool.ToolArtifactRequest) (agenttool.ToolArtifactWriter, error) {
	return nil, fmt.Errorf("initialize session tool artifact store: %w", store.err)
}

func (store failedToolArtifactStore) VerifyToolArtifact(context.Context, agentschema.ToolArtifactRef, agenttool.ToolArtifactRequest) error {
	return fmt.Errorf("initialize session tool artifact store: %w", store.err)
}

func sessionToolArtifactDirectory(journalPath string) string {
	return filepath.Clean(journalPath) + sessionToolArtifactDirectorySuffix
}
