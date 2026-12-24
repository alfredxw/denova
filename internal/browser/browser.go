// Package browser provides the isolated, stateful page-session boundary behind
// Denova's model-visible browser tool and web-fetch Rod fallback.
package browser

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/input"
	"github.com/go-rod/rod/lib/launcher"
	"github.com/go-rod/rod/lib/proto"

	"denova/internal/publicnet"
)

var ErrUnavailable = errors.New("browser runtime is unavailable")

const (
	rodMaxRequestBytes      = 1024 * 1024
	rodMaxResponseBytes     = 16 * 1024 * 1024
	defaultMaxTabs          = 8
	absoluteMaxTabs         = 16
	maxSelectorRunes        = 2048
	maxInputRunes           = 64 * 1024
	maxEvaluateResultBytes  = 1024 * 1024
	maxScreenshotBytes      = 16 * 1024 * 1024
	maxObservationTextRunes = 128 * 1024
	maxObservedElements     = 256
)

// RequestPolicy controls network admission for hijacked Rod page requests.
type RequestPolicy struct {
	Client                      *http.Client
	BlockImages, AllowMutations bool
	MaxRequestBytes             int
	MaxResponseBytes            int64
	LogPrefix                   string
	OnNavigation                func(statusCode int, reqURL *url.URL)
}

// Controller is the application-facing browser session seam used by tools.
type Controller interface {
	Open(context.Context, OpenRequest) (Result, error)
	Run(context.Context, RunRequest) (Result, error)
	Close(context.Context, CloseRequest) (Result, error)
}

type OpenRequest struct{ Tab, URL string }

type RunRequest struct {
	Tab, Command, URL, Selector, Text, Key, Expression string
	Values                                             []string
	FullPage                                           bool
	TimeoutSeconds                                     int // Applies only to wait; zero preserves caller Context lifetime.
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

// NewPublicNoRedirectClient returns a public-network HTTP client that leaves
// redirect hops to Chromium so every hop crosses the public-address boundary.
func NewPublicNoRedirectClient() *http.Client {
	c := publicnet.NewHTTPClient()
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return c
}

// SafeURL strips query, fragment, and credentials for log output.
func SafeURL(u *url.URL) string {
	if u == nil {
		return ""
	}
	return (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path}).String()
}

// ReadBoundedBody reads at most maximum bytes from response.Body.
func ReadBoundedBody(resp *http.Response, maximum int64, label string) ([]byte, error) {
	if resp.ContentLength > maximum {
		return nil, fmt.Errorf("%s exceeds %d-byte safety limit", label, maximum)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maximum+1))
	if err == nil && int64(len(data)) > maximum {
		return nil, fmt.Errorf("%s exceeds %d-byte safety limit", label, maximum)
	}
	return data, err
}

// ValidatePublicURL rejects credentials, non-HTTP schemes, and destinations
// that currently resolve outside the public Internet.
func ValidatePublicURL(ctx context.Context, raw string) (string, error) {
	raw, err := boundedText("URL", raw, 4096, true)
	if err != nil {
		return "", err
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("parse browser URL: %w", err)
	}
	parsed.Scheme = strings.ToLower(parsed.Scheme)
	if (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" || parsed.User != nil {
		return "", errors.New("browser URL must be an http(s) URL with a host and no user credentials")
	}
	if err := publicnet.ValidateHost(nonNilContext(ctx), parsed.Hostname()); err != nil {
		return "", fmt.Errorf("validate browser destination: %w", err)
	}
	return parsed.String(), nil
}

// IsolatedBrowser manages one lazily launched local Chrome/Chromium/Edge process
// behind a loopback deny-proxy so unintercepted browser traffic cannot escape.
type IsolatedBrowser struct {
	mu                 sync.Mutex
	lifetime           context.Context
	binary, logPrefix  string
	browser, incognito *rod.Browser
	launcher           *launcher.Launcher
	denyProxy          *http.Server
	closed             bool
	closeErr           error
}

// NewIsolatedBrowser creates a lazy launcher handle. When requireBinary is true,
// an installed Chrome/Chromium/Edge executable is resolved immediately.
func NewIsolatedBrowser(lifetime context.Context, logPrefix string, requireBinary bool) (*IsolatedBrowser, error) {
	host := &IsolatedBrowser{lifetime: lifetime, logPrefix: cmp.Or(logPrefix, "browser")}
	if requireBinary {
		bin, found := launcher.LookPath()
		if !found {
			return nil, fmt.Errorf("%w: Chrome, Chromium, or Edge was not found", ErrUnavailable)
		}
		host.binary = bin
	}
	return host, nil
}

