package webaccess

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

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
	browserStableWindow        = time.Second
	browserStableDOMDifference = 0.05
	browserMaxRequestBytes     = 1024 * 1024
)

var (
	jinaChallengeMarkers  = []string{"403", "access denied", "blocked", "captcha", "challenge", "forbidden", "robot check", "security verification", "人机验证", "安全验证", "访问被拒绝", "验证码"}
	browserChallengeMarks = []string{"access denied", "just a moment", "verify you are human", "security verification", "安全验证", "人机验证", "访问异常", "请输入验证码"}
	fetchFallbackOutcomes = []string{"javascript_required", "access_denied", "network_error", "provider_unavailable"}
	challengeStatusCodes  = []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusProxyAuthRequired, http.StatusTooManyRequests, http.StatusUnavailableForLegalReasons}
)

type FetchAttempt struct {
	Method     string `json:"method"`
	Outcome    string `json:"outcome"`
	HTTPStatus int    `json:"http_status,omitempty"`
	Message    string `json:"message,omitempty"`
}

type FetchRequest struct {
	URL                  string
	StartIndex, MaxChars int
}

type FetchResponse struct {
	Schema          string         `json:"schema"`
	Status          string         `json:"status"`
	FetchMethod     string         `json:"fetch_method,omitempty"`
	Attempts        []FetchAttempt `json:"attempts"`
	RetryStrategy   string         `json:"retry_strategy"`
	SuggestedAction string         `json:"suggested_action,omitempty"`
	URL             string         `json:"url"`
	FinalURL        string         `json:"final_url"`
	Title           string         `json:"title,omitempty"`
	Byline          string         `json:"byline,omitempty"`
	Excerpt         string         `json:"excerpt,omitempty"`
	ContentType     string         `json:"content_type,omitempty"`
	Content         string         `json:"content,omitempty"`
	StartIndex      int            `json:"start_index,omitempty"`
	EndIndex        int            `json:"end_index,omitempty"`
	TotalChars      int            `json:"total_chars,omitempty"`
	Truncated       bool           `json:"truncated,omitempty"`
	NextStartIndex  *int           `json:"next_start_index,omitempty"`
	Warning         string         `json:"warning,omitempty"`
}

type fetchedDocument struct {
	finalURL                                     *url.URL
	title, byline, excerpt, contentType, content string
	responseSize                                 int
}

type renderedPage struct {
	finalURL                           *url.URL
	html                               string
	httpStatus                         int
	stealth, isChallenge, hasStructure bool
	stealthFallbackError               error
}

func (c *Client) Fetch(ctx context.Context, req FetchRequest) (FetchResponse, error) {
	target, err := validateFetchURL(req.URL)
	if err != nil {
		return FetchResponse{}, err
	}
	if req.StartIndex < 0 {
		return FetchResponse{}, errors.New("web fetch start_index must not be negative")
	}
	maxChars := req.MaxChars
	if maxChars <= 0 || maxChars > c.config.FetchMaxContentChars {
		maxChars = c.config.FetchMaxContentChars
	}

	var attempts []FetchAttempt
	for _, step := range []struct {
		method, errPrefix string
		run               func(context.Context, *url.URL) (fetchedDocument, FetchAttempt, error)
	}{
		{"direct_http", "", c.fetchDirect},
		{"jina_reader", "Jina Reader fallback failed", c.fetchWithJinaReader},
		{"browser", "browser fallback failed", c.fetchWithBrowser},
	} {
		doc, att, err := step.run(ctx, target)
		attempts = append(attempts, att)
		if err == nil {
			return buildFetchResponse(target, req, maxChars, step.method, attempts, doc)
		}
		if step.method != "browser" && slices.Contains(fetchFallbackOutcomes, att.Outcome) {
			continue
		}
		if step.method == "browser" {
			diag := FetchResponse{Schema: FetchResponseSchema, Attempts: attempts, URL: target.String(), FinalURL: target.String()}
			switch att.Outcome {
			case "access_denied":
				diag.Status, diag.RetryStrategy = "blocked", "use_alternate_source"
				diag.SuggestedAction = "Do not retry this URL through the same methods. Use another public source or a user-authorized authenticated source."
				return diag, nil
			case "provider_unavailable":
				diag.Status, diag.RetryStrategy = "providers_unavailable", "wait_or_use_alternate_source"
				diag.SuggestedAction = "Do not immediately retry the same URL. Wait for a hosted or local renderer to become available, or use another public source."
				return diag, nil
			}
		}
		if step.errPrefix != "" {
			return FetchResponse{}, fmt.Errorf("%s: %w", step.errPrefix, err)
		}
		return FetchResponse{}, err
	}
	return FetchResponse{}, errors.New("web fetch failed")
}

