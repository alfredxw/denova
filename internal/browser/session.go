// Package browser provides the isolated, stateful page-session boundary behind
// Denova's model-visible browser tool. Session owns named tabs; Driver and Page
// keep the browser engine replaceable for tests and future runtimes.
package browser

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"denova/internal/publicnet"
)

var ErrUnavailable = errors.New("browser runtime is unavailable")

const (
	CommandObserve    = "observe"
	CommandGoto       = "goto"
	CommandWait       = "wait"
	CommandClick      = "click"
	CommandFill       = "fill"
	CommandType       = "type"
	CommandPress      = "press"
	CommandSelect     = "select"
	CommandEvaluate   = "evaluate"
	CommandScreenshot = "screenshot"

	defaultMaxTabs          = 8
	absoluteMaxTabs         = 16
	maxTabNameRunes         = 64
	maxBrowserURLRunes      = 4096
	maxSelectorRunes        = 2048
	maxInputRunes           = 64 * 1024
	maxWaitTextRunes        = 4096
	maxExpressionRunes      = 64 * 1024
	maxEvaluateResultBytes  = 1024 * 1024
	maxScreenshotBytes      = 16 * 1024 * 1024
	maxObservationTextRunes = 128 * 1024
	maxObservedElements     = 256
	maxElementNameRunes     = 512
)

// Driver creates pages in one isolated browser context. Available must not
// launch a browser or download a runtime.
type Driver interface {
	Available(context.Context) error
	NewPage(context.Context) (Page, error)
	Close(context.Context) error
}

// Page is the smallest engine seam needed by the browser contract.
// Implementations must bind every operation to the supplied Context.
type Page interface {
	Navigate(context.Context, string) error
	Observe(context.Context) (Observation, error)
	Wait(context.Context, WaitCondition) error
	Click(context.Context, string) error
	Fill(context.Context, string, string) error
	Type(context.Context, string, string) error
	Press(context.Context, string, string) error
	Select(context.Context, string, []string) error
	Evaluate(context.Context, string) (json.RawMessage, error)
	Screenshot(context.Context, bool) ([]byte, error)
	Close(context.Context) error
}

// Controller is the application-facing browser session seam used by tools.
type Controller interface {
	Open(context.Context, OpenRequest) (Result, error)
	Run(context.Context, RunRequest) (Result, error)
	Close(context.Context, CloseRequest) (Result, error)
}

type OpenRequest struct {
	Tab string
	URL string
}

type RunRequest struct {
	Tab            string
	Command        string
	URL            string
	Selector       string
	Text           string
	Key            string
	Values         []string
	Expression     string
	FullPage       bool
	TimeoutSeconds int // Applies only to wait; zero preserves caller Context lifetime.
}

type WaitCondition struct {
	Selector string
	Text     string
}

type CloseRequest struct {
	Tab string
	All bool
}

type ElementSummary struct {
	Ref      string `json:"ref"`
	Role     string `json:"role"`
	Name     string `json:"name,omitempty"`
	Selector string `json:"selector"`
}

type Observation struct {
	URL       string           `json:"url"`
	Title     string           `json:"title,omitempty"`
	Text      string           `json:"text,omitempty"`
	Elements  []ElementSummary `json:"elements,omitempty"`
	Truncated bool             `json:"truncated,omitempty"`
}

type ScreenshotArtifact struct {
	Path     string `json:"path"`
	MIMEType string `json:"mime_type"`
	Bytes    int    `json:"bytes"`
	SHA256   string `json:"sha256"`
}

type ExternalReceipt struct {
	Schema    string `json:"schema"`
	Boundary  string `json:"boundary"`
	Operation string `json:"operation"`
	Target    string `json:"target,omitempty"`
	Status    string `json:"status"`
}