func (h *IsolatedBrowser) Available(ctx context.Context) error {
	if h == nil || strings.TrimSpace(h.binary) == "" {
		return ErrUnavailable
	}
	if err := nonNilContext(ctx).Err(); err != nil {
		return err
	}
	if info, err := os.Stat(h.binary); err != nil || info.IsDir() {
		return fmt.Errorf("%w: installed browser executable cannot be used", ErrUnavailable)
	}
	return nil
}

// EnsureStarted launches and connects to the isolated browser on first call.
func (h *IsolatedBrowser) EnsureStarted(ctx context.Context) (*rod.Browser, error) {
	return h.start(ctx, false)
}

func (h *IsolatedBrowser) start(ctx context.Context, incognito bool) (_ *rod.Browser, err error) {
	if h == nil {
		return nil, ErrUnavailable
	}
	if ctx = nonNilContext(ctx); ctx.Err() != nil {
		return nil, ctx.Err()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil, errors.New("browser runtime is closed")
	}
	if h.browser == nil {
		if h.binary == "" {
			bin, found := launcher.LookPath()
			if !found {
				return nil, fmt.Errorf("%w: Chrome, Chromium, or Edge executable was not found; browser fallback does not download a browser automatically", ErrUnavailable)
			}
			h.binary = bin
		}
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return nil, fmt.Errorf("start browser deny proxy: %w", err)
		}
		denyProxy := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "browser network request was not admitted", http.StatusForbidden)
		})}
		go func() {
			defer func() {
				if rec := recover(); rec != nil {
					slog.ErrorContext(ctx, fmt.Sprintf("[%s] recovered deny-proxy panic: %v", h.logPrefix, rec))
				}
			}()
			if serveErr := denyProxy.Serve(listener); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
				slog.InfoContext(ctx, fmt.Sprintf("[%s] deny proxy stopped unexpectedly: %v", h.logPrefix, serveErr))
			}
		}()
		launchCtx := h.lifetime
		if launchCtx == nil {
			launchCtx = ctx
		}
		launch := launcher.New().Context(launchCtx).Bin(h.binary).
			Proxy("http://"+listener.Addr().String()).Set("proxy-bypass-list", "<-loopback>").
			Set("disable-quic").Set("force-webrtc-ip-handling-policy", "disable_non_proxied_udp")
		cleanupLaunch := func(kill bool) {
			if kill {
				launch.Kill()
			}
			launch.Cleanup()
			_ = denyProxy.Close()
		}
		controlURL, launchErr := launch.Launch()
		if launchErr != nil {
			cleanupLaunch(false)
			return nil, fmt.Errorf("launch installed browser: %w", launchErr)
		}
		root := rod.New().ControlURL(controlURL)
		if h.lifetime != nil {
			root = root.Context(h.lifetime)
		}
		if connErr := root.Connect(); connErr != nil {
			cleanupLaunch(true)
			return nil, fmt.Errorf("connect to installed browser: %w", connErr)
		}
		h.browser, h.launcher, h.denyProxy = root, launch, denyProxy
		slog.InfoContext(ctx, fmt.Sprintf("[%s] started isolated browser runtime binary=%s", h.logPrefix, path.Base(strings.ReplaceAll(h.binary, "\\", "/"))))
	}
	if !incognito {
		return h.browser, nil
	}
	if h.incognito == nil {
		if h.incognito, err = h.browser.Incognito(); err != nil {
			_ = h.closeLocked()
			return nil, fmt.Errorf("create isolated browser context: %w", err)
		}
	}
	return h.incognito, nil
}

// Close releases the browser process, temporary profile, and loopback deny-proxy.
func (h *IsolatedBrowser) Close() error {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.closeLocked()
}

