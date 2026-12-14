package webaccess

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"codeberg.org/readeck/go-readability/v2"
	md "github.com/JohannesKaufmann/html-to-markdown"
	"github.com/PuerkitoBio/goquery"
	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/proto"
	rodstealth "github.com/go-rod/stealth"
	"golang.org/x/net/html/charset"

	"denova/internal/browser"
	"denova/internal/publicnet"
)

const (
	defaultJinaReaderBaseURL   = "https://r.jina.ai/"
	browserRenderModeStandard  = browserRenderMode("standard")
	browserRenderModeStealth   = browserRenderMode("stealth")
	browserStableWindow        = time.Second
	browserStableDOMDifference = 0.05
	browserMaxRequestBytes     = 1024 * 1024
	browserChallengeMessage    = "The browser rendered an access-challenge page. 浏览器最终仍停留在访问验证页面。"
)

var (
	errJavaScriptRequired = errors.New("web page requires JavaScript rendering")
	jinaChallengeMarkers  = []string{"403", "access denied", "blocked", "captcha", "challenge", "forbidden", "robot check", "security verification", "人机验证", "安全验证", "访问被拒绝", "验证码"}
	browserChallengeMarks = []string{"access denied", "just a moment", "verify you are human", "security verification", "安全验证", "人机验证", "访问异常", "请输入验证码"}
)

type fetchedDocument struct {
	finalURL                                       *url.URL
	title, byline, excerpt, contentType, content   string
	responseSize                                   int
}

type browserRenderer interface {
	Render(context.Context, *url.URL) (renderedPage, error)
}
type browserRendererCloser interface{ Close(context.Context) error }
type browserRenderMode string

type renderedPage struct {
	FinalURL             *url.URL
	HTML                 string
	HTTPStatus           int
	RenderMode           browserRenderMode
	StealthFallbackError error
}

func (c *Client) Fetch(ctx context.Context, req FetchRequest) (FetchResponse, error) {
	target, err := validateFetchURL(req.URL)
	if err != nil {
		return FetchResponse{}, err
	}
	if req.StartIndex < 0 {
		return FetchResponse{}, fmt.Errorf("web fetch start_index must not be negative")
	}
	maxChars := req.MaxChars
	if maxChars <= 0 || maxChars > c.config.FetchMaxContentChars {
		maxChars = c.config.FetchMaxContentChars
	}

	doc, attempt, err := c.fetchDirect(ctx, target)
	attempts, method := []FetchAttempt{attempt}, FetchMethodDirectHTTP
	if err != nil {
		if !isFetchFallbackOutcome(attempt.Outcome) {
			return FetchResponse{}, err
		}
		if doc, attempt, err = c.fetchWithJinaReader(ctx, target); err == nil {
			attempts, method = append(attempts, attempt), FetchMethodJinaReader
		} else {
			attempts = append(attempts, attempt)
			if !isFetchFallbackOutcome(attempt.Outcome) {
				return FetchResponse{}, fmt.Errorf("Jina Reader fallback failed: %w", err)
			}
			doc, attempt, err = c.fetchWithBrowser(ctx, target)
			attempts = append(attempts, attempt)
			if err != nil {
				switch attempt.Outcome {
				case FetchAttemptAccessDenied:
					return FetchResponse{
						Schema: FetchResponseSchema, Status: FetchStatusBlocked, Attempts: attempts,
						RetryStrategy:   FetchRetryUseAlternateSource,
						SuggestedAction: "Do not retry this URL through the same methods. Use another public source or a user-authorized authenticated source. 不要继续用相同方式重试该网址；请改用其他公开来源，或由用户授权的已登录来源。",
						URL:             target.String(), FinalURL: target.String(),
					}, nil
				case FetchAttemptProviderUnavailable:
					return FetchResponse{
						Schema: FetchResponseSchema, Status: FetchStatusProvidersUnavailable, Attempts: attempts,
						RetryStrategy:   FetchRetryWaitOrUseAlternateSource,
						SuggestedAction: "Do not immediately retry the same URL. Wait for a hosted/local renderer to become available, or use another public source. 不要立即重试相同网址；请等待托管或本地渲染器恢复，或改用其他公开来源。",
						URL:             target.String(), FinalURL: target.String(),
					}, nil
				default:
					return FetchResponse{}, fmt.Errorf("browser fallback failed: %w", err)
				}
			}
			method = FetchMethodBrowser
		}
	}
	return buildFetchResponse(target, req, maxChars, method, attempts, doc)
}