func (c *Client) fetchDirect(ctx context.Context, target *url.URL) (fetchedDocument, FetchAttempt, error) {
	slog.InfoContext(ctx, fmt.Sprintf("[webaccess] fetching public page url=%s response_limit_bytes=%d", browser.SafeURL(target), c.config.FetchMaxResponseBytes))
	resp, err := sendHTTPRequest(ctx, c.fetchHTTPClient, http.MethodGet, target.String(), nil, map[string]string{
		"User-Agent": webAccessUserAgent, "Cache-Control": "no-cache", "Upgrade-Insecure-Requests": "1",
		"Accept":          "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,image/apng,*/*;q=0.8",
		"Accept-Language": "en-US,en;q=0.8,zh-CN;q=0.7", "Sec-Fetch-Dest": "document",
		"Sec-Fetch-Mode": "navigate", "Sec-Fetch-Site": "none", "Sec-Fetch-User": "?1",
	})
	if err != nil {
		att := FetchAttempt{Method: "direct_http"}
		if ctx.Err() == nil && !publicnet.IsPolicyError(err) {
			att.Outcome = "network_error"
		}
		return fetchedDocument{}, att, fmt.Errorf("fetch public page: %w", err)
	}
	defer resp.Body.Close()
	att := FetchAttempt{Method: "direct_http", HTTPStatus: resp.StatusCode}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if resp.StatusCode == http.StatusForbidden {
			att.Outcome = "access_denied"
		}
		return fetchedDocument{}, att, fmt.Errorf("web page returned HTTP %d", resp.StatusCode)
	}
	raw, err := browser.ReadBoundedBody(resp, c.config.FetchMaxResponseBytes, "web page response")
	if err != nil {
		return fetchedDocument{}, att, err
	}
	finalURL := target
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL
	}
	if utf8.RuneCountInString(finalURL.String()) > maxWebURLChars {
		return fetchedDocument{}, att, fmt.Errorf("final web page URL exceeds %d-character safety limit", maxWebURLChars)
	}
	ct := resp.Header.Get("Content-Type")
	mediaType := responseMediaType(ct, raw)
	r, err := charset.NewReader(bytes.NewReader(raw), ct)
	var decodedBytes []byte
	if err == nil {
		decodedBytes, err = io.ReadAll(r)
	}
	if err != nil {
		return fetchedDocument{}, att, fmt.Errorf("decode web page text: %w", err)
	}
	decoded := string(decodedBytes)

	var title, byline, excerpt, content string
	isHTML := mediaType == "text/html" || mediaType == "application/xhtml+xml"
	switch {
	case isHTML:
		title, byline, excerpt, content, err = extractReadableMarkdown(decoded, finalURL)
	case mediaType == "text/markdown" || strings.HasSuffix(mediaType, "/markdown"):
		content = normalizeFetchedText(decoded)
	case strings.HasPrefix(mediaType, "text/") || mediaType == "application/json" || mediaType == "application/xml" || strings.HasSuffix(mediaType, "+json") || strings.HasSuffix(mediaType, "+xml"):
		content = normalizeFetchedText(decoded)
		if mediaType == "application/json" || strings.HasSuffix(mediaType, "+json") {
			var buf bytes.Buffer
			if rawJSON := json.RawMessage(decoded); json.Valid(rawJSON) && json.Indent(&buf, rawJSON, "", "  ") == nil {
				content = normalizeFetchedText(buf.String())
			}
		}
	default:
		return fetchedDocument{}, att, fmt.Errorf("unsupported web page content type %q", mediaType)
	}
	if err != nil {
		return fetchedDocument{}, att, fmt.Errorf("extract readable web page: %w", err)
	}
	if strings.TrimSpace(content) == "" {
		if isHTML {
			if parsed, pErr := goquery.NewDocumentFromReader(strings.NewReader(decoded)); pErr == nil {
				scripts := parsed.Find("script").Length()
				parsed.Find("script, style, noscript").Remove()
				if scripts > 3 && utf8.RuneCountInString(strings.TrimSpace(parsed.Find("body").Text())) < 500 {
					att.Outcome = "javascript_required"
					return fetchedDocument{}, att, errors.New("web page requires JavaScript rendering")
				}
			}
		}
		return fetchedDocument{}, att, errors.New("web page contains no readable text")
	}
	att.Outcome = "success"
	return fetchedDocument{finalURL: finalURL, title: title, byline: byline, excerpt: excerpt, contentType: mediaType, content: content, responseSize: len(raw)}, att, nil
}

