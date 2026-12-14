package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/input"
	"github.com/go-rod/rod/lib/launcher"
	"github.com/go-rod/rod/lib/launcher/flags"
	"github.com/go-rod/rod/lib/proto"
)

const (
	rodMaxRequestBytes  = 1024 * 1024
	rodMaxResponseBytes = 16 * 1024 * 1024
)

// RequestPolicy controls network admission for hijacked Rod page requests.
type RequestPolicy struct {
	Client           *http.Client
	BlockImages      bool
	AllowMutations   bool
	MaxRequestBytes  int
	MaxResponseBytes int64
	LogPrefix        string
	OnNavigation     func(statusCode int, reqURL *url.URL)
}

// NewPublicNoRedirectClient returns a public-network HTTP client that leaves
// redirect hops to Chromium so every hop crosses the public-address boundary.
func NewPublicNoRedirectClient() *http.Client {
	client := newPublicHTTPClient()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return client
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
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maximum {
		return nil, fmt.Errorf("%s exceeds %d-byte safety limit", label, maximum)
	}
	return data, nil
}

// IsolatedBrowser manages one lazily launched local Chrome/Chromium/Edge process
// behind a loopback deny-proxy so unintercepted browser traffic cannot escape.
type IsolatedBrowser struct {
	mu        sync.Mutex
	lifetime  context.Context
	binary    string
	logPrefix string
	browser   *rod.Browser
	launcher  *launcher.Launcher
	denyProxy *http.Server
	userData  string
	closed    bool
	closeErr  error
}

// NewIsolatedBrowser creates a lazy launcher handle. When requireBinary is true,
// an installed Chrome/Chromium/Edge executable is resolved immediately.
func NewIsolatedBrowser(lifetime context.Context, logPrefix string, requireBinary bool) (*IsolatedBrowser, error) {
	if logPrefix == "" {
		logPrefix = "browser"
	}
	host := &IsolatedBrowser{lifetime: lifetime, logPrefix: logPrefix}
	if requireBinary {
		binary, found := launcher.LookPath()
		if !found {
			return nil, fmt.Errorf("%w: Chrome, Chromium, or Edge was not found", ErrUnavailable)
		}
		host.binary = binary
	}
	return host, nil
}

func (h *IsolatedBrowser) Available(ctx context.Context) error {
	if h == nil || strings.TrimSpace(h.binary) == "" {
		return ErrUnavailable
	}
	if err := contextError(ctx); err != nil {
		return err
	}
	if info, err := os.Stat(h.binary); err != nil || info.IsDir() {
		return fmt.Errorf("%w: installed browser executable cannot be used", ErrUnavailable)
	}
	return nil
}

// EnsureStarted launches and connects to the isolated browser on first call.
func (h *IsolatedBrowser) EnsureStarted(ctx context.Context) (*rod.Browser, error) {
	if h == nil {
		return nil, ErrUnavailable
	}
	if err := contextError(ctx); err != nil {
		return nil, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil, errors.New("browser runtime is closed")
	}
	if h.browser != nil {
		return h.browser, nil
	}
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
				slog.ErrorContext(nonNilContext(ctx), fmt.Sprintf("[%s] recovered deny-proxy panic: %v", h.logPrefix, rec))
			}
		}()
		if serveErr := denyProxy.Serve(listener); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			slog.InfoContext(nonNilContext(ctx), fmt.Sprintf("[%s] deny proxy stopped unexpectedly: %v", h.logPrefix, serveErr))
		}
	}()
	launchCtx := h.lifetime
	if launchCtx == nil {
		launchCtx = nonNilContext(ctx)
	}
	launch := launcher.New().Context(launchCtx).Bin(h.binary).
		Proxy("http://"+listener.Addr().String()).
		Set("proxy-bypass-list", "<-loopback>").
		Set("disable-quic").
		Set("force-webrtc-ip-handling-policy", "disable_non_proxied_udp")
	controlURL, err := launch.Launch()
	if err != nil {
		_ = denyProxy.Close()
		launch.Cleanup()
		return nil, fmt.Errorf("launch installed browser: %w", err)
	}
	root := rod.New().ControlURL(controlURL)
	if h.lifetime != nil {
		root = root.Context(h.lifetime)
	}
	if err := root.Connect(); err != nil {
		launch.Kill()
		launch.Cleanup()
		_ = denyProxy.Close()
		return nil, fmt.Errorf("connect to installed browser: %w", err)
	}
	h.browser, h.launcher, h.denyProxy, h.userData = root, launch, denyProxy, launch.Get(flags.UserDataDir)
	slog.InfoContext(nonNilContext(ctx), fmt.Sprintf("[%s] started isolated browser runtime binary=%s", h.logPrefix, path.Base(strings.ReplaceAll(h.binary, "\\", "/"))))
	return root, nil
}