func (c *Client) fetchDirect(ctx context.Context, target *url.URL) (fetchedDocument, FetchAttempt, error) {
	slog.InfoContext(ctx, fmt.Sprintf("[webaccess] fetching public page url=%s response_limit_bytes=%d", browser.SafeURL(target), c.config.FetchMaxResponseBytes))
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return fetchedDocument{}, FetchAttempt{Method: FetchMethodDirectHTTP}, fmt.Errorf("create web fetch request: %w", err)
	}
	for k, v := range map[string]string{
		"User-Agent": webAccessUserAgent, "Cache-Control": "no-cache", "Upgrade-Insecure-Requests": "1",
		"Accept": "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,image/apng,*/*;q=0.8",
		"Accept-Language": "en-US,en;q=0.8,zh-CN;q=0.7", "Sec-Fetch-Dest": "document",
		"Sec-Fetch-Mode": "navigate", "Sec-Fetch-Site": "none", "Sec-Fetch-User": "?1",
	} {
		httpReq.Header.Set(k, v)
	}
	resp, err := c.fetchHTTPClient.Do(httpReq)
	if err != nil {
		att := FetchAttempt{Method: FetchMethodDirectHTTP}
		if ctx.Err() == nil && !publicnet.IsPolicyError(err) {
			att.Outcome = FetchAttemptNetworkError
		}
		return fetchedDocument{}, att, fmt.Errorf("fetch public page: %w", err)
	}
	defer resp.Body.Close()
	att := FetchAttempt{Method: FetchMethodDirectHTTP, HTTPStatus: resp.StatusCode}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		if resp.StatusCode == http.StatusForbidden {
			att.Outcome = FetchAttemptAccessDenied
		}
		return fetchedDocument{}, att, fmt.Errorf("web page returned HTTP %d", resp.StatusCode)
	}
	raw, err := browser.ReadBoundedBody(resp, c.config.FetchMaxResponseBytes, "web page response")
	if err != nil {
		return fetchedDocument{}, att, err
	}
	finalURL := resp.Request.URL
	if finalURL == nil {
		finalURL = target
	}
	if len([]rune(finalURL.String())) > maxWebURLChars {
		return fetchedDocument{}, att, fmt.Errorf("final web page URL exceeds %d-character safety limit", maxWebURLChars)
	}
	mediaType := responseMediaType(resp.Header.Get("Content-Type"), raw)
	decoded, err := decodeResponseText(raw, resp.Header.Get("Content-Type"))
	if err != nil {
		return fetchedDocument{}, att, fmt.Errorf("decode web page text: %w", err)
	}

	var title, byline, excerpt, content string
	switch {
	case mediaType == "text/html" || mediaType == "application/xhtml+xml":
		title, byline, excerpt, content, err = extractReadableMarkdown(decoded, finalURL)
	case mediaType == "text/markdown" || strings.HasSuffix(mediaType, "/markdown"):
		content = normalizeFetchedText(decoded)
	case strings.HasPrefix(mediaType, "text/") || isStructuredTextMediaType(mediaType):
		content = normalizeStructuredText(decoded, mediaType)
	default:
		return fetchedDocument{}, att, fmt.Errorf("unsupported web page content type %q", mediaType)
	}
	if err != nil {
		return fetchedDocument{}, att, fmt.Errorf("extract readable web page: %w", err)
	}
	if strings.TrimSpace(content) == "" {
		if (mediaType == "text/html" || mediaType == "application/xhtml+xml") && isLikelyJavaScriptRendered(decoded) {
			att.Outcome = FetchAttemptJavaScriptRequired
			return fetchedDocument{}, att, errJavaScriptRequired
		}
		return fetchedDocument{}, att, fmt.Errorf("web page contains no readable text")
	}
	att.Outcome = FetchAttemptSuccess
	return fetchedDocument{
		finalURL: finalURL, title: title, byline: byline, excerpt: excerpt,
		contentType: mediaType, content: content, responseSize: len(raw),
	}, att, nil
}