func (c *Client) fetchWithJinaReader(ctx context.Context, target *url.URL) (fetchedDocument, FetchAttempt, error) {
	method, endpoint, body := http.MethodGet, defaultJinaReaderBaseURL+target.String(), io.Reader(nil)
	headers := map[string]string{"Accept": "application/json", "X-No-Cache": "true", "User-Agent": webAccessUserAgent}
	if target.Fragment != "" {
		payload, err := json.Marshal(map[string]string{"url": target.String()})
		if err != nil {
			return fetchedDocument{}, FetchAttempt{Method: "jina_reader"}, fmt.Errorf("encode Jina Reader request: %w", err)
		}
		method, endpoint, body = http.MethodPost, defaultJinaReaderBaseURL, bytes.NewReader(payload)
		headers["Content-Type"] = "application/json"
	}
	resp, err := sendHTTPRequest(ctx, c.fetchHTTPClient, method, endpoint, body, headers)
	if err != nil {
		att := FetchAttempt{Method: "jina_reader"}
		if ctx.Err() == nil {
			att.Outcome = "provider_unavailable"
		}
		return fetchedDocument{}, att, fmt.Errorf("request Jina Reader: %w", err)
	}
	defer resp.Body.Close()
	unavail := FetchAttempt{Method: "jina_reader", Outcome: "provider_unavailable", HTTPStatus: resp.StatusCode}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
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
	targetStatus := cmp.Or(decoded.Data.HTTPStatus, http.StatusOK)
	if targetStatus < 200 || targetStatus >= 300 {
		att := FetchAttempt{Method: "jina_reader", HTTPStatus: targetStatus}
		if targetStatus == http.StatusForbidden {
			att.Outcome = "access_denied"
		}
		return fetchedDocument{}, att, fmt.Errorf("Jina Reader target returned HTTP %d", targetStatus)
	}
	if containsAnyMarker(strings.ToLower(strings.TrimSpace(decoded.Data.Warning)), jinaChallengeMarkers) {
		return fetchedDocument{}, FetchAttempt{Method: "jina_reader", Outcome: "access_denied", HTTPStatus: targetStatus}, errors.New("Jina Reader reported a target access challenge")
	}
	content := normalizeFetchedText(decoded.Data.Content)
	if content == "" {
		return fetchedDocument{}, FetchAttempt{Method: "jina_reader", Outcome: "provider_unavailable", HTTPStatus: targetStatus}, errors.New("Jina Reader returned no readable content")
	}
	finalURL := target
	if candidate, err := validateFetchURL(decoded.Data.URL); err == nil {
		finalURL = candidate
	}
	return fetchedDocument{
		finalURL: finalURL, title: decoded.Data.Title, excerpt: decoded.Data.Description,
		contentType: "text/markdown", content: content, responseSize: len(raw),
	}, FetchAttempt{Method: "jina_reader", Outcome: "success", HTTPStatus: targetStatus}, nil
}