func (h *IsolatedBrowser) closeLocked() error {
	if h.closed {
		return h.closeErr
	}
	h.closed = true
	var errs []error
	var browserErr error
	if h.incognito != nil {
		errs = append(errs, h.incognito.Close())
	}
	if h.browser != nil {
		browserErr = h.browser.Close()
		errs = append(errs, browserErr)
	}
	if h.launcher != nil {
		if browserErr != nil {
			h.launcher.Kill()
		}
		h.launcher.Cleanup()
	}
	if h.denyProxy != nil {
		if err := h.denyProxy.Close(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errs = append(errs, err)
		}
	}
	h.incognito, h.browser, h.launcher, h.denyProxy = nil, nil, nil, nil
	h.closeErr = errors.Join(errs...)
	return h.closeErr
}

// AttachRequestBoundary configures Accept-Language headers and a HijackRequests
// router enforcing policy for every top-level and subresource request.
func AttachRequestBoundary(ctx context.Context, page *rod.Page, policy RequestPolicy) (func() error, error) {
	policy.LogPrefix = cmp.Or(policy.LogPrefix, "browser")
	policy.MaxRequestBytes = cmp.Or(policy.MaxRequestBytes, rodMaxRequestBytes)
	policy.MaxResponseBytes = cmp.Or(policy.MaxResponseBytes, int64(rodMaxResponseBytes))
	if policy.Client == nil {
		policy.Client = NewPublicNoRedirectClient()
	}
	removeHeaders, err := page.SetExtraHeaders([]string{"Accept-Language", "zh-CN,zh;q=0.9,en;q=0.8"})
	if err != nil {
		return nil, fmt.Errorf("set browser page headers: %w", err)
	}
	router := page.HijackRequests()
	if err := router.Add("*", "", func(hijack *rod.Hijack) { handleHijack(hijack, policy) }); err != nil {
		removeHeaders()
		return nil, fmt.Errorf("configure browser request boundary: %w", err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() {
			if rec := recover(); rec != nil {
				slog.ErrorContext(nonNilContext(ctx), fmt.Sprintf("[%s] recovered request-router panic: %v", policy.LogPrefix, rec))
			}
		}()
		router.Run()
	}()
	return func() error {
		stopErr := router.Stop()
		<-done
		removeHeaders()
		return stopErr
	}, nil
}

func handleHijack(hijack *rod.Hijack, policy RequestPolicy) {
	defer func() {
		if rec := recover(); rec != nil {
			slog.ErrorContext(context.Background(), fmt.Sprintf("[%s] recovered request handler panic: %v", policy.LogPrefix, rec))
			hijack.Response.Fail(proto.NetworkErrorReasonBlockedByClient)
		}
	}()
	rt, method := hijack.Request.Type(), strings.ToUpper(strings.TrimSpace(hijack.Request.Method()))
	allowed := method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions || method == http.MethodPost ||
		(policy.AllowMutations && (method == http.MethodPut || method == http.MethodPatch || method == http.MethodDelete))
	if rt == proto.NetworkResourceTypeMedia || rt == proto.NetworkResourceTypeFont ||
		(policy.BlockImages && rt == proto.NetworkResourceTypeImage) || !allowed || len(hijack.Request.Body()) > policy.MaxRequestBytes {
		hijack.Response.Fail(proto.NetworkErrorReasonBlockedByClient)
		return
	}
	req := hijack.Request.Req().Clone(hijack.Request.Req().Context())
	req.RequestURI = ""
	for h := range hopByHopHeaderSet {
		req.Header.Del(h)
	}
	resp, err := policy.Client.Do(req)
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			slog.ErrorContext(context.Background(), fmt.Sprintf("[%s] blocked or failed subrequest method=%s url=%s error=%v", policy.LogPrefix, method, SafeURL(req.URL), err))
		}
		hijack.Response.Fail(proto.NetworkErrorReasonConnectionFailed)
		return
	}
	defer resp.Body.Close()
	body, err := ReadBoundedBody(resp, policy.MaxResponseBytes, "browser response")
	if err != nil {
		hijack.Response.Fail(proto.NetworkErrorReasonBlockedByResponse)
		return
	}
	payload := hijack.Response.Payload()
	payload.ResponseCode, payload.ResponsePhrase = resp.StatusCode, http.StatusText(resp.StatusCode)
	for name, values := range resp.Header {
		if _, skip := hopByHopHeaderSet[http.CanonicalHeaderKey(name)]; !skip {
			for _, v := range values {
				hijack.Response.SetHeader(name, v)
			}
		}
	}
	hijack.Response.SetBody(body)
	if policy.OnNavigation != nil && hijack.Request.IsNavigation() {
		policy.OnNavigation(resp.StatusCode, req.URL)
	}
}

