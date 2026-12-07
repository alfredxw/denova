package reviewapp

import (
	"denova/internal/book"
)

// Runtime carries the workspace, Project Store, and optional services used to
// resolve and atomically consume one-shot review comments.
type Runtime struct {
	Workspace      string
	StateRoot      string
	SessionID      string
	BookService    *book.Service
	VersionService *book.VersionService
}