func (c *Client) fetchWithBrowser(ctx context.Context, target *url.URL) (fetchedDocument, FetchAttempt, error) {
	if c.browserHost == nil {
		return fetchedDocument{}, FetchAttempt{Method: "browser", Outcome: "provider_unavailable"}, errors.New("browser renderer is unavailable")
	}
	page, err := c.renderWithBrowser(ctx, target)
	if err != nil {
		att := FetchAttempt{Method: "browser"}
		if ctx.Err() == nil {
			att.Outcome = "provider_unavailable"
		}
		return fetchedDocument{}, att, err
	}
	status := cmp.Or(page.httpStatus, http.StatusOK)
	att := FetchAttempt{Method: "browser", HTTPStatus: status}
	if int64(len(page.html)) > c.config.FetchMaxResponseBytes {
		return fetchedDocument{}, att, fmt.Errorf("browser-rendered page exceeds %d-byte safety limit", c.config.FetchMaxResponseBytes)
	}
	finalURL := page.finalURL
	if finalURL == nil {
		finalURL = target
	}
	if utf8.RuneCountInString(finalURL.String()) > maxWebURLChars {
		return fetchedDocument{}, att, fmt.Errorf("final browser page URL exceeds %d-character safety limit", maxWebURLChars)
	}
	challengeStatus := slices.Contains(challengeStatusCodes, status)
	if (status < 200 || status >= 300) && !challengeStatus {
		return fetchedDocument{}, att, fmt.Errorf("browser-rendered page returned HTTP %d", status)
	}
	title, byline, excerpt, content, err := extractReadableMarkdown(page.html, finalURL)
	substantive := err == nil && utf8.RuneCountInString(strings.TrimSpace(content)) >= 300 && (strings.TrimSpace(title) != "" || page.hasStructure)
	if page.isChallenge || (challengeStatus && !substantive) {
		att.Outcome, att.Message = "access_denied", "The browser rendered an access-challenge page."
		if page.stealth {
			att.Message = "The stealth browser fallback still rendered an access-challenge page."
		} else if page.stealthFallbackError != nil {
			att.Message = "The standard browser rendered an access challenge and the stealth fallback failed: " + truncateRunes(page.stealthFallbackError.Error(), 300)
		}
		return fetchedDocument{}, att, errors.New("browser-rendered page remained behind an access challenge")
	}
	if err != nil {
		return fetchedDocument{}, att, fmt.Errorf("extract browser-rendered page: %w", err)
	}
	if strings.TrimSpace(content) == "" {
		return fetchedDocument{}, att, errors.New("browser-rendered page contains no readable text")
	}
	att.Outcome = "success"
	switch {
	case challengeStatus && page.stealth:
		att.Message = "The stealth browser fallback produced a substantive readable document after an access-challenge response."
	case challengeStatus:
		att.Message = "The browser returned an access-challenge status but produced a substantive readable document."
	case page.stealth:
		att.Message = "Rendered with the stealth browser fallback after the standard browser attempt was challenged."
	}
	return fetchedDocument{finalURL: finalURL, title: title, byline: byline, excerpt: excerpt, contentType: "text/html", content: content, responseSize: len(page.html)}, att, nil
}

