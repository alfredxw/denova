// Package analytics owns optional, content-free product usage statistics.
// Callers supply closed categories, never creative content or raw diagnostics.
package analytics

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"denova/internal/localfs"
	"denova/internal/revisionfile"

	"github.com/alfredxw/denova/agent/model/providers"
	"github.com/google/uuid"
)

type (
	Feature     string
	Engine      string
	Trigger     string
	Result      string
	Action      string
	ErrorCode   string
	ErrorSource string
)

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

	Native      Engine = "native"
	Codex       Engine = "codex"
	Claude      Engine = "claude"
	Grok        Engine = "grok"
	Antigravity Engine = "antigravity"

	User      Trigger = "user"
	Scheduled Trigger = "automation"

	Success   Result = "success"
	Failure   Result = "failure"
	Cancelled Result = "cancelled"
	Suspended Result = "suspended"
	Preempted Result = "preempted"

	BookCreated     Action = "book_created"
	ContentExported Action = "content_exported"
	VersionRestored Action = "version_restored"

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

	Frontend ErrorSource = "frontend"
	Backend  ErrorSource = "backend"
	API      ErrorSource = "api"

	// Public capture-only ingestion credentials for PostHog; management keys must never go here.
	projectToken    = "phc_wUGQrsGajzL87CtoFEDvbSyc95NaES7Yw6B2bWY4ShNV"
	captureEndpoint = "https://us.i.posthog.com/i/v0/e"
)

var (
	validFeatures  = []Feature{Writing, Game, Chat, Image, Library, Versions, Automation, Projects, Resources}
	validEngines   = []Engine{Native, Codex, Claude, Grok, Antigravity}
	validResults   = []Result{Success, Failure, Cancelled, Suspended, Preempted}
	validAPIOps    = []string{"read", "create", "update", "delete", "other", "book_cover", "plugin_pages", "extension_catalog", "extension_development", "extension_runtimes", "game_instances", "game_preferences"}
	validAPICodes  = []ErrorCode{ErrorHTTP, ErrorLocalOnly, ErrorConflict, ErrorNotConfigured, ErrorAuthentication, ErrorPermission, ErrorNotFound, ErrorRateLimit, ErrorTimeout, ErrorInvalidRequest}
	actionFeatures = map[Action]Feature{BookCreated: Projects, ContentExported: Writing, VersionRestored: Versions}
	settingValues  = map[string][]string{"theme": {"dark", "light", "system"}, "language": {"zh-CN", "en-US", "auto"}}
	versionPattern = regexp.MustCompile(`^v?\d+\.\d+\.\d+(?:[-+][A-Za-z0-9.-]+)?$`)
)

func (f Feature) Valid() bool { return slices.Contains(validFeatures, f) }

// ValidClientError accepts only fixed browser failure classes.
func ValidClientError(code ErrorCode) bool {
	return slices.Contains([]ErrorCode{ErrorRender, ErrorWindow, ErrorRejection, ErrorWhiteScreen, ErrorStartup}, code)
}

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
	if r.service != nil && slices.Contains(validResults, result) {
		r.once.Do(func() { r.service.recordRun(r, result, "") })
	}
}