func (c *Client) fetchWithJinaReader(ctx context.Context, target *url.URL) (fetchedDocument, FetchAttempt, error) {
	base := strings.TrimRight(c.jinaReaderBaseURL, "/") + "/"
	method, endpoint, body := http.MethodGet, base+target.String(), bytes.NewReader(nil)
	if target.Fragment != "" {
		payload, err := json.Marshal(struct{ URL string `json:"url"` }{URL: target.String()})
		if err != nil {
			return fetchedDocument{}, FetchAttempt{Method: FetchMethodJinaReader}, fmt.Errorf("encode Jina Reader request: %w", err)
		}
		method, endpoint, body = http.MethodPost, base, bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return fetchedDocument{}, FetchAttempt{Method: FetchMethodJinaReader}, fmt.Errorf("create Jina Reader request: %w", err)
	}
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-No-Cache", "true")
	req.Header.Set("User-Agent", webAccessUserAgent)

	resp, err := c.jinaHTTPClient.Do(req)
	if err != nil {
		att := FetchAttempt{Method: FetchMethodJinaReader}
		if ctx.Err() == nil {
			att.Outcome = FetchAttemptProviderUnavailable
		}
		return fetchedDocument{}, att, fmt.Errorf("request Jina Reader: %w", err)
	}
	defer resp.Body.Close()
	unavail := FetchAttempt{Method: FetchMethodJinaReader, Outcome: FetchAttemptProviderUnavailable, HTTPStatus: resp.StatusCode}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return fetchedDocument{}, unavail, fmt.Errorf("Jina Reader returned HTTP %d", resp.StatusCode)
	}
	raw, err := browser.ReadBoundedBody(resp, c.config.FetchMaxResponseBytes, "Jina Reader response")
	if err != nil {
		return fetchedDocument{}, unavail, fmt.Errorf("read Jina Reader response: %w", err)
	}
	var decoded struct {
		Data struct {
			Title, Description, URL, Content, Warning string
			HTTPStatus                                int `json:"httpStatus"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return fetchedDocument{}, unavail, fmt.Errorf("decode Jina Reader response: %w", err)
	}
	targetStatus := decoded.Data.HTTPStatus
	if targetStatus == 0 {
		targetStatus = http.StatusOK
	}
	if targetStatus < http.StatusOK || targetStatus >= http.StatusMultipleChoices {
		att := FetchAttempt{Method: FetchMethodJinaReader, HTTPStatus: targetStatus}
		if targetStatus == http.StatusForbidden {
			att.Outcome = FetchAttemptAccessDenied
		}
		return fetchedDocument{}, att, fmt.Errorf("Jina Reader target returned HTTP %d", targetStatus)
	}
	if containsAnyMarker(strings.ToLower(strings.TrimSpace(decoded.Data.Warning)), jinaChallengeMarkers) {
		return fetchedDocument{}, FetchAttempt{Method: FetchMethodJinaReader, Outcome: FetchAttemptAccessDenied, HTTPStatus: targetStatus}, fmt.Errorf("Jina Reader reported a target access challenge")
	}
	content := normalizeFetchedText(decoded.Data.Content)
	if content == "" {
		return fetchedDocument{}, FetchAttempt{Method: FetchMethodJinaReader, Outcome: FetchAttemptProviderUnavailable, HTTPStatus: targetStatus}, fmt.Errorf("Jina Reader returned no readable content")
	}
	finalURL := target
	if candidate, err := validateFetchURL(decoded.Data.URL); err == nil {
		finalURL = candidate
	}
	return fetchedDocument{
		finalURL: finalURL, title: decoded.Data.Title, excerpt: decoded.Data.Description,
		contentType: "text/markdown", content: content, responseSize: len(raw),
	}, FetchAttempt{Method: FetchMethodJinaReader, Outcome: FetchAttemptSuccess, HTTPStatus: targetStatus}, nil
}

func (c *Client) fetchWithBrowser(ctx context.Context, target *url.URL) (fetchedDocument, FetchAttempt, error) {
	if c.browserRenderer == nil {
		return fetchedDocument{}, FetchAttempt{Method: FetchMethodBrowser, Outcome: FetchAttemptProviderUnavailable}, fmt.Errorf("browser renderer is unavailable")
	}
	page, err := c.browserRenderer.Render(ctx, target)
	if err != nil {
		att := FetchAttempt{Method: FetchMethodBrowser}
		if ctx.Err() == nil {
			att.Outcome = FetchAttemptProviderUnavailable
		}
		return fetchedDocument{}, att, err
	}
	status := page.HTTPStatus
	if status == 0 {
		status = http.StatusOK
	}
	att := FetchAttempt{Method: FetchMethodBrowser, HTTPStatus: status}
	if int64(len(page.HTML)) > c.config.FetchMaxResponseBytes {
		return fetchedDocument{}, att, fmt.Errorf("browser-rendered page exceeds %d-byte safety limit", c.config.FetchMaxResponseBytes)
	}
	finalURL := page.FinalURL
	if finalURL == nil {
		finalURL = target
	}
	if len([]rune(finalURL.String())) > maxWebURLChars {
		return fetchedDocument{}, att, fmt.Errorf("final browser page URL exceeds %d-character safety limit", maxWebURLChars)
	}
	challengeStatus := browserStatusIndicatesAccessChallenge(status)
	if (status < http.StatusOK || status >= http.StatusMultipleChoices) && !challengeStatus {
		return fetchedDocument{}, att, fmt.Errorf("browser-rendered page returned HTTP %d", status)
	}
	title, byline, excerpt, content, err := extractReadableMarkdown(page.HTML, finalURL)
	if isLikelyBrowserChallengeDocument(page.HTML) || (challengeStatus && (err != nil || !isSubstantiveBrowserContent(title, content, page.HTML))) {
		msg := browserChallengeMessage
		if page.RenderMode == browserRenderModeStealth {
			msg = "The go-rod/stealth fallback still rendered an access-challenge page. go-rod/stealth 兜底后仍停留在访问验证页面。"
		} else if page.StealthFallbackError != nil {
			msg = "The standard browser rendered an access challenge and the go-rod/stealth fallback failed: " + truncateRunes(page.StealthFallbackError.Error(), 300) + " 普通浏览器遇到访问验证，且 go-rod/stealth 兜底执行失败。"
		}
		att.Outcome, att.Message = FetchAttemptAccessDenied, msg
		return fetchedDocument{}, att, fmt.Errorf("browser-rendered page remained behind an access challenge")
	}
	if err != nil {
		return fetchedDocument{}, att, fmt.Errorf("extract browser-rendered page: %w", err)
	}
	if strings.TrimSpace(content) == "" {
		return fetchedDocument{}, att, fmt.Errorf("browser-rendered page contains no readable text")
	}
	att.Outcome = FetchAttemptSuccess
	switch {
	case challengeStatus && page.RenderMode == browserRenderModeStealth:
		att.Message = "The go-rod/stealth fallback produced a substantive readable document after an access-challenge response. go-rod/stealth 在访问验证响应后成功生成了可读正文。"
	case challengeStatus:
		att.Message = "The browser returned an access-challenge status but produced a substantive readable document. 浏览器导航返回访问验证状态，但最终已生成可信的可读正文。"
	case page.RenderMode == browserRenderModeStealth:
		att.Message = "Rendered with go-rod/stealth after the standard browser attempt was challenged. 普通浏览器遇到验证后，已通过 go-rod/stealth 渲染正文。"
	}
	return fetchedDocument{
		finalURL: finalURL, title: title, byline: byline, excerpt: excerpt,
		contentType: "text/html", content: content, responseSize: len(page.HTML),
	}, att, nil
}

type rodBrowserRenderer struct {
	maxResponseBytes int64
	publicClient     *http.Client
	host             *browser.IsolatedBrowser
	lifecycleMu      sync.RWMutex
	closed           bool
	closeErr         error
}

func newRodBrowserRenderer(maxResponseBytes int64) browserRenderer {
	host, _ := browser.NewIsolatedBrowser(nil, "webaccess", false)
	return &rodBrowserRenderer{maxResponseBytes: maxResponseBytes, publicClient: browser.NewPublicNoRedirectClient(), host: host}
}

func (r *rodBrowserRenderer) Render(ctx context.Context, target *url.URL) (renderedPage, error) {
	r.lifecycleMu.RLock()
	defer r.lifecycleMu.RUnlock()
	if r.closed {
		return renderedPage{}, errors.New("browser renderer is closed")
	}
	root, err := r.host.EnsureStarted(ctx)
	if err != nil {
		return renderedPage{}, err
	}
	stdPage, stdErr := r.renderAttempt(ctx, root, target, browserRenderModeStandard)
	if stdErr == nil && !browserStatusIndicatesAccessChallenge(stdPage.HTTPStatus) && !isLikelyBrowserChallengeDocument(stdPage.HTML) {
		return stdPage, nil
	}
	if err := ctx.Err(); err != nil {
		return renderedPage{}, err
	}
	if stdErr != nil {
		slog.ErrorContext(ctx, fmt.Sprintf("[webaccess] standard Rod render failed; trying stealth url=%s error=%v", browser.SafeURL(target), stdErr))
	} else {
		slog.InfoContext(ctx, fmt.Sprintf("[webaccess] standard Rod render encountered an access challenge; trying stealth url=%s status=%d", browser.SafeURL(target), stdPage.HTTPStatus))
	}
	stealthPage, stealthErr := r.renderAttempt(ctx, root, target, browserRenderModeStealth)
	if stealthErr == nil {
		return stealthPage, nil
	}
	if stdErr != nil {
		return renderedPage{}, fmt.Errorf("standard Rod render failed: %v; go-rod/stealth fallback failed: %w", stdErr, stealthErr)
	}
	stdPage.StealthFallbackError = stealthErr
	return stdPage, nil
}

func (r *rodBrowserRenderer) Close(context.Context) error {
	if r == nil {
		return nil
	}
	r.lifecycleMu.Lock()
	defer r.lifecycleMu.Unlock()
	if r.closed {
		return r.closeErr
	}
	r.closed, r.closeErr = true, r.host.Close()
	if r.publicClient != nil {
		r.publicClient.CloseIdleConnections()
	}
	return r.closeErr
}

func (r *rodBrowserRenderer) renderAttempt(ctx context.Context, root *rod.Browser, target *url.URL, mode browserRenderMode) (renderedPage, error) {
	incognito, err := root.Incognito()
	if err != nil {
		return renderedPage{}, fmt.Errorf("create isolated browser context: %w", err)
	}
	defer func() { _ = incognito.Close() }()

	var basePage *rod.Page
	if mode == browserRenderModeStealth {
		basePage, err = rodstealth.Page(incognito)
	} else {
		basePage, err = incognito.Page(proto.TargetCreateTarget{})
	}
	if err != nil {
		return renderedPage{}, fmt.Errorf("create %s browser page: %w", mode, err)
	}
	defer func() { _ = basePage.Close() }()

	page := basePage.Context(ctx)
	var navMu sync.Mutex
	var navStatus int
	var navURL *url.URL
	router, routerDone, removeHeaders, err := browser.AttachRequestBoundary(ctx, page, browser.RequestPolicy{
		Client: r.publicClient, BlockImages: true,
		MaxRequestBytes: browserMaxRequestBytes, MaxResponseBytes: r.maxResponseBytes, LogPrefix: "webaccess",
		OnNavigation: func(code int, u *url.URL) {
			navMu.Lock()
			navStatus = code
			if u != nil {
				cp := *u
				navURL = &cp
			}
			navMu.Unlock()
		},
	})
	if err != nil {
		return renderedPage{}, err
	}
	defer removeHeaders()
	defer func() {
		if stopErr := router.Stop(); stopErr != nil && ctx.Err() == nil {
			slog.InfoContext(ctx, fmt.Sprintf("[webaccess] stop browser request router: %v", stopErr))
		}
		<-routerDone
	}()

	slog.InfoContext(ctx, fmt.Sprintf("[webaccess] rendering public page with Rod mode=%s url=%s", mode, browser.SafeURL(target)))
	waitNav := page.WaitNavigation(proto.PageLifecycleEventNameDOMContentLoaded)
	if err := page.Navigate(target.String()); err != nil {
		return renderedPage{}, fmt.Errorf("navigate browser page: %w", err)
	}
	waitNav()
	if err := ctx.Err(); err != nil {
		return renderedPage{}, err
	}
	if err := page.WaitDOMStable(browserStableWindow, browserStableDOMDifference); err != nil {
		return renderedPage{}, fmt.Errorf("wait for browser page DOM stability: %w", err)
	}
	html, err := page.HTML()
	if err != nil {
		return renderedPage{}, fmt.Errorf("read browser page HTML: %w", err)
	}
	info, err := page.Info()
	if err != nil {
		return renderedPage{}, fmt.Errorf("read browser page metadata: %w", err)
	}
	finalURL := target
	if parsed, err := validateFetchURL(info.URL); err == nil {
		finalURL = parsed
	}
	navMu.Lock()
	statusCode, observedURL := navStatus, navURL
	navMu.Unlock()
	if observedURL != nil {
		finalURL = observedURL
	}
	if statusCode == 0 {
		statusCode = http.StatusOK
	}
	return renderedPage{FinalURL: finalURL, HTML: html, HTTPStatus: statusCode, RenderMode: mode}, nil
}

func isFetchFallbackOutcome(o FetchAttemptOutcome) bool {
	return o == FetchAttemptJavaScriptRequired || o == FetchAttemptAccessDenied || o == FetchAttemptNetworkError || o == FetchAttemptProviderUnavailable
}

func buildFetchResponse(target *url.URL, req FetchRequest, maxChars int, method FetchMethod, attempts []FetchAttempt, doc fetchedDocument) (FetchResponse, error) {
	chars := []rune(doc.content)
	if req.StartIndex > len(chars) {
		return FetchResponse{}, fmt.Errorf("web fetch start_index %d exceeds content length %d", req.StartIndex, len(chars))
	}
	end := min(req.StartIndex+maxChars, len(chars))
	fragment, truncated := string(chars[req.StartIndex:end]), end < len(chars)
	var nextStart *int
	if truncated {
		n := end
		nextStart = &n
	}
	slog.InfoContext(context.Background(), fmt.Sprintf("[webaccess] fetched public page method=%s final_url=%s response_bytes=%d content_chars=%d returned_chars=%d", method, browser.SafeURL(doc.finalURL), doc.responseSize, len(chars), len([]rune(fragment))))
	return FetchResponse{
		Schema: FetchResponseSchema, Status: FetchStatusSuccess, FetchMethod: method,
		Attempts: append([]FetchAttempt(nil), attempts...), RetryStrategy: FetchRetryNone,
		URL: target.String(), FinalURL: doc.finalURL.String(),
		Title: truncateRunes(strings.TrimSpace(doc.title), 1000), Byline: truncateRunes(strings.TrimSpace(doc.byline), 500),
		Excerpt: truncateRunes(strings.TrimSpace(doc.excerpt), 4000), ContentType: doc.contentType,
		Content: fragment, StartIndex: req.StartIndex, EndIndex: end, TotalChars: len(chars),
		Truncated: truncated, NextStartIndex: nextStart, Warning: untrustedContentWarning,
	}, nil
}

func validateFetchURL(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if len([]rune(raw)) > maxWebURLChars {
		return nil, fmt.Errorf("web fetch URL exceeds %d-character safety limit", maxWebURLChars)
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("parse web fetch URL: %w", err)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return nil, fmt.Errorf("web fetch URL must use http or https")
	}
	if parsed.Hostname() == "" {
		return nil, fmt.Errorf("web fetch URL must include a host")
	}
	if parsed.User != nil {
		return nil, fmt.Errorf("web fetch URL must not include user credentials")
	}
	return parsed, nil
}

func responseMediaType(header string, content []byte) string {
	if mt, _, err := mime.ParseMediaType(header); err == nil && mt != "" && mt != "application/octet-stream" {
		return strings.ToLower(mt)
	}
	return strings.ToLower(strings.TrimSpace(strings.Split(http.DetectContentType(content), ";")[0]))
}

func decodeResponseText(content []byte, contentType string) (string, error) {
	r, err := charset.NewReader(bytes.NewReader(content), contentType)
	if err != nil {
		return "", err
	}
	b, err := io.ReadAll(r)
	return string(b), err
}

func extractReadableMarkdown(doc string, pageURL *url.URL) (title, byline, excerpt, markdown string, err error) {
	article, rErr := readability.FromReader(strings.NewReader(doc), pageURL)
	if rErr == nil && article.Node != nil {
		var sb strings.Builder
		if article.RenderHTML(&sb) == nil {
			if m, mErr := convertHTMLToMarkdown(sb.String(), pageURL); mErr == nil && strings.TrimSpace(m) != "" {
				return article.Title(), article.Byline(), article.Excerpt(), m, nil
			}
		}
	}
	title, markdown, err = fallbackHTMLToMarkdown(doc, pageURL)
	if err != nil && rErr != nil {
		return "", "", "", "", fmt.Errorf("readability: %v; fallback: %w", rErr, err)
	}
	return title, "", "", markdown, err
}

func fallbackHTMLToMarkdown(doc string, pageURL *url.URL) (string, string, error) {
	parsed, err := goquery.NewDocumentFromReader(strings.NewReader(doc))
	if err != nil {
		return "", "", err
	}
	title := strings.TrimSpace(parsed.Find("title").First().Text())
	sel := parsed.Find("article").First()
	for _, q := range []string{"main, [role='main']", "body"} {
		if sel.Length() == 0 {
			sel = parsed.Find(q).First()
		}
	}
	if sel.Length() == 0 {
		return title, "", fmt.Errorf("HTML document has no body")
	}
	sel.Find("script, style, noscript, svg, canvas, form, button, input, textarea, select").Remove()
	frag, err := sel.Html()
	if err != nil {
		return title, "", err
	}
	m, err := convertHTMLToMarkdown(frag, pageURL)
	return title, m, err
}

func convertHTMLToMarkdown(content string, pageURL *url.URL) (string, error) {
	conv := md.NewConverter("", true, &md.Options{
		HeadingStyle: "atx", CodeBlockStyle: "fenced",
		GetAbsoluteURL: func(_ *goquery.Selection, rawURL, _ string) string {
			ref, err := url.Parse(strings.TrimSpace(rawURL))
			if err != nil {
				return ""
			}
			switch strings.ToLower(ref.Scheme) {
			case "", "http", "https", "mailto", "tel":
				return pageURL.ResolveReference(ref).String()
			default:
				return ""
			}
		},
	})
	out, err := conv.ConvertString(content)
	if err != nil {
		return "", err
	}
	return normalizeFetchedText(out), nil
}

func isLikelyJavaScriptRendered(doc string) bool {
	parsed, err := goquery.NewDocumentFromReader(strings.NewReader(doc))
	if err != nil {
		return false
	}
	scripts := parsed.Find("script").Length()
	parsed.Find("script, style, noscript").Remove()
	return scripts > 3 && len([]rune(strings.TrimSpace(parsed.Find("body").Text()))) < 500
}

func browserStatusIndicatesAccessChallenge(status int) bool {
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusProxyAuthRequired,
		http.StatusTooManyRequests, http.StatusUnavailableForLegalReasons:
		return true
	default:
		return false
	}
}

func isLikelyBrowserChallengeDocument(doc string) bool {
	parsed, err := goquery.NewDocumentFromReader(strings.NewReader(doc))
	if err != nil {
		return false
	}
	hasNode := parsed.Find("meta#zh-zse-ck, script[src*='/zse-ck/'], script[src*='/challenge-platform/'], [id*='captcha'], [class*='g-recaptcha'], [class*='h-captcha'], [class*='geetest']").Length() > 0
	title := strings.ToLower(strings.TrimSpace(parsed.Find("title").First().Text()))
	parsed.Find("script, style, noscript, svg, canvas").Remove()
	visible := strings.ToLower(strings.TrimSpace(parsed.Find("body").Text()))
	if len([]rune(visible)) >= 500 {
		return false
	}
	return hasNode || containsAnyMarker(title, browserChallengeMarks) || containsAnyMarker(visible, browserChallengeMarks)
}

func isSubstantiveBrowserContent(title, content, doc string) bool {
	if len([]rune(strings.TrimSpace(content))) < 300 {
		return false
	}
	if strings.TrimSpace(title) != "" {
		return true
	}
	parsed, err := goquery.NewDocumentFromReader(strings.NewReader(doc))
	return err == nil && (parsed.Find("article, main").Length() > 0 || parsed.Find("p").Length() >= 2)
}

func isStructuredTextMediaType(mt string) bool {
	return mt == "application/json" || mt == "application/xml" || strings.HasSuffix(mt, "+json") || strings.HasSuffix(mt, "+xml")
}

func normalizeStructuredText(content, mt string) string {
	if mt == "application/json" || strings.HasSuffix(mt, "+json") {
		var buf bytes.Buffer
		if raw := json.RawMessage(content); json.Valid(raw) && json.Indent(&buf, raw, "", "  ") == nil {
			return normalizeFetchedText(buf.String())
		}
	}
	return normalizeFetchedText(content)
}

func normalizeFetchedText(content string) string {
	content = strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(content, "\x00", ""), "\r\n", "\n"), "\r", "\n")
	return strings.TrimSpace(content)
}