func (c *Client) renderWithBrowser(ctx context.Context, target *url.URL) (renderedPage, error) {
	c.renderMu.RLock()
	defer c.renderMu.RUnlock()
	if c.closed {
		return renderedPage{}, errors.New("browser renderer is closed")
	}
	root, err := c.browserHost.EnsureStarted(ctx)
	if err != nil {
		return renderedPage{}, err
	}
	stdPage, stdErr := c.renderAttempt(ctx, root, target, false)
	if stdErr == nil && !slices.Contains(challengeStatusCodes, stdPage.httpStatus) && !stdPage.isChallenge {
		return stdPage, nil
	}
	if err := ctx.Err(); err != nil {
		return renderedPage{}, err
	}
	if stdErr != nil {
		slog.ErrorContext(ctx, fmt.Sprintf("[webaccess] standard Rod render failed; trying stealth url=%s error=%v", browser.SafeURL(target), stdErr))
	} else {
		slog.InfoContext(ctx, fmt.Sprintf("[webaccess] standard Rod render encountered an access challenge; trying stealth url=%s status=%d", browser.SafeURL(target), stdPage.httpStatus))
	}
	stealthPage, stealthErr := c.renderAttempt(ctx, root, target, true)
	if stealthErr == nil {
		return stealthPage, nil
	}
	if stdErr != nil {
		return renderedPage{}, fmt.Errorf("standard Rod render failed: %v; stealth fallback failed: %w", stdErr, stealthErr)
	}
	stdPage.stealthFallbackError = stealthErr
	return stdPage, nil
}