type Result struct {
	Schema      string              `json:"schema"`
	Status      string              `json:"status"`
	Action      string              `json:"action"`
	Tab         string              `json:"tab,omitempty"`
	Command     string              `json:"command,omitempty"`
	Tabs        []string            `json:"tabs,omitempty"`
	Observation *Observation        `json:"observation,omitempty"`
	Value       json.RawMessage     `json:"value,omitempty"`
	Screenshot  *ScreenshotArtifact `json:"screenshot,omitempty"`
	Receipt     ExternalReceipt     `json:"receipt"`
}

type Options struct {
	MaxTabs      int
	ArtifactRoot string
	ValidateURL  func(context.Context, string) (string, error)
}

// ValidatePublicURL rejects credentials, non-HTTP schemes, and destinations
// that currently resolve outside the public Internet. RodDriver repeats this
// policy at dial time for every top-level and subresource request.
func ValidatePublicURL(ctx context.Context, raw string) (string, error) {
	ctx = nonNilContext(ctx)
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("browser URL is required")
	}
	if utf8.RuneCountInString(raw) > maxBrowserURLRunes {
		return "", fmt.Errorf("browser URL exceeds %d characters", maxBrowserURLRunes)
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("parse browser URL: %w", err)
	}
	parsed.Scheme = strings.ToLower(parsed.Scheme)
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return "", errors.New("browser URL must use http or https")
	}
	if parsed.Hostname() == "" {
		return "", errors.New("browser URL must include a host")
	}
	if parsed.User != nil {
		return "", errors.New("browser URL must not include user credentials")
	}
	if err := publicnet.ValidateHost(ctx, parsed.Hostname()); err != nil {
		return "", fmt.Errorf("validate browser destination: %w", err)
	}
	return parsed.String(), nil
}

func newPublicHTTPClient() *http.Client { return publicnet.NewHTTPClient() }

type tabState struct {
	page      Page
	artifacts []string
}

// Session serializes operations over named tabs.
type Session struct {
	mu            sync.Mutex
	driver        Driver
	tabs          map[string]*tabState
	maxTabs       int
	artifactRoot  string
	artifactOwned bool
	validateURL   func(context.Context, string) (string, error)
	shutdown      bool
	shutdownErr   error
}

// NewSession validates the driver with setupCtx without retaining it as a
// cleanup owner; the caller must invoke Shutdown and observe its result.
func NewSession(setupCtx context.Context, driver Driver, options Options) (*Session, error) {
	if driver == nil {
		return nil, errors.New("browser driver is required")
	}
	if err := driver.Available(nonNilContext(setupCtx)); err != nil {
		return nil, err
	}
	maxTabs := options.MaxTabs
	if maxTabs <= 0 {
		maxTabs = defaultMaxTabs
	}
	if maxTabs > absoluteMaxTabs {
		return nil, fmt.Errorf("browser tab limit exceeds %d", absoluteMaxTabs)
	}
	validateURL := options.ValidateURL
	if validateURL == nil {
		validateURL = ValidatePublicURL
	}
	return &Session{
		driver: driver, tabs: make(map[string]*tabState), maxTabs: maxTabs,
		artifactRoot: strings.TrimSpace(options.ArtifactRoot), validateURL: validateURL,
	}, nil
}

