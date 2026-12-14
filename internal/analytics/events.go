// Package analytics owns optional, content-free product usage statistics.
// Callers supply closed categories, never creative content or raw diagnostics.
package analytics

import (
	"context"
	"errors"
	"io/fs"
	"net"
	"slices"
	"sync"
	"time"

	"github.com/alfredxw/denova/agent/model/providers"
)

type Feature string

const (
	Writing    Feature = "writing"
	Game       Feature = "game"
	Chat       Feature = "chat"
	Image      Feature = "image"
	Library    Feature = "library"
	Versions   Feature = "versions"
	Automation Feature = "automation"
	Projects   Feature = "projects"
	Resources  Feature = "resources"
)

var validFeatures = []Feature{Writing, Game, Chat, Image, Library, Versions, Automation, Projects, Resources}

func (f Feature) Valid() bool { return slices.Contains(validFeatures, f) }

type Engine string

const (
	Native      Engine = "native"
	Codex       Engine = "codex"
	Claude      Engine = "claude"
	Grok        Engine = "grok"
	Antigravity Engine = "antigravity"
)

type Trigger string

const (
	User      Trigger = "user"
	Scheduled Trigger = "automation"
)

type Result string

const (
	Success   Result = "success"
	Failure   Result = "failure"
	Cancelled Result = "cancelled"
	Suspended Result = "suspended"
	Preempted Result = "preempted"
)

type Action string

const (
	BookCreated     Action = "book_created"
	ContentExported Action = "content_exported"
	VersionRestored Action = "version_restored"
)

type ErrorCode string

const (
	ErrorUnknown        ErrorCode = "unknown"
	ErrorTimeout        ErrorCode = "timeout"
	ErrorCancelled      ErrorCode = "cancelled"
	ErrorNetwork        ErrorCode = "network"
	ErrorAuthentication ErrorCode = "authentication"
	ErrorRateLimit      ErrorCode = "rate_limit"
	ErrorProvider       ErrorCode = "provider_unavailable"
	ErrorInvalidRequest ErrorCode = "invalid_request"
	ErrorPermission     ErrorCode = "permission_denied"
	ErrorNotFound       ErrorCode = "not_found"
	ErrorHTTP           ErrorCode = "http_error"
	ErrorLocalOnly      ErrorCode = "local_only"
	ErrorConflict       ErrorCode = "conflict"
	ErrorNotConfigured  ErrorCode = "not_configured"
	ErrorPanic          ErrorCode = "panic_recovered"
	ErrorRender         ErrorCode = "react_error"
	ErrorWindow         ErrorCode = "window_error"
	ErrorRejection      ErrorCode = "unhandled_rejection"
	ErrorWhiteScreen    ErrorCode = "white_screen"
	ErrorStartup        ErrorCode = "startup"
)

type ErrorSource string

const (
	Frontend ErrorSource = "frontend"
	Backend  ErrorSource = "backend"
	API      ErrorSource = "api"
)

// Preferences is the public host-level settings projection.
type Preferences struct {
	Enabled    bool `json:"enabled"`
	NoticeSeen bool `json:"notice_seen"`
	Available  bool `json:"available"`
}

// Run represents one admitted execution; Finish and Fail are idempotent and
// mutually exclusive, and opt-out invalidates existing handles.
type Run struct {
	service    *Service
	generation uint64
	feature    Feature
	engine     Engine
	trigger    Trigger
	started    time.Time
	id         string
	once       *sync.Once
}

func (r Run) Finish(result Result) {
	if r.service == nil || !slices.Contains([]Result{Success, Failure, Cancelled, Suspended, Preempted}, result) {
		return
	}
	r.once.Do(func() { r.service.recordRun(r, result, "") })
}

// Fail classifies a local error without serializing its message or stack.
func (r Run) Fail(err error) {
	if r.service == nil {
		return
	}
	r.once.Do(func() { r.service.recordRun(r, Failure, classifyError(err)) })
}

// ValidClientError accepts only fixed browser failure classes.
func ValidClientError(code ErrorCode) bool {
	return slices.Contains([]ErrorCode{ErrorRender, ErrorWindow, ErrorRejection, ErrorWhiteScreen, ErrorStartup}, code)
}

func classifyError(err error) ErrorCode {
	var upstream *providers.APIError
	var network net.Error
	switch {
	case errors.Is(err, context.Canceled):
		return ErrorCancelled
	case errors.Is(err, context.DeadlineExceeded):
		return ErrorTimeout
	case errors.Is(err, fs.ErrPermission):
		return ErrorPermission
	case errors.Is(err, fs.ErrNotExist):
		return ErrorNotFound
	case errors.As(err, &upstream):
		switch {
		case upstream.StatusCode == 401 || upstream.StatusCode == 403:
			return ErrorAuthentication
		case upstream.StatusCode == 429:
			return ErrorRateLimit
		case upstream.StatusCode == 408 || upstream.StatusCode == 504:
			return ErrorTimeout
		case upstream.StatusCode >= 500:
			return ErrorProvider
		case upstream.StatusCode >= 400:
			return ErrorInvalidRequest
		}
	case errors.As(err, &network):
		if network.Timeout() {
			return ErrorTimeout
		}
		return ErrorNetwork
	}
	return ErrorUnknown
}

type event struct {
	APIKey     string    `json:"api_key"`
	Event      string    `json:"event"`
	DistinctID string    `json:"distinct_id"`
	Timestamp  time.Time `json:"timestamp"`
	Properties eventData `json:"properties"`
}

type eventData struct {
	AppVersion      string      `json:"app_version"`
	OS              string      `json:"os"`
	Source          string      `json:"source"`
	SchemaVersion   int         `json:"schema_version"`
	CohortDate      string      `json:"cohort_date,omitempty"`
	FirstSeenDate   string      `json:"first_seen_date,omitempty"`
	CohortOrigin    string      `json:"cohort_origin,omitempty"`
	FirstAppVersion string      `json:"first_app_version,omitempty"`
	Feature         Feature     `json:"feature_name,omitempty"`
	Operation       string      `json:"operation,omitempty"`
	Runtime         Engine      `json:"runtime,omitempty"`
	Trigger         Trigger     `json:"trigger,omitempty"`
	Outcome         Result      `json:"outcome,omitempty"`
	DurationMS      *int64      `json:"duration_ms,omitempty"`
	RunID           string      `json:"run_id,omitempty"`
	Action          Action      `json:"action,omitempty"`
	ErrorCode       ErrorCode   `json:"error_code,omitempty"`
	ErrorSource     ErrorSource `json:"error_source,omitempty"`
	StatusCode      int         `json:"status_code,omitempty"`
	SettingName     string      `json:"setting_name,omitempty"`
	SettingValue    string      `json:"value,omitempty"`
}