func (c *Client) renderAttempt(ctx context.Context, root *rod.Browser, target *url.URL, stealth bool) (renderedPage, error) {
	incognito, err := root.Incognito()
	if err != nil {
		return renderedPage{}, fmt.Errorf("create isolated browser context: %w", err)
	}
	defer func() { _ = incognito.Close() }()

	mode, basePage := "standard", (*rod.Page)(nil)
	if stealth {
		mode = "stealth"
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
	cleanupBoundary, err := browser.AttachRequestBoundary(ctx, page, browser.RequestPolicy{
		Client: c.browserClient, BlockImages: true,
		MaxRequestBytes: browserMaxRequestBytes, MaxResponseBytes: c.config.FetchMaxResponseBytes, LogPrefix: "webaccess",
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
	defer func() {
		if stopErr := cleanupBoundary(); stopErr != nil && ctx.Err() == nil {
			slog.InfoContext(ctx, fmt.Sprintf("[webaccess] stop browser request router: %v", stopErr))
		}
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
	isChallenge, hasStructure := inspectBrowserHTML(html)
	return renderedPage{finalURL: finalURL, html: html, httpStatus: cmp.Or(statusCode, http.StatusOK), stealth: stealth, isChallenge: isChallenge, hasStructure: hasStructure}, nil
}

func buildFetchResponse(target *url.URL, req FetchRequest, maxChars int, method string, attempts []FetchAttempt, doc fetchedDocument) (FetchResponse, error) {
	chars := []rune(doc.content)
	if req.StartIndex > len(chars) {
		return FetchResponse{}, fmt.Errorf("web fetch start_index %d exceeds content length %d", req.StartIndex, len(chars))
	}
	end := min(req.StartIndex+maxChars, len(chars))
	fragment, truncated := string(chars[req.StartIndex:end]), end < len(chars)
	var nextStart *int
	if truncated {
		nextStart = &end
	}
	slog.InfoContext(context.Background(), fmt.Sprintf("[webaccess] fetched public page method=%s final_url=%s response_bytes=%d content_chars=%d returned_chars=%d", method, browser.SafeURL(doc.finalURL), doc.responseSize, len(chars), utf8.RuneCountInString(fragment)))
	return FetchResponse{
		Schema: FetchResponseSchema, Status: "success", FetchMethod: method,
		Attempts: append([]FetchAttempt(nil), attempts...), RetryStrategy: "none",
		URL: target.String(), FinalURL: doc.finalURL.String(),
		Title: truncateRunes(strings.TrimSpace(doc.title), 1000), Byline: truncateRunes(strings.TrimSpace(doc.byline), 500),
		Excerpt: truncateRunes(strings.TrimSpace(doc.excerpt), 4000), ContentType: doc.contentType,
		Content: fragment, StartIndex: req.StartIndex, EndIndex: end, TotalChars: len(chars),
		Truncated: truncated, NextStartIndex: nextStart, Warning: untrustedContentWarning,
	}, nil
}

func validateFetchURL(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if utf8.RuneCountInString(raw) > maxWebURLChars {
		return nil, fmt.Errorf("web fetch URL exceeds %d-character safety limit", maxWebURLChars)
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("parse web fetch URL: %w", err)
	}
	if (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" || parsed.User != nil {
		return nil, errors.New("web fetch URL must be an http(s) URL with a host and no user credentials")
	}
	return parsed, nil
}

func responseMediaType(header string, content []byte) string {
	if mt, _, err := mime.ParseMediaType(header); err == nil && mt != "" && mt != "application/octet-stream" {
		return strings.ToLower(mt)
	}
	return strings.ToLower(strings.TrimSpace(strings.Split(http.DetectContentType(content), ";")[0]))
}

func extractReadableMarkdown(doc string, pageURL *url.URL) (title, byline, excerpt, markdown string, err error) {
	toMD := func(content string) (string, error) {
		conv := md.NewConverter("", true, &md.Options{
			HeadingStyle: "atx", CodeBlockStyle: "fenced",
			GetAbsoluteURL: func(_ *goquery.Selection, rawURL, _ string) string {
				if ref, err := url.Parse(strings.TrimSpace(rawURL)); err == nil {
					switch strings.ToLower(ref.Scheme) {
					case "", "http", "https", "mailto", "tel":
						return pageURL.ResolveReference(ref).String()
					}
				}
				return ""
			},
		})
		out, err := conv.ConvertString(content)
		if err != nil {
			return "", err
		}
		return normalizeFetchedText(out), nil
	}
	article, rErr := readability.FromReader(strings.NewReader(doc), pageURL)
	if rErr == nil && article.Node != nil {
		var sb strings.Builder
		if article.RenderHTML(&sb) == nil {
			if m, mErr := toMD(sb.String()); mErr == nil && strings.TrimSpace(m) != "" {
				return article.Title(), article.Byline(), article.Excerpt(), m, nil
			}
		}
	}
	parsed, err := goquery.NewDocumentFromReader(strings.NewReader(doc))
	if err == nil {
		title = strings.TrimSpace(parsed.Find("title").First().Text())
		sel := parsed.Find("article").First()
		for _, q := range []string{"main, [role='main']", "body"} {
			if sel.Length() == 0 {
				sel = parsed.Find(q).First()
			}
		}
		if sel.Length() == 0 {
			err = errors.New("HTML document has no body")
		} else {
			sel.Find("script, style, noscript, svg, canvas, form, button, input, textarea, select").Remove()
			if frag, hErr := sel.Html(); hErr != nil {
				err = hErr
			} else {
				markdown, err = toMD(frag)
			}
		}
	}
	if err != nil && rErr != nil {
		return "", "", "", "", fmt.Errorf("readability: %v; fallback: %w", rErr, err)
	}
	return title, "", "", markdown, err
}

func inspectBrowserHTML(doc string) (isChallenge, hasStructure bool) {
	parsed, err := goquery.NewDocumentFromReader(strings.NewReader(doc))
	if err != nil {
		return false, false
	}
	hasStructure = parsed.Find("article, main").Length() > 0 || parsed.Find("p").Length() >= 2
	hasNode := parsed.Find("meta#zh-zse-ck, script[src*='/zse-ck/'], script[src*='/challenge-platform/'], [id*='captcha'], [class*='g-recaptcha'], [class*='h-captcha'], [class*='geetest']").Length() > 0
	title := strings.ToLower(strings.TrimSpace(parsed.Find("title").First().Text()))
	parsed.Find("script, style, noscript, svg, canvas").Remove()
	visible := strings.ToLower(strings.TrimSpace(parsed.Find("body").Text()))
	if utf8.RuneCountInString(visible) >= 500 {
		return false, hasStructure
	}
	return hasNode || containsAnyMarker(title, browserChallengeMarks) || containsAnyMarker(visible, browserChallengeMarks), hasStructure
}

func normalizeFetchedText(content string) string {
	return strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(content, "\x00", ""), "\r\n", "\n"), "\r", "\n"))
}