func (s *Session) Open(ctx context.Context, req OpenRequest) (Result, error) {
	if err := contextError(ctx); err != nil {
		return Result{}, err
	}
	tab, err := normalizeTabName(req.Tab)
	if err != nil {
		return Result{}, err
	}
	urlValue := strings.TrimSpace(req.URL)
	if urlValue != "" {
		if urlValue, err = s.validateURL(ctx, urlValue); err != nil {
			return Result{}, err
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureOpen(); err != nil {
		return Result{}, err
	}
	state := s.tabs[tab]
	created := state == nil
	if created {
		if len(s.tabs) >= s.maxTabs {
			return Result{}, fmt.Errorf("browser session may keep at most %d named tabs", s.maxTabs)
		}
		page, err := s.driver.NewPage(ctx)
		if err != nil {
			return Result{}, fmt.Errorf("create browser tab %q: %w", tab, err)
		}
		state = &tabState{page: page}
	}
	if urlValue != "" {
		if err := state.page.Navigate(ctx, urlValue); err != nil {
			if created {
				_ = state.page.Close(context.Background())
			}
			return Result{}, fmt.Errorf("navigate browser tab %q: %w", tab, err)
		}
	}
	if created {
		s.tabs[tab] = state
	}
	obs, err := s.observe(ctx, state)
	if err != nil {
		obsErr := fmt.Errorf("observe browser tab %q: %w", tab, err)
		if created {
			delete(s.tabs, tab)
			if closeErr := state.page.Close(context.Background()); closeErr != nil {
				obsErr = errors.Join(obsErr, fmt.Errorf("close failed browser tab %q: %w", tab, closeErr))
			}
		}
		return Result{}, obsErr
	}
	return s.result("open", tab, "", &obs, nil, nil), nil
}

func (s *Session) Run(ctx context.Context, req RunRequest) (Result, error) {
	if err := contextError(ctx); err != nil {
		return Result{}, err
	}
	tab, err := normalizeTabName(req.Tab)
	if err != nil {
		return Result{}, err
	}
	cmd := strings.ToLower(strings.TrimSpace(req.Command))
	if req.TimeoutSeconds != 0 && cmd != CommandWait {
		return Result{}, errors.New("browser timeout_seconds is supported only by wait")
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureOpen(); err != nil {
		return Result{}, err
	}
	state := s.tabs[tab]
	if state == nil {
		return Result{}, fmt.Errorf("browser tab %q is not open", tab)
	}

	var value json.RawMessage
	var artifact *ScreenshotArtifact
	switch cmd {
	case CommandObserve:
	case CommandGoto:
		target, err := s.validateURL(ctx, req.URL)
		if err != nil {
			return Result{}, err
		}
		if err := state.page.Navigate(ctx, target); err != nil {
			return Result{}, fmt.Errorf("navigate browser tab %q: %w", tab, err)
		}
	case CommandWait:
		sel, err := boundedOptional("selector", req.Selector, maxSelectorRunes)
		if err != nil {
			return Result{}, err
		}
		text, err := boundedOptional("wait text", req.Text, maxWaitTextRunes)
		if err != nil {
			return Result{}, err
		}
		if sel == "" && text == "" {
			return Result{}, errors.New("browser wait requires selector or text")
		}
		if req.TimeoutSeconds < 0 {
			return Result{}, errors.New("browser wait timeout_seconds cannot be negative")
		}
		if int64(req.TimeoutSeconds) > math.MaxInt64/int64(time.Second) {
			return Result{}, errors.New("browser wait timeout_seconds is too large")
		}
		waitCtx, cancel := nonNilContext(ctx), func() {}
		if req.TimeoutSeconds > 0 {
			waitCtx, cancel = context.WithTimeout(waitCtx, time.Duration(req.TimeoutSeconds)*time.Second)
		}
		waitErr := state.page.Wait(waitCtx, WaitCondition{Selector: sel, Text: text})
		cancel()
		if waitErr != nil {
			return Result{}, fmt.Errorf("wait in browser tab %q: %w", tab, waitErr)
		}
	case CommandClick:
		sel, err := boundedRequired("selector", req.Selector, maxSelectorRunes)
		if err != nil {
			return Result{}, err
		}
		if err := state.page.Click(ctx, sel); err != nil {
			return Result{}, fmt.Errorf("click %q in browser tab %q: %w", sel, tab, err)
		}
	case CommandFill, CommandType:
		sel, err := boundedRequired("selector", req.Selector, maxSelectorRunes)
		if err != nil {
			return Result{}, err
		}
		if utf8.RuneCountInString(req.Text) > maxInputRunes {
			return Result{}, fmt.Errorf("browser text exceeds %d characters", maxInputRunes)
		}
		if cmd == CommandFill {
			err = state.page.Fill(ctx, sel, req.Text)
		} else {
			err = state.page.Type(ctx, sel, req.Text)
		}
		if err != nil {
			return Result{}, fmt.Errorf("%s %q in browser tab %q: %w", cmd, sel, tab, err)
		}
	case CommandPress:
		key, err := boundedRequired("key", req.Key, 64)
		if err != nil {
			return Result{}, err
		}
		sel, err := boundedOptional("selector", req.Selector, maxSelectorRunes)
		if err != nil {
			return Result{}, err
		}
		if err := state.page.Press(ctx, sel, key); err != nil {
			return Result{}, fmt.Errorf("press %q in browser tab %q: %w", key, tab, err)
		}
	case CommandSelect:
		sel, err := boundedRequired("selector", req.Selector, maxSelectorRunes)
		if err != nil {
			return Result{}, err
		}
		values, err := normalizeSelectValues(req.Values)
		if err != nil {
			return Result{}, err
		}
		if err := state.page.Select(ctx, sel, values); err != nil {
			return Result{}, fmt.Errorf("select values in browser tab %q: %w", tab, err)
		}
	case CommandEvaluate:
		expr, err := boundedRequired("expression", req.Expression, maxExpressionRunes)
		if err != nil {
			return Result{}, err
		}
		if value, err = state.page.Evaluate(ctx, expr); err != nil {
			return Result{}, fmt.Errorf("evaluate in browser tab %q: %w", tab, err)
		}
		if !json.Valid(value) {
			return Result{}, errors.New("browser evaluation returned invalid JSON")
		}
		if len(value) > maxEvaluateResultBytes {
			return Result{}, fmt.Errorf("browser evaluation result exceeds %d bytes", maxEvaluateResultBytes)
		}
	case CommandScreenshot:
		img, err := state.page.Screenshot(ctx, req.FullPage)
		if err != nil {
			return Result{}, fmt.Errorf("screenshot browser tab %q: %w", tab, err)
		}
		if artifact, err = s.writeScreenshot(tab, img); err != nil {
			return Result{}, err
		}
		state.artifacts = append(state.artifacts, artifact.Path)
	default:
		return Result{}, fmt.Errorf("unsupported browser command %q", cmd)
	}

	obs, err := s.observe(ctx, state)
	if err != nil {
		return Result{}, fmt.Errorf("observe browser tab %q after %s: %w", tab, cmd, err)
	}
	return s.result("run", tab, cmd, &obs, value, artifact), nil
}

func (s *Session) Close(ctx context.Context, req CloseRequest) (Result, error) {
	if err := contextError(ctx); err != nil {
		return Result{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureOpen(); err != nil {
		return Result{}, err
	}
	if req.All {
		if strings.TrimSpace(req.Tab) != "" {
			return Result{}, errors.New("browser close accepts tab or all=true, not both")
		}
		if err := s.closeTabs(ctx); err != nil {
			return Result{}, err
		}
		return s.result("close", "", "", nil, nil, nil), nil
	}
	tab, err := normalizeTabName(req.Tab)
	if err != nil {
		return Result{}, errors.New("browser close requires tab or all=true")
	}
	state := s.tabs[tab]
	if state == nil {
		return Result{}, fmt.Errorf("browser tab %q is not open", tab)
	}
	if err := s.closeTab(ctx, tab, state); err != nil {
		return Result{}, err
	}
	return s.result("close", tab, "", nil, nil, nil), nil
}

// Shutdown closes every page, removes generated artifacts, and releases the
// isolated browser process. Idempotent; ownership belongs to the Session creator.
func (s *Session) Shutdown(ctx context.Context) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.shutdown {
		return s.shutdownErr
	}
	s.shutdown = true
	var artifactErr error
	if s.artifactOwned && s.artifactRoot != "" {
		artifactErr = os.RemoveAll(s.artifactRoot)
	}
	s.shutdownErr = errors.Join(s.closeTabs(ctx), s.driver.Close(ctx), artifactErr)
	return s.shutdownErr
}

func (s *Session) ensureOpen() error {
	if s == nil || s.driver == nil {
		return errors.New("browser session is not configured")
	}
	if s.shutdown {
		return errors.New("browser session is closed")
	}
	return nil
}

func (s *Session) observe(ctx context.Context, state *tabState) (Observation, error) {
	if state == nil || state.page == nil {
		return Observation{}, errors.New("browser page is not configured")
	}
	obs, err := state.page.Observe(ctx)
	if err != nil {
		return Observation{}, err
	}
	if current := strings.TrimSpace(obs.URL); current != "" && current != "about:blank" {
		normalized, err := s.validateURL(ctx, current)
		if err != nil {
			return Observation{}, fmt.Errorf("browser page left the admitted HTTP(S) boundary: %w", err)
		}
		obs.URL = normalized
	}
	return boundedObservation(obs), nil
}

func (s *Session) result(action, tab, command string, obs *Observation, value json.RawMessage, artifact *ScreenshotArtifact) Result {
	tabs := make([]string, 0, len(s.tabs))
	for name := range s.tabs {
		tabs = append(tabs, name)
	}
	sort.Strings(tabs)
	target := tab
	if artifact != nil && strings.TrimSpace(artifact.Path) != "" {
		target = artifact.Path
	} else if obs != nil && strings.TrimSpace(obs.URL) != "" {
		target = obs.URL
	}
	op := strings.TrimSpace(command)
	if op == "" {
		op = strings.TrimSpace(action)
	}
	return Result{
		Schema: "browser.result.v1", Status: "completed", Action: action,
		Tab: tab, Command: command, Tabs: tabs, Observation: obs, Value: value, Screenshot: artifact,
		Receipt: ExternalReceipt{
			Schema: "external_effect.receipt.v1", Boundary: "browser",
			Operation: op, Target: target, Status: "completed",
		},
	}
}

func (s *Session) closeTabs(ctx context.Context) error {
	names := make([]string, 0, len(s.tabs))
	for name := range s.tabs {
		names = append(names, name)
	}
	sort.Strings(names)
	var errs []error
	for _, name := range names {
		if err := s.closeTab(ctx, name, s.tabs[name]); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (s *Session) closeTab(ctx context.Context, name string, state *tabState) error {
	delete(s.tabs, name)
	if state == nil {
		return nil
	}
	var errs []error
	if state.page != nil {
		if err := state.page.Close(ctx); err != nil {
			errs = append(errs, fmt.Errorf("close browser tab %q: %w", name, err))
		}
	}
	for _, artifact := range state.artifacts {
		if err := os.Remove(artifact); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, fmt.Errorf("remove browser artifact: %w", err))
		}
	}
	return errors.Join(errs...)
}

func (s *Session) writeScreenshot(tab string, content []byte) (*ScreenshotArtifact, error) {
	if len(content) == 0 {
		return nil, errors.New("browser returned an empty screenshot")
	}
	if len(content) > maxScreenshotBytes {
		return nil, fmt.Errorf("browser screenshot exceeds %d bytes", maxScreenshotBytes)
	}
	if s.artifactRoot == "" {
		created, err := os.MkdirTemp("", "denova-browser-artifacts-")
		if err != nil {
			return nil, fmt.Errorf("create browser artifact directory: %w", err)
		}
		s.artifactRoot, s.artifactOwned = created, true
	} else if err := os.MkdirAll(s.artifactRoot, 0o700); err != nil {
		return nil, fmt.Errorf("create browser artifact directory: %w", err)
	}
	file, err := os.CreateTemp(s.artifactRoot, tab+"-*.png")
	if err != nil {
		return nil, fmt.Errorf("create browser screenshot: %w", err)
	}
	path := file.Name()
	cleanup := func(msg string, err error) (*ScreenshotArtifact, error) {
		_ = file.Close()
		_ = os.Remove(path)
		return nil, fmt.Errorf("%s: %w", msg, err)
	}
	if err := file.Chmod(0o600); err != nil {
		return cleanup("protect browser screenshot", err)
	}
	if _, err := file.Write(content); err != nil {
		return cleanup("write browser screenshot", err)
	}
	if err := file.Close(); err != nil {
		return cleanup("close browser screenshot", err)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return cleanup("resolve browser screenshot path", err)
	}
	digest := sha256.Sum256(content)
	return &ScreenshotArtifact{
		Path: abs, MIMEType: "image/png", Bytes: len(content), SHA256: hex.EncodeToString(digest[:]),
	}, nil
}

func normalizeTabName(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", errors.New("browser tab name is required")
	}
	if utf8.RuneCountInString(value) > maxTabNameRunes {
		return "", fmt.Errorf("browser tab name exceeds %d characters", maxTabNameRunes)
	}
	for _, r := range value {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '-' && r != '_' && r != '.' {
			return "", errors.New("browser tab name may contain only letters, numbers, '-', '_', and '.'")
		}
	}
	return value, nil
}

func boundedOptional(field, value string, maximum int) (string, error) {
	value = strings.TrimSpace(value)
	if utf8.RuneCountInString(value) > maximum {
		return "", fmt.Errorf("browser %s exceeds %d characters", field, maximum)
	}
	return value, nil
}

func boundedRequired(field, value string, maximum int) (string, error) {
	value, err := boundedOptional(field, value, maximum)
	if err != nil {
		return "", err
	}
	if value == "" {
		return "", fmt.Errorf("browser %s is required", field)
	}
	return value, nil
}

func normalizeSelectValues(values []string) ([]string, error) {
	if len(values) == 0 {
		return nil, errors.New("browser select requires at least one value")
	}
	out, seen := make([]string, 0, len(values)), make(map[string]struct{}, len(values))
	for _, raw := range values {
		v := strings.TrimSpace(raw)
		if v == "" {
			return nil, errors.New("browser select values must not be empty")
		}
		if utf8.RuneCountInString(v) > 4096 {
			return nil, errors.New("browser select value exceeds 4096 characters")
		}
		if _, dup := seen[v]; !dup {
			seen[v] = struct{}{}
			out = append(out, v)
		}
	}
	return out, nil
}

func boundedObservation(obs Observation) Observation {
	obs.URL, obs.Truncated = truncateRunes(obs.URL, 4096, obs.Truncated)
	obs.Title, obs.Truncated = truncateRunes(obs.Title, 1000, obs.Truncated)
	obs.Text, obs.Truncated = truncateRunes(obs.Text, maxObservationTextRunes, obs.Truncated)
	if len(obs.Elements) > maxObservedElements {
		obs.Elements, obs.Truncated = obs.Elements[:maxObservedElements], true
	}
	for i := range obs.Elements {
		el := &obs.Elements[i]
		el.Ref, obs.Truncated = truncateRunes(el.Ref, 64, obs.Truncated)
		el.Role, obs.Truncated = truncateRunes(el.Role, 128, obs.Truncated)
		el.Name, obs.Truncated = truncateRunes(el.Name, maxElementNameRunes, obs.Truncated)
		el.Selector, obs.Truncated = truncateRunes(el.Selector, maxSelectorRunes, obs.Truncated)
	}
	return obs
}

func truncateRunes(value string, maximum int, already bool) (string, bool) {
	runes := []rune(strings.TrimSpace(value))
	if len(runes) <= maximum {
		return string(runes), already
	}
	return string(runes[:maximum]), true
}

func contextError(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	return ctx.Err()
}