// RodDriver creates pages in one shared incognito context backed by IsolatedBrowser.
type RodDriver struct {
	*IsolatedBrowser
	client *http.Client
}

// NewRodDriver discovers an installed Chrome/Chromium/Edge without launching it.
func NewRodDriver(lifetime context.Context) (*RodDriver, error) {
	host, err := NewIsolatedBrowser(nonNilContext(lifetime), "browser", true)
	if err != nil {
		return nil, err
	}
	return &RodDriver{IsolatedBrowser: host, client: NewPublicNoRedirectClient()}, nil
}

func (d *RodDriver) Close(context.Context) error {
	if d == nil {
		return nil
	}
	return d.IsolatedBrowser.Close()
}

type tabState struct {
	page            *rod.Page
	cleanupBoundary func() error
	artifacts       []string
}

func (t *tabState) close() error {
	if t == nil {
		return nil
	}
	var errs []error
	if t.cleanupBoundary != nil {
		errs = append(errs, t.cleanupBoundary())
	}
	if t.page != nil {
		errs = append(errs, t.page.Close())
	}
	for _, p := range t.artifacts {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, fmt.Errorf("remove browser artifact: %w", err))
		}
	}
	t.page, t.cleanupBoundary, t.artifacts = nil, nil, nil
	return errors.Join(errs...)
}

// Session serializes operations over named tabs.
type Session struct {
	mu                      sync.Mutex
	driver                  *RodDriver
	tabs                    map[string]*tabState
	maxTabs                 int
	artifactRoot            string
	artifactOwned, shutdown bool
	validateURL             func(context.Context, string) (string, error)
	shutdownErr             error
}