// Fail classifies a local error without serializing its message or stack.
func (r Run) Fail(err error) {
	if r.service != nil {
		r.once.Do(func() { r.service.recordRun(r, Failure, classifyError(err)) })
	}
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

// Options configures host analytics at application composition or in tests.
type Options struct {
	Version     string
	Development bool
	StatePath   string
	Endpoint    string
	Client      *http.Client
}

type queuedEvent struct {
	event      event
	generation uint64
}

type state struct {
	Format            int       `json:"format"`
	Enabled           bool      `json:"enabled"`
	NoticeSeen        bool      `json:"notice_seen"`
	CollectorNotice   string    `json:"collector_notice,omitempty"`
	ID                string    `json:"id,omitempty"`
	FirstActive       string    `json:"first_active,omitempty"`
	Day               string    `json:"day,omitempty"`
	Week              string    `json:"week,omitempty"`
	Month             string    `json:"month,omitempty"`
	Features          []Feature `json:"features,omitempty"`
	Retention         []int     `json:"retention,omitempty"`
	PostHogSeen       string    `json:"posthog_first_seen,omitempty"`
	CohortOrigin      string    `json:"cohort_origin,omitempty"`
	FirstVersion      string    `json:"first_app_version,omitempty"`
	ActivatedFeatures []Feature `json:"activated_features,omitempty"`
	CoreDay           string    `json:"core_day,omitempty"`
	CoreFeatures      []Feature `json:"core_features,omitempty"`
}

type Service struct {
	mu              sync.Mutex
	state           state
	path            string
	version         string
	available       bool
	closed          bool
	opened          bool
	generation      uint64
	sendContext     context.Context
	cancelSends     context.CancelFunc
	stop            context.Context
	cancelStop      context.CancelFunc
	queue           chan queuedEvent
	done            chan struct{}
	client          *http.Client
	endpoint        string
	releaseLease    func() error
	preferenceDirty bool
}

func Open(options Options) (*Service, error) {
	available := !options.Development && versionPattern.MatchString(options.Version)
	s := &Service{
		version: options.Version, available: available, path: options.StatePath,
		state: state{Format: 1, Enabled: true, NoticeSeen: !available},
		queue: make(chan queuedEvent, 128), done: make(chan struct{}),
		client:   cmp.Or(options.Client, &http.Client{Timeout: 5 * time.Second}),
		endpoint: cmp.Or(options.Endpoint, captureEndpoint),
	}
	if available {
		var err error
		if s.path == "" {
			dir, err := os.UserConfigDir()
			if err != nil {
				return nil, err
			}
			s.path = filepath.Join(dir, "Denova", "analytics.json")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		s.releaseLease, err = localfs.AcquireLease(ctx, s.path+".lock")
		cancel()
		if err != nil {
			return nil, fmt.Errorf("acquire host analytics lease: %w", err)
		}
		if s.state, err = loadState(s.path); err != nil {
			_ = s.releaseLease()
			return nil, fmt.Errorf("load analytics preferences: %w", err)
		}
		// Previously enabled installs must acknowledge the new collector before sending.
		if s.state.Enabled && s.state.CollectorNotice != "posthog" {
			s.state.NoticeSeen = false
		}
	}
	s.stop, s.cancelStop = context.WithCancel(context.Background())
	s.sendContext, s.cancelSends = context.WithCancel(s.stop)
	go s.work()
	return s, nil
}

func (s *Service) Preferences() Preferences {
	if s == nil {
		return Preferences{NoticeSeen: true}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return Preferences{Enabled: s.state.Enabled, NoticeSeen: s.state.NoticeSeen, Available: s.available && !s.closed}
}

// SetEnabled updates opt-in status, acknowledges the notice, and fences in-flight sends.
func (s *Service) SetEnabled(enabled bool) (Preferences, error) {
	if s == nil {
		return Preferences{NoticeSeen: true}, fmt.Errorf("analytics is unavailable")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return Preferences{}, fmt.Errorf("analytics is closed")
	}
	next := s.state
	if next.Enabled == enabled && next.NoticeSeen && !s.preferenceDirty {
		return Preferences{Enabled: enabled, NoticeSeen: true, Available: s.available}, nil
	}
	next.Enabled, next.NoticeSeen, next.CollectorNotice = enabled, true, "posthog"
	if enabled && next.ID == "" && s.available {
		next.ID = "app_" + uuid.NewString()
	}
	s.generation++
	s.cancelSends()
	s.sendContext, s.cancelSends = context.WithCancel(s.stop)
	for drained := false; !drained; {
		select {
		case <-s.queue:
		default:
			drained = true
		}
	}
	if s.available {
		if err := saveState(s.path, next); err != nil {
			s.state.Enabled, s.state.NoticeSeen, s.preferenceDirty = false, true, true
			return Preferences{NoticeSeen: true, Available: s.available}, err
		}
	}
	s.state, s.preferenceDirty = next, false
	slog.Info("analytics_preferences_updated", "enabled", enabled, "available", s.available)
	return Preferences{Enabled: enabled, NoticeSeen: true, Available: s.available}, nil
}

func (s *Service) Close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	if !s.closed {
		s.closed = true
		s.cancelSends()
		s.cancelStop()
	}
	s.mu.Unlock()
	select {
	case <-s.done:
	case <-time.After(time.Second):
		slog.Warn("analytics_close_timed_out")
	}
	if s.releaseLease != nil {
		if err := s.releaseLease(); err != nil {
			slog.Warn("analytics_lease_release_failed", "error", err)
		}
	}
}

func (s *Service) Opened() {
	s.whenCollecting(func(now time.Time) {
		if !s.opened && s.observeLocked(now) {
			s.opened = true
			s.enqueueLocked(s.newEvent("app_opened", eventData{}, now))
		}
	})
}

func (s *Service) Activity(feature Feature) {
	if feature.Valid() {
		s.whenCollecting(func(now time.Time) { s.trackUseLocked(feature, eventData{Operation: "read", Trigger: User}, now) })
	}
}

func (s *Service) ContentEdited() {
	s.whenCollecting(func(now time.Time) {
		if s.trackUseLocked(Writing, eventData{Operation: "edit", Trigger: User}, now) {
			s.valueLocked(Writing, now)
		}
	})
}

func (s *Service) BeginRun(feature Feature, engine Engine, trigger Trigger) Run {
	if s == nil || !feature.Valid() || !slices.Contains(validEngines, engine) || (trigger != User && trigger != Scheduled) {
		return Run{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.collectingLocked() {
		return Run{}
	}
	now := time.Now().UTC()
	r := Run{service: s, generation: s.generation, feature: feature, engine: engine, trigger: trigger, started: now, id: uuid.NewString(), once: &sync.Once{}}
	data := eventData{Feature: feature, Operation: "run", Runtime: engine, Trigger: trigger, RunID: r.id}
	if trigger == User {
		if !s.trackUseLocked(feature, data, now) {
			return Run{}
		}
	} else {
		s.enqueueLocked(s.newEvent("feature_used", data, now))
	}
	return r
}

func (s *Service) ActionCompleted(action Action) {
	if feature, ok := actionFeatures[action]; ok {
		s.whenCollecting(func(now time.Time) {
			if s.trackUseLocked(feature, eventData{Operation: string(action), Trigger: User}, now) {
				s.enqueueLocked(s.newEvent("action_completed", eventData{Feature: feature, Action: action}, now))
			}
		})
	}
}

func (s *Service) SettingChanged(name, value string) {
	if slices.Contains(settingValues[name], value) {
		s.whenCollecting(func(now time.Time) {
			s.enqueueLocked(s.newEvent("settings_changed", eventData{SettingName: name, SettingValue: value}, now))
		})
	}
}

func (s *Service) ClientError(code ErrorCode) {
	if ValidClientError(code) {
		s.recordError(Frontend, code, "", "", 0)
	}
}

func (s *Service) APIError(feature Feature, operation string, code ErrorCode, status int) {
	if status >= 400 && status <= 599 && (feature == "" || feature.Valid()) &&
		slices.Contains(validAPIOps, operation) && slices.Contains(validAPICodes, code) {
		s.recordError(API, code, feature, operation, status)
	}
}

func (s *Service) RecoveredPanic() { s.recordError(Backend, ErrorPanic, "", "", 0) }

func (s *Service) recordError(source ErrorSource, code ErrorCode, feature Feature, operation string, status int) {
	s.whenCollecting(func(now time.Time) {
		s.enqueueLocked(s.newEvent("app_error", eventData{Feature: feature, Operation: operation, ErrorSource: source, ErrorCode: code, StatusCode: status}, now))
	})
}

func (s *Service) whenCollecting(fn func(now time.Time)) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.collectingLocked() {
		fn(time.Now().UTC())
	}
}

func (s *Service) collectingLocked() bool {
	return s.available && !s.closed && s.state.Enabled && s.state.NoticeSeen && s.state.ID != ""
}

func (s *Service) persistLocked(next state) bool {
	if err := saveState(s.path, next); err != nil {
		slog.Warn("analytics_state_save_failed", "error", err)
		return false
	}
	s.state = next
	return true
}

func (s *Service) observeLocked(now time.Time) bool {
	if s.state.PostHogSeen != "" {
		return true
	}
	next := s.state
	next.PostHogSeen, next.CohortOrigin, next.FirstVersion = now.Format("2006-01-02"), "new_instance", s.version
	if next.FirstActive != "" {
		next.CohortOrigin, next.FirstVersion = "migrated", "unknown"
	}
	next.Day, next.Features = "", nil
	if !s.persistLocked(next) {
		return false
	}
	s.enqueueLocked(s.newEvent("app_first_seen", eventData{}, now))
	return true
}

func (s *Service) trackUseLocked(feature Feature, data eventData, now time.Time) bool {
	if !s.observeLocked(now) {
		return false
	}
	next, day := s.state, now.Format("2006-01-02")
	first, newDay := next.FirstActive == "", next.Day != day
	if first {
		next.FirstActive = day
	}
	if newDay {
		next.Day, next.Features = day, nil
	}
	newFeature := !slices.Contains(next.Features, feature)
	if newFeature {
		next.Features = append(slices.Clone(next.Features), feature)
	}
	if (first || newDay || newFeature) && !s.persistLocked(next) {
		return false
	}
	if first {
		s.enqueueLocked(s.newEvent("app_first_active", eventData{}, now))
	}
	if newDay {
		s.enqueueLocked(s.newEvent("app_active_day", eventData{}, now))
	}
	if newFeature {
		s.enqueueLocked(s.newEvent("feature_active", eventData{Feature: feature}, now))
	}
	data.Feature = feature
	s.enqueueLocked(s.newEvent("feature_used", data, now))
	return true
}

func (s *Service) valueLocked(feature Feature, now time.Time) {
	next, day := s.state, now.Format("2006-01-02")
	if next.CoreDay != day {
		next.CoreDay, next.CoreFeatures = day, nil
	}
	first, newDay := !slices.Contains(next.ActivatedFeatures, feature), !slices.Contains(next.CoreFeatures, feature)
	if !first && !newDay {
		return
	}
	if first {
		next.ActivatedFeatures = append(slices.Clone(next.ActivatedFeatures), feature)
	}
	if newDay {
		next.CoreFeatures = append(slices.Clone(next.CoreFeatures), feature)
	}
	if !s.persistLocked(next) {
		return
	}
	if first {
		s.enqueueLocked(s.newEvent("app_activated", eventData{Feature: feature}, now))
	}
	if newDay {
		s.enqueueLocked(s.newEvent("core_active_day", eventData{Feature: feature}, now))
	}
}

func (s *Service) recordRun(r Run, result Result, code ErrorCode) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.collectingLocked() || r.generation != s.generation {
		return
	}
	now := time.Now().UTC()
	data := eventData{Feature: r.feature, Operation: "run", Runtime: r.engine, Trigger: r.trigger, Outcome: result, DurationMS: new(now.Sub(r.started).Milliseconds()), RunID: r.id}
	name := "feature_ended"
	switch result {
	case Success:
		name = "feature_completed"
	case Failure:
		name, data.ErrorCode = "feature_failed", cmp.Or(code, ErrorUnknown)
	case Cancelled, Suspended, Preempted:
	}
	s.enqueueLocked(s.newEvent(name, data, now))
	if result == Success && r.trigger == User {
		s.valueLocked(r.feature, now)
	}
}

func (s *Service) newEvent(name string, data eventData, now time.Time) event {
	data.AppVersion, data.OS, data.Source, data.SchemaVersion = s.version, runtime.GOOS, "app", 2
	data.CohortDate, data.FirstSeenDate = s.state.FirstActive, s.state.PostHogSeen
	data.CohortOrigin, data.FirstAppVersion = s.state.CohortOrigin, s.state.FirstVersion
	return event{APIKey: projectToken, Event: name, DistinctID: s.state.ID, Timestamp: now, Properties: data}
}

func (s *Service) enqueueLocked(e event) {
	select {
	case s.queue <- queuedEvent{event: e, generation: s.generation}:
	default:
		slog.Warn("analytics_queue_full", "event", e.Event)
	}
}

func (s *Service) work() {
	defer close(s.done)
	defer func() {
		if recovered := recover(); recovered != nil {
			s.mu.Lock()
			s.available = false
			s.cancelSends()
			s.mu.Unlock()
			slog.Error("analytics_worker_panicked", "panic", recovered)
		}
	}()
	for {
		select {
		case <-s.stop.Done():
			return
		case item := <-s.queue:
			s.send(item)
		}
	}
}

func (s *Service) send(item queuedEvent) {
	s.mu.Lock()
	if !s.collectingLocked() || item.generation != s.generation {
		s.mu.Unlock()
		return
	}
	ctx, cancel := context.WithTimeout(s.sendContext, 5*time.Second)
	s.mu.Unlock()
	defer cancel()
	data, err := json.Marshal(item.event)
	if err != nil {
		slog.Error("analytics_encode_failed", "event", item.event.Event)
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.endpoint, bytes.NewReader(data))
	if err != nil {
		slog.Warn("analytics_request_failed", "event", item.event.Event)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Denova/"+s.version)
	response, err := s.client.Do(req)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("analytics_delivery_failed", "event", item.event.Event)
		}
		return
	}
	defer response.Body.Close()
	var receipt struct {
		Status       json.RawMessage `json:"status"`
		QuotaLimited []string        `json:"quota_limited"`
	}
	decodeErr := json.NewDecoder(io.LimitReader(response.Body, 4096)).Decode(&receipt)
	accepted := string(receipt.Status) == `1` || string(receipt.Status) == `"Ok"`
	if response.StatusCode < 200 || response.StatusCode >= 300 || decodeErr != nil || !accepted || len(receipt.QuotaLimited) != 0 {
		slog.Warn("analytics_delivery_rejected", "event", item.event.Event, "status", response.StatusCode)
	}
}

func loadState(path string) (state, error) {
	st := state{Format: 1, Enabled: true}
	snap, err := revisionfile.Read(context.Background(), path)
	if err != nil || !snap.Exists {
		return st, err
	}
	if len(snap.Content) > 64*1024 {
		return state{}, fmt.Errorf("analytics state exceeds 64 KiB")
	}
	if err := json.Unmarshal(snap.Content, &st); err != nil {
		return state{}, err
	}
	if st.Format != 1 || (st.CollectorNotice != "" && st.CollectorNotice != "posthog") ||
		(st.CohortOrigin != "" && st.CohortOrigin != "new_instance" && st.CohortOrigin != "migrated") ||
		(st.FirstVersion != "" && st.FirstVersion != "unknown" && !versionPattern.MatchString(st.FirstVersion)) ||
		len(st.Features) > 9 || len(st.Retention) > 3 || len(st.ActivatedFeatures) > 9 || len(st.CoreFeatures) > 9 {
		return state{}, fmt.Errorf("invalid analytics state")
	}
	if st.ID != "" {
		if raw, ok := strings.CutPrefix(st.ID, "app_"); !ok || uuid.Validate(raw) != nil {
			return state{}, fmt.Errorf("invalid analytics identity")
		}
	}
	for _, date := range []string{st.FirstActive, st.Day, st.PostHogSeen, st.CoreDay} {
		if date != "" {
			if _, err := time.Parse("2006-01-02", date); err != nil {
				return state{}, fmt.Errorf("invalid analytics date")
			}
		}
	}
	for _, list := range [][]Feature{st.Features, st.ActivatedFeatures, st.CoreFeatures} {
		if slices.ContainsFunc(list, func(f Feature) bool { return !f.Valid() }) {
			return state{}, fmt.Errorf("invalid analytics feature")
		}
	}
	if slices.ContainsFunc(st.Retention, func(day int) bool { return !slices.Contains([]int{1, 7, 30}, day) }) {
		return state{}, fmt.Errorf("invalid analytics retention milestone")
	}
	return st, nil
}

func saveState(path string, value state) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = revisionfile.Mutate(context.Background(), path,
		revisionfile.Options{FileMode: 0o600, DirectoryMode: 0o700},
		func(revisionfile.Snapshot) ([]byte, error) { return data, nil })
	return err
}