// Close releases the browser process, temporary profile, and loopback deny-proxy.
func (h *IsolatedBrowser) Close() error {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return h.closeErr
	}
	h.closed = true
	var errs []error
	var browserErr error
	if h.browser != nil {
		if browserErr = h.browser.Close(); browserErr != nil {
			errs = append(errs, fmt.Errorf("close browser process: %w", browserErr))
		}
	}
	if h.launcher != nil {
		if browserErr != nil {
			h.launcher.Kill()
		}
		h.launcher.Cleanup()
		h.userData = ""
	}
	if h.denyProxy != nil {
		if err := h.denyProxy.Close(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errs = append(errs, fmt.Errorf("close browser deny proxy: %w", err))
		}
	}
	if h.userData != "" {
		if err := os.RemoveAll(h.userData); err != nil {
			errs = append(errs, fmt.Errorf("remove isolated browser profile: %w", err))
		}
	}
	h.browser, h.launcher, h.denyProxy = nil, nil, nil
	h.closeErr = errors.Join(errs...)
	return h.closeErr
}

// AttachRequestBoundary configures Accept-Language headers and a HijackRequests
// router enforcing policy for every top-level and subresource request.
func AttachRequestBoundary(ctx context.Context, page *rod.Page, policy RequestPolicy) (*rod.HijackRouter, <-chan struct{}, func(), error) {
	if policy.LogPrefix == "" {
		policy.LogPrefix = "browser"
	}
	if policy.MaxRequestBytes <= 0 {
		policy.MaxRequestBytes = rodMaxRequestBytes
	}
	if policy.MaxResponseBytes <= 0 {
		policy.MaxResponseBytes = rodMaxResponseBytes
	}
	if policy.Client == nil {
		policy.Client = NewPublicNoRedirectClient()
	}
	removeHeaders, err := page.SetExtraHeaders([]string{"Accept-Language", "zh-CN,zh;q=0.9,en;q=0.8"})
	if err != nil {
		return nil, nil, nil, fmt.Errorf("set browser page headers: %w", err)
	}
	router := page.HijackRequests()
	if err := router.Add("*", "", func(hijack *rod.Hijack) { handleHijack(hijack, policy) }); err != nil {
		removeHeaders()
		return nil, nil, nil, fmt.Errorf("configure browser request boundary: %w", err)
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
	return router, done, removeHeaders, nil
}

func handleHijack(hijack *rod.Hijack, policy RequestPolicy) {
	defer func() {
		if rec := recover(); rec != nil {
			slog.ErrorContext(context.Background(), fmt.Sprintf("[%s] recovered request handler panic: %v", policy.LogPrefix, rec))
			hijack.Response.Fail(proto.NetworkErrorReasonBlockedByClient)
		}
	}()
	rt := hijack.Request.Type()
	if rt == proto.NetworkResourceTypeMedia || rt == proto.NetworkResourceTypeFont ||
		(policy.BlockImages && rt == proto.NetworkResourceTypeImage) {
		hijack.Response.Fail(proto.NetworkErrorReasonBlockedByClient)
		return
	}
	method := strings.ToUpper(strings.TrimSpace(hijack.Request.Method()))
	allowed := method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions || method == http.MethodPost ||
		(policy.AllowMutations && (method == http.MethodPut || method == http.MethodPatch || method == http.MethodDelete))
	if !allowed || len(hijack.Request.Body()) > policy.MaxRequestBytes {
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
		if _, skip := hopByHopHeaderSet[http.CanonicalHeaderKey(name)]; skip {
			continue
		}
		for _, v := range values {
			hijack.Response.SetHeader(name, v)
		}
	}
	hijack.Response.SetBody(body)
	if policy.OnNavigation != nil && hijack.Request.IsNavigation() {
		policy.OnNavigation(resp.StatusCode, req.URL)
	}
}

// RodDriver creates pages in one shared incognito context backed by IsolatedBrowser.
type RodDriver struct {
	mu        sync.Mutex
	lifetime  context.Context
	host      *IsolatedBrowser
	client    *http.Client
	incognito *rod.Browser
	closed    bool
}

// NewRodDriver discovers an installed Chrome/Chromium/Edge without launching it.
func NewRodDriver(lifetime context.Context) (*RodDriver, error) {
	lifetime = nonNilContext(lifetime)
	host, err := NewIsolatedBrowser(lifetime, "browser", true)
	if err != nil {
		return nil, err
	}
	return &RodDriver{lifetime: lifetime, host: host, client: NewPublicNoRedirectClient()}, nil
}

func (d *RodDriver) Available(ctx context.Context) error {
	if d == nil {
		return ErrUnavailable
	}
	return d.host.Available(ctx)
}

func (d *RodDriver) NewPage(ctx context.Context) (Page, error) {
	isolated, err := d.ensureIncognito(ctx)
	if err != nil {
		return nil, err
	}
	base, err := isolated.Page(proto.TargetCreateTarget{})
	if err != nil {
		return nil, fmt.Errorf("create isolated browser page: %w", err)
	}
	page := base.Context(d.lifetime)
	router, done, removeHeaders, err := AttachRequestBoundary(ctx, page, RequestPolicy{
		Client: d.client, AllowMutations: true,
		MaxRequestBytes: rodMaxRequestBytes, MaxResponseBytes: rodMaxResponseBytes, LogPrefix: "browser",
	})
	if err != nil {
		_ = base.Close()
		return nil, err
	}
	return &rodPage{page: page, router: router, routerDone: done, removeHeaders: removeHeaders}, nil
}

func (d *RodDriver) ensureIncognito(ctx context.Context) (*rod.Browser, error) {
	if d == nil {
		return nil, ErrUnavailable
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return nil, errors.New("browser driver is closed")
	}
	if d.incognito != nil {
		return d.incognito, nil
	}
	root, err := d.host.EnsureStarted(ctx)
	if err != nil {
		return nil, err
	}
	isolated, err := root.Incognito()
	if err != nil {
		_ = d.host.Close()
		return nil, fmt.Errorf("create isolated browser context: %w", err)
	}
	d.incognito = isolated
	return isolated, nil
}

func (d *RodDriver) Close(context.Context) error {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return nil
	}
	d.closed = true
	var errs []error
	if d.incognito != nil {
		if err := d.incognito.Close(); err != nil {
			errs = append(errs, fmt.Errorf("close isolated browser context: %w", err))
		}
		d.incognito = nil
	}
	if err := d.host.Close(); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

type rodPage struct {
	page          *rod.Page
	router        *rod.HijackRouter
	routerDone    <-chan struct{}
	removeHeaders func()
	closeOnce     sync.Once
	closeErr      error
}

func (p *rodPage) guardPage(ctx context.Context) (*rod.Page, error) {
	if err := p.guardCurrentURL(ctx); err != nil {
		return nil, err
	}
	return p.page.Context(nonNilContext(ctx)), nil
}

func (p *rodPage) guardElement(ctx context.Context, selector string) (*rod.Element, error) {
	cur, err := p.guardPage(ctx)
	if err != nil {
		return nil, err
	}
	return cur.Element(selector)
}

func (p *rodPage) Navigate(ctx context.Context, target string) error {
	cur := p.page.Context(nonNilContext(ctx))
	wait := cur.WaitNavigation(proto.PageLifecycleEventNameDOMContentLoaded)
	if err := cur.Navigate(target); err != nil {
		return err
	}
	wait()
	if err := contextError(ctx); err != nil {
		return err
	}
	return p.guardCurrentURL(ctx)
}

func (p *rodPage) Observe(ctx context.Context) (Observation, error) {
	cur, err := p.guardPage(ctx)
	if err != nil {
		return Observation{}, err
	}
	res, err := cur.Eval(rodObservationScript, maxObservedElements, maxObservationTextRunes)
	if err != nil {
		return Observation{}, err
	}
	raw, err := res.Value.MarshalJSON()
	if err != nil {
		return Observation{}, fmt.Errorf("encode browser observation: %w", err)
	}
	var obs Observation
	if err := json.Unmarshal(raw, &obs); err != nil {
		return Observation{}, fmt.Errorf("decode browser observation: %w", err)
	}
	return obs, nil
}

func (p *rodPage) Wait(ctx context.Context, cond WaitCondition) error {
	cur, err := p.guardPage(ctx)
	if err != nil {
		return err
	}
	if err := cur.Wait(rod.Eval(`(selector, text) => {
		if (selector) {
			const el = document.querySelector(selector);
			if (!el) return false;
			const st = getComputedStyle(el), r = el.getBoundingClientRect();
			if (st.visibility === 'hidden' || st.display === 'none' || r.width <= 0 || r.height <= 0) return false;
		}
		return !text || String(document.body && document.body.innerText || '').includes(text);
	}`, cond.Selector, cond.Text)); err != nil {
		return err
	}
	return p.guardCurrentURL(ctx)
}

func (p *rodPage) Click(ctx context.Context, sel string) error {
	el, err := p.guardElement(ctx, sel)
	if err != nil {
		return err
	}
	return el.Click(proto.InputMouseButtonLeft, 1)
}

func (p *rodPage) Fill(ctx context.Context, sel, text string) error {
	el, err := p.guardElement(ctx, sel)
	if err != nil {
		return err
	}
	if err := el.SelectAllText(); err != nil {
		return err
	}
	return el.Input(text)
}

func (p *rodPage) Type(ctx context.Context, sel, text string) error {
	el, err := p.guardElement(ctx, sel)
	if err != nil {
		return err
	}
	return el.Input(text)
}

func (p *rodPage) Press(ctx context.Context, sel, keyName string) error {
	cur, err := p.guardPage(ctx)
	if err != nil {
		return err
	}
	if strings.TrimSpace(sel) != "" {
		el, err := cur.Element(sel)
		if err != nil {
			return err
		}
		if err := el.Focus(); err != nil {
			return err
		}
	}
	key, err := browserKey(keyName)
	if err != nil {
		return err
	}
	return cur.Keyboard.Type(key)
}

func (p *rodPage) Select(ctx context.Context, sel string, values []string) error {
	el, err := p.guardElement(ctx, sel)
	if err != nil {
		return err
	}
	res, err := el.Eval(`(values) => {
		const wanted = new Set(values.map(String));
		let matched = 0;
		for (const opt of this.options || []) {
			opt.selected = wanted.has(String(opt.value)) || wanted.has(String(opt.textContent || '').trim());
			if (opt.selected) matched++;
		}
		this.dispatchEvent(new Event('input', { bubbles: true }));
		this.dispatchEvent(new Event('change', { bubbles: true }));
		return matched === wanted.size;
	}`, values)
	if err != nil {
		return err
	}
	if !res.Value.Bool() {
		return errors.New("one or more browser select values did not match an option")
	}
	return nil
}

func (p *rodPage) Evaluate(ctx context.Context, expr string) (json.RawMessage, error) {
	cur, err := p.guardPage(ctx)
	if err != nil {
		return nil, err
	}
	res, err := cur.Evaluate(rod.Eval("async () => await (" + expr + ")").ByPromise())
	if err != nil {
		return nil, err
	}
	raw, err := res.Value.MarshalJSON()
	if err != nil {
		return nil, err
	}
	return json.RawMessage(raw), nil
}

func (p *rodPage) Screenshot(ctx context.Context, fullPage bool) ([]byte, error) {
	cur, err := p.guardPage(ctx)
	if err != nil {
		return nil, err
	}
	return cur.Screenshot(fullPage, nil)
}

func (p *rodPage) guardCurrentURL(ctx context.Context) error {
	if p == nil || p.page == nil {
		return errors.New("browser page is not configured")
	}
	info, err := p.page.Context(nonNilContext(ctx)).Info()
	if err != nil {
		return fmt.Errorf("read browser page URL: %w", err)
	}
	if cur := strings.TrimSpace(info.URL); cur != "about:blank" {
		if _, err := ValidatePublicURL(ctx, cur); err != nil {
			return fmt.Errorf("browser page left the public HTTP(S) boundary: %w", err)
		}
	}
	return nil
}

func (p *rodPage) Close(context.Context) error {
	if p == nil {
		return nil
	}
	p.closeOnce.Do(func() {
		var errs []error
		if p.removeHeaders != nil {
			p.removeHeaders()
		}
		if p.router != nil {
			if err := p.router.Stop(); err != nil {
				errs = append(errs, err)
			}
		}
		if p.routerDone != nil {
			<-p.routerDone
		}
		if p.page != nil {
			if err := p.page.Close(); err != nil {
				errs = append(errs, err)
			}
		}
		p.closeErr = errors.Join(errs...)
	})
	return p.closeErr
}

const rodObservationScript = `(maxElements, maxText) => {
	const clean = (v) => String(v || '').replace(/\s+/g, ' ').trim();
	const roleFor = (el) => el.getAttribute('role') || ({
		A: 'link', BUTTON: 'button', INPUT: el.type === 'checkbox' ? 'checkbox' : 'textbox',
		TEXTAREA: 'textbox', SELECT: 'combobox', H1: 'heading', H2: 'heading', H3: 'heading'
	}[el.tagName] || el.tagName.toLowerCase());
	const visible = (el) => {
		const st = getComputedStyle(el), r = el.getBoundingClientRect();
		return st.visibility !== 'hidden' && st.display !== 'none' && r.width > 0 && r.height > 0;
	};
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

func browserKey(name string) (input.Key, error) {
	name = strings.TrimSpace(name)
	if key, ok := namedBrowserKeys[name]; ok {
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