// NewSession validates the driver with setupCtx without retaining it as a
// cleanup owner; the caller must invoke Shutdown and observe its result.
func NewSession(setupCtx context.Context, driver *RodDriver, options Options) (*Session, error) {
	if driver == nil {
		return nil, errors.New("browser driver is required")
	}
	if err := driver.Available(nonNilContext(setupCtx)); err != nil {
		return nil, err
	}
	maxTabs := defaultMaxTabs
	if options.MaxTabs > 0 {
		maxTabs = options.MaxTabs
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

func (s *Session) withSession(ctx context.Context, fn func(context.Context) (Result, error)) (Result, error) {
	if ctx = nonNilContext(ctx); ctx.Err() != nil {
		return Result{}, ctx.Err()
	}
	if s == nil || s.driver == nil {
		return Result{}, errors.New("browser session is not configured")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.shutdown {
		return Result{}, errors.New("browser session is closed")
	}
	return fn(ctx)
}

func (s *Session) Open(ctx context.Context, req OpenRequest) (Result, error) {
	tab, err := normalizeTabName(req.Tab)
	if err != nil {
		return Result{}, err
	}
	urlValue := strings.TrimSpace(req.URL)
	if urlValue != "" {
		if urlValue, err = s.validateURL(nonNilContext(ctx), urlValue); err != nil {
			return Result{}, err
		}
	}
	return s.withSession(ctx, func(ctx context.Context) (_ Result, err error) {
		state, created := s.tabs[tab], false
		defer func() {
			if err != nil && created && state != nil {
				delete(s.tabs, tab)
				err = errors.Join(err, state.close())
			}
		}()
		if state == nil {
			if len(s.tabs) >= s.maxTabs {
				return Result{}, fmt.Errorf("browser session may keep at most %d named tabs", s.maxTabs)
			}
			if state, err = s.createTab(ctx); err != nil {
				return Result{}, fmt.Errorf("create browser tab %q: %w", tab, err)
			}
			created = true
		}
		if urlValue != "" {
			if err := s.navigate(ctx, state, urlValue); err != nil {
				return Result{}, fmt.Errorf("navigate browser tab %q: %w", tab, err)
			}
		}
		s.tabs[tab] = state
		obs, err := s.observe(ctx, state)
		if err != nil {
			return Result{}, fmt.Errorf("observe browser tab %q: %w", tab, err)
		}
		return s.result("open", tab, "", &obs, nil, nil), nil
	})
}

func (s *Session) createTab(ctx context.Context) (*tabState, error) {
	isolated, err := s.driver.start(ctx, true)
	if err != nil {
		return nil, err
	}
	base, err := isolated.Page(proto.TargetCreateTarget{})
	if err != nil {
		return nil, err
	}
	page := base.Context(s.driver.lifetime)
	cleanup, err := AttachRequestBoundary(ctx, page, RequestPolicy{
		Client: s.driver.client, AllowMutations: true,
		MaxRequestBytes: rodMaxRequestBytes, MaxResponseBytes: rodMaxResponseBytes, LogPrefix: "browser",
	})
	if err != nil {
		_ = base.Close()
		return nil, err
	}
	return &tabState{page: page, cleanupBoundary: cleanup}, nil
}

func (s *Session) Run(ctx context.Context, req RunRequest) (Result, error) {
	tab, err := normalizeTabName(req.Tab)
	if err != nil {
		return Result{}, err
	}
	cmd := strings.ToLower(strings.TrimSpace(req.Command))
	if req.TimeoutSeconds != 0 && cmd != "wait" {
		return Result{}, errors.New("browser timeout_seconds is supported only by wait")
	}
	return s.withSession(ctx, func(ctx context.Context) (Result, error) {
		state := s.tabs[tab]
		if state == nil {
			return Result{}, fmt.Errorf("browser tab %q is not open", tab)
		}
		var value json.RawMessage
		var artifact *ScreenshotArtifact
		if err := s.execCommand(ctx, state, tab, cmd, req, &value, &artifact); err != nil {
			return Result{}, fmt.Errorf("%s in browser tab %q: %w", cmd, tab, err)
		}
		obs, err := s.observe(ctx, state)
		if err != nil {
			return Result{}, fmt.Errorf("observe browser tab %q after %s: %w", tab, cmd, err)
		}
		return s.result("run", tab, cmd, &obs, value, artifact), nil
	})
}

func (s *Session) execCommand(ctx context.Context, state *tabState, tab, cmd string, req RunRequest, value *json.RawMessage, artifact **ScreenshotArtifact) error {
	sel, err := boundedText("selector", req.Selector, maxSelectorRunes, false)
	if err != nil {
		return err
	}
	switch cmd {
	case "observe":
		return nil
	case "goto":
		target, err := s.validateURL(ctx, req.URL)
		if err != nil {
			return err
		}
		return s.navigate(ctx, state, target)
	case "wait":
		text, err := boundedText("wait text", req.Text, 4096, false)
		if err != nil {
			return err
		}
		if sel == "" && text == "" {
			return errors.New("browser wait requires selector or text")
		}
		if req.TimeoutSeconds < 0 || int64(req.TimeoutSeconds) > math.MaxInt64/int64(time.Second) {
			return errors.New("browser wait timeout_seconds is out of range")
		}
		waitCtx, cancel := ctx, func() {}
		if req.TimeoutSeconds > 0 {
			waitCtx, cancel = context.WithTimeout(ctx, time.Duration(req.TimeoutSeconds)*time.Second)
		}
		defer cancel()
		cur, err := s.guardPage(waitCtx, state)
		if err == nil {
			err = cur.Wait(rod.Eval(rodWaitScript, sel, text))
		}
		if err == nil {
			_, err = s.guardPage(waitCtx, state)
		}
		return err
	}
	cur, err := s.guardPage(ctx, state)
	if err != nil {
		return err
	}
	switch cmd {
	case "click", "fill", "type", "select":
		if sel == "" {
			return errors.New("browser selector is required")
		}
		el, err := cur.Element(sel)
		if err != nil {
			return err
		}
		switch cmd {
		case "click":
			return el.Click(proto.InputMouseButtonLeft, 1)
		case "fill", "type":
			if utf8.RuneCountInString(req.Text) > maxInputRunes {
				return fmt.Errorf("browser text exceeds %d characters", maxInputRunes)
			}
			if cmd == "fill" {
				if err := el.SelectAllText(); err != nil {
					return err
				}
			}
			return el.Input(req.Text)
		case "select":
			if len(req.Values) == 0 {
				return errors.New("browser select requires at least one value")
			}
			vals, seen := make([]string, 0, len(req.Values)), map[string]bool{}
			for _, raw := range req.Values {
				v, err := boundedText("select value", raw, 4096, true)
				if err != nil {
					return err
				}
				if !seen[v] {
					seen[v] = true
					vals = append(vals, v)
				}
			}
			res, err := el.Eval(rodSelectScript, vals)
			if err != nil {
				return err
			}
			if !res.Value.Bool() {
				return errors.New("one or more browser select values did not match an option")
			}
			return nil
		}
	case "press":
		keyName, err := boundedText("key", req.Key, 64, true)
		if err != nil {
			return err
		}
		key, err := browserKey(keyName)
		if err != nil {
			return err
		}
		if sel != "" {
			if el, err := cur.Element(sel); err != nil {
				return err
			} else if err := el.Focus(); err != nil {
				return err
			}
		}
		return cur.Keyboard.Type(key)
	case "evaluate":
		expr, err := boundedText("expression", req.Expression, 64*1024, true)
		if err != nil {
			return err
		}
		res, err := cur.Evaluate(rod.Eval("async () => await (" + expr + ")").ByPromise())
		if err != nil {
			return err
		}
		raw, err := res.Value.MarshalJSON()
		if err != nil {
			return err
		}
		if len(raw) > maxEvaluateResultBytes {
			return fmt.Errorf("browser evaluation result exceeds %d bytes", maxEvaluateResultBytes)
		}
		*value = json.RawMessage(raw)
		return nil
	case "screenshot":
		img, err := cur.Screenshot(req.FullPage, nil)
		if err != nil {
			return err
		}
		shot, err := s.writeScreenshot(tab, img)
		if err != nil {
			return err
		}
		state.artifacts = append(state.artifacts, shot.Path)
		*artifact = shot
		return nil
	}
	return fmt.Errorf("unsupported browser command %q", cmd)
}

func (s *Session) Close(ctx context.Context, req CloseRequest) (Result, error) {
	return s.withSession(ctx, func(context.Context) (Result, error) {
		if req.All {
			if strings.TrimSpace(req.Tab) != "" {
				return Result{}, errors.New("browser close accepts tab or all=true, not both")
			}
			return s.result("close", "", "", nil, nil, nil), s.closeTabs()
		}
		tab, err := normalizeTabName(req.Tab)
		if err != nil {
			return Result{}, errors.New("browser close requires tab or all=true")
		}
		state := s.tabs[tab]
		if state == nil {
			return Result{}, fmt.Errorf("browser tab %q is not open", tab)
		}
		delete(s.tabs, tab)
		if err := state.close(); err != nil {
			return Result{}, fmt.Errorf("close browser tab %q: %w", tab, err)
		}
		return s.result("close", tab, "", nil, nil, nil), nil
	})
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
	s.shutdownErr = errors.Join(s.closeTabs(), s.driver.Close(ctx), artifactErr)
	return s.shutdownErr
}

func (s *Session) guardPage(ctx context.Context, state *tabState) (*rod.Page, error) {
	if state == nil || state.page == nil {
		return nil, errors.New("browser page is not configured")
	}
	cur := state.page.Context(ctx)
	info, err := cur.Info()
	if err != nil {
		return nil, fmt.Errorf("read browser page URL: %w", err)
	}
	if u := strings.TrimSpace(info.URL); u != "about:blank" {
		if _, err := s.validateURL(ctx, u); err != nil {
			return nil, fmt.Errorf("browser page left the public HTTP(S) boundary: %w", err)
		}
	}
	return cur, nil
}

func (s *Session) navigate(ctx context.Context, state *tabState, target string) error {
	cur := state.page.Context(ctx)
	wait := cur.WaitNavigation(proto.PageLifecycleEventNameDOMContentLoaded)
	if err := cur.Navigate(target); err != nil {
		return err
	}
	wait()
	if err := ctx.Err(); err != nil {
		return err
	}
	_, err := s.guardPage(ctx, state)
	return err
}

func (s *Session) observe(ctx context.Context, state *tabState) (Observation, error) {
	cur, err := s.guardPage(ctx, state)
	if err != nil {
		return Observation{}, err
	}
	res, err := cur.Eval(rodObservationScript, maxObservedElements, maxObservationTextRunes)
	if err != nil {
		return Observation{}, err
	}
	var obs Observation
	if err := res.Value.Unmarshal(&obs); err != nil {
		return Observation{}, fmt.Errorf("decode browser observation: %w", err)
	}
	if current := strings.TrimSpace(obs.URL); current != "" && current != "about:blank" {
		if obs.URL, err = s.validateURL(ctx, current); err != nil {
			return Observation{}, fmt.Errorf("browser page left the admitted HTTP(S) boundary: %w", err)
		}
	}
	return boundedObservation(obs), nil
}

func (s *Session) result(action, tab, command string, obs *Observation, value json.RawMessage, artifact *ScreenshotArtifact) Result {
	target := tab
	if artifact != nil && strings.TrimSpace(artifact.Path) != "" {
		target = artifact.Path
	} else if obs != nil && strings.TrimSpace(obs.URL) != "" {
		target = obs.URL
	}
	return Result{
		Schema: "browser.result.v1", Status: "completed", Action: action,
		Tab: tab, Command: command, Tabs: slices.Sorted(maps.Keys(s.tabs)),
		Observation: obs, Value: value, Screenshot: artifact,
		Receipt: ExternalReceipt{
			Schema: "external_effect.receipt.v1", Boundary: "browser",
			Operation: cmp.Or(strings.TrimSpace(command), strings.TrimSpace(action)), Target: target, Status: "completed",
		},
	}
}

func (s *Session) closeTabs() error {
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(s.tabs)) {
		if err := s.tabs[name].close(); err != nil {
			errs = append(errs, fmt.Errorf("close browser tab %q: %w", name, err))
		}
		delete(s.tabs, name)
	}
	return errors.Join(errs...)
}

func (s *Session) writeScreenshot(tab string, content []byte) (_ *ScreenshotArtifact, err error) {
	if len(content) == 0 || len(content) > maxScreenshotBytes {
		return nil, fmt.Errorf("browser screenshot size %d is out of bounds (1..%d bytes)", len(content), maxScreenshotBytes)
	}
	if s.artifactRoot == "" {
		if s.artifactRoot, err = os.MkdirTemp("", "denova-browser-artifacts-"); err != nil {
			return nil, fmt.Errorf("create browser artifact directory: %w", err)
		}
		s.artifactOwned = true
	} else if err = os.MkdirAll(s.artifactRoot, 0o700); err != nil {
		return nil, fmt.Errorf("create browser artifact directory: %w", err)
	}
	file, err := os.CreateTemp(s.artifactRoot, tab+"-*.png")
	if err != nil {
		return nil, fmt.Errorf("create browser screenshot: %w", err)
	}
	filePath := file.Name()
	defer func() {
		if err != nil {
			_ = file.Close()
			_ = os.Remove(filePath)
		}
	}()
	if _, err = file.Write(content); err != nil {
		return nil, fmt.Errorf("write browser screenshot: %w", err)
	}
	if err = file.Close(); err != nil {
		return nil, fmt.Errorf("close browser screenshot: %w", err)
	}
	abs, err := filepath.Abs(filePath)
	if err != nil {
		return nil, fmt.Errorf("resolve browser screenshot path: %w", err)
	}
	digest := sha256.Sum256(content)
	return &ScreenshotArtifact{Path: abs, MIMEType: "image/png", Bytes: len(content), SHA256: hex.EncodeToString(digest[:])}, nil
}

func normalizeTabName(value string) (string, error) {
	value, err := boundedText("tab name", value, 64, true)
	if err != nil {
		return "", err
	}
	for _, r := range value {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '-' && r != '_' && r != '.' {
			return "", errors.New("browser tab name may contain only letters, numbers, '-', '_', and '.'")
		}
	}
	return value, nil
}

func boundedText(field, value string, maximum int, required bool) (string, error) {
	value = strings.TrimSpace(value)
	if required && value == "" {
		return "", fmt.Errorf("browser %s is required", field)
	}
	if utf8.RuneCountInString(value) > maximum {
		return "", fmt.Errorf("browser %s exceeds %d characters", field, maximum)
	}
	return value, nil
}

func boundedObservation(obs Observation) Observation {
	trunc := func(dst *string, maximum int) {
		if runes := []rune(strings.TrimSpace(*dst)); len(runes) > maximum {
			*dst, obs.Truncated = string(runes[:maximum]), true
		} else {
			*dst = string(runes)
		}
	}
	trunc(&obs.URL, 4096)
	trunc(&obs.Title, 1000)
	trunc(&obs.Text, maxObservationTextRunes)
	if len(obs.Elements) > maxObservedElements {
		obs.Elements, obs.Truncated = obs.Elements[:maxObservedElements], true
	}
	for i := range obs.Elements {
		trunc(&obs.Elements[i].Ref, 64)
		trunc(&obs.Elements[i].Role, 128)
		trunc(&obs.Elements[i].Name, 512)
		trunc(&obs.Elements[i].Selector, maxSelectorRunes)
	}
	return obs
}

func browserKey(name string) (input.Key, error) {
	if key, ok := namedBrowserKeys[strings.TrimSpace(name)]; ok {
		return key, nil
	}
	if r, size := utf8.DecodeRuneInString(name); size == len(name) && r >= 0x20 && r <= 0x7e {
		return input.Key(r), nil
	}
	return 0, fmt.Errorf("unsupported browser key %q", name)
}

func nonNilContext(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

const (
	rodWaitScript = `(selector, text) => {
	if (selector) {
		const el = document.querySelector(selector);
		if (!el) return false;
		const st = getComputedStyle(el), r = el.getBoundingClientRect();
		if (st.visibility === 'hidden' || st.display === 'none' || r.width <= 0 || r.height <= 0) return false;
	}
	return !text || String(document.body && document.body.innerText || '').includes(text);
}`
	rodSelectScript = `(values) => {
	const wanted = new Set(values.map(String));
	let matched = 0;
	for (const opt of this.options || []) {
		opt.selected = wanted.has(String(opt.value)) || wanted.has(String(opt.textContent || '').trim());
		if (opt.selected) matched++;
	}
	this.dispatchEvent(new Event('input', { bubbles: true }));
	this.dispatchEvent(new Event('change', { bubbles: true }));
	return matched === wanted.size;
}`
	rodObservationScript = `(maxElements, maxText) => {
	const clean = (v) => String(v || '').replace(/\s+/g, ' ').trim();
	const roleFor = (el) => el.getAttribute('role') || ({A:'link',BUTTON:'button',INPUT:el.type==='checkbox'?'checkbox':'textbox',TEXTAREA:'textbox',SELECT:'combobox',H1:'heading',H2:'heading',H3:'heading'}[el.tagName] || el.tagName.toLowerCase());
	const visible = (el) => { const st = getComputedStyle(el), r = el.getBoundingClientRect(); return st.visibility !== 'hidden' && st.display !== 'none' && r.width > 0 && r.height > 0; };
	const candidates = Array.from(document.querySelectorAll('a,button,input,textarea,select,[role],[contenteditable="true"],h1,h2,h3')).filter(visible);
	const elements = candidates.slice(0, maxElements).map((el, i) => {
		const ref = 'e' + (i + 1);
		el.setAttribute('data-denova-ref', ref);
		const name = clean(el.getAttribute('aria-label') || el.getAttribute('title') || el.getAttribute('alt') || el.getAttribute('placeholder') || el.innerText || el.textContent);
		return { ref, role: roleFor(el), name, selector: '[data-denova-ref="' + ref + '"]' };
	});
	const text = clean(document.body && document.body.innerText);
	return { url: location.href, title: document.title || '', text: text.slice(0, maxText), elements, truncated: text.length > maxText || candidates.length > maxElements };
}`
)

var (
	hopByHopHeaderSet = map[string]struct{}{
		"Connection": {}, "Keep-Alive": {}, "Proxy-Authenticate": {}, "Proxy-Authorization": {},
		"Proxy-Connection": {}, "Te": {}, "Trailer": {}, "Transfer-Encoding": {}, "Upgrade": {},
	}
	namedBrowserKeys = map[string]input.Key{
		"Enter": input.Enter, "Escape": input.Escape, "Tab": input.Tab,
		"Backspace": input.Backspace, "Delete": input.Delete, "Space": input.Space,
		"ArrowLeft": input.ArrowLeft, "ArrowRight": input.ArrowRight,
		"ArrowUp": input.ArrowUp, "ArrowDown": input.ArrowDown,
		"PageUp": input.PageUp, "PageDown": input.PageDown, "Home": input.Home, "End": input.End,
	}
)
