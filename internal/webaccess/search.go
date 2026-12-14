package webaccess

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/PuerkitoBio/goquery"

	"denova/config"
	"denova/internal/browser"
)

const (
	maxSearchQueryChars       = 4096
	maxSearchTitleChars       = 500
	maxSearchSummaryChars     = 2000
	maxWebURLChars            = 8192
	maxSearchDocumentBytes    = 4 * 1024 * 1024
	maxSearchAPIResponseBytes = 2 * 1024 * 1024
)

type searchProvider interface {
	Name() string
	Search(context.Context, providerSearchRequest) ([]SearchResult, error)
}

type providerSearchRequest struct {
	Query, TimeRange string
	MaxResults       int
}

type searchOutcome struct {
	index    int
	provider string
	results  []SearchResult
	warnings []error
	err      error
}

func (c *Client) Search(ctx context.Context, req SearchRequest) (SearchResponse, error) {
	if err := ctx.Err(); err != nil {
		return SearchResponse{}, err
	}
	if c.searchConfigError != nil && !c.legacySearchFallback {
		return SearchResponse{}, c.searchConfigError
	}
	query := strings.TrimSpace(req.Query)
	if query == "" {
		return SearchResponse{}, searchError("invalid_request", "Web search query is required.")
	}
	if len([]rune(query)) > maxSearchQueryChars {
		return SearchResponse{}, searchError("invalid_request", "Web search query exceeds the 4096-character safety limit.")
	}
	timeRange, err := normalizeTimeRange(req.TimeRange)
	if err != nil {
		return SearchResponse{}, searchError("invalid_request", err.Error())
	}
	maxResults := req.MaxResults
	if maxResults <= 0 || maxResults > c.config.SearchMaxResults {
		maxResults = c.config.SearchMaxResults
	}
	pReq := providerSearchRequest{Query: query, TimeRange: timeRange, MaxResults: maxResults}

	var failures []error
	if c.searchConfigError != nil {
		failures = append(failures, c.searchConfigError)
		slog.WarnContext(ctx, "[webaccess] legacy search configuration failed; trying free fallbacks", "code", SearchErrorCode(c.searchConfigError))
	}
	hadReachable := false
	if c.primaryProvider != nil {
		started := time.Now()
		out := runSearchProviderWithin(ctx, c.primaryProvider, pReq, c.config.SearchProviderTimeout)
		if err := ctx.Err(); err != nil {
			return SearchResponse{}, err
		}
		failures = append(failures, out.warnings...)
		if out.err == nil {
			slog.InfoContext(ctx, "[webaccess] search completed", "provider", out.provider, "results", len(out.results), "elapsed_ms", time.Since(started).Milliseconds())
			hadReachable = true
			if len(out.results) > 0 {
				return successfulSearchResponse(query, out.provider, out.results, maxResults, nil), nil
			}
			if !c.legacySearchFallback {
				return emptySearchResponse(query, out.provider, nil), nil
			}
			slog.WarnContext(ctx, fmt.Sprintf("[webaccess] search provider=%s returned no usable results; trying free fallbacks", out.provider))
		} else {
			if c.config.SearchFallback != ProviderBuiltin || (!c.legacySearchFallback && !canFallbackAfter(out.err)) {
				slog.ErrorContext(ctx, "[webaccess] search failed", "provider", out.provider, "code", SearchErrorCode(out.err))
				return SearchResponse{}, out.err
			}
			failures = append(failures, out.err)
			slog.ErrorContext(ctx, fmt.Sprintf("[webaccess] search provider=%s failed; trying free fallbacks: %v", out.provider, out.err))
		}
	}

	out, fbReachable, fbFailures := combineSearchProviders(ctx, c.fallbackProviders, pReq, c.config.SearchProviderTimeout)
	hadReachable = hadReachable || fbReachable
	failures = append(failures, fbFailures...)
	if len(out.results) > 0 {
		return successfulSearchResponse(query, out.provider, out.results, maxResults, failures), nil
	}
	if err := ctx.Err(); err != nil {
		return SearchResponse{}, err
	}
	if hadReachable {
		return emptySearchResponse(query, c.config.SearchProvider, failures), nil
	}
	if len(failures) == 0 {
		failures = append(failures, fmt.Errorf("web search has no configured providers"))
	}
	return SearchResponse{
		Schema: SearchResponseSchema, Query: query, Status: SearchStatusProvidersUnavailable,
		Message: "All web search providers are unavailable.", Warnings: searchWarningMessages(failures),
		RetryStrategy:   SearchRetryWaitOrReconfigure,
		SuggestedAction: "Do not immediately repeat the same query. Wait before retrying, verify the search configuration, or continue from a known URL with web_fetch.",
	}, nil
}

func emptySearchResponse(query, provider string, failures []error) SearchResponse {
	return SearchResponse{
		Schema: SearchResponseSchema, Query: query, Provider: provider, Status: SearchStatusNoResults,
		Message: "No usable web search results were found.", Warnings: searchWarningMessages(failures),
		RetryStrategy:   SearchRetryChangeQuery,
		SuggestedAction: "Do not immediately repeat the same query. Change the keywords, remove overly narrow qualifiers, or use a known URL with web_fetch.",
	}
}

func successfulSearchResponse(query, provider string, results []SearchResult, maximum int, warnings []error) SearchResponse {
	results = sanitizeSearchResults(results, provider, maximum)
	return SearchResponse{
		Schema: SearchResponseSchema, Query: query, Status: SearchStatusSuccess, Provider: provider,
		Message: fmt.Sprintf("Found %d result(s) via %s.", len(results), provider),
		Results: results, Warnings: searchWarningMessages(warnings), RetryStrategy: SearchRetryNone,
	}
}

func searchWarningMessages(warnings []error) []string {
	msgs := make([]string, 0, len(warnings))
	for _, w := range warnings {
		if w != nil {
			msgs = append(msgs, truncateRunes(w.Error(), 500))
		}
	}
	return msgs
}

func combineSearchProviders(ctx context.Context, providers []searchProvider, req providerSearchRequest, timeout time.Duration) (searchOutcome, bool, []error) {
	if len(providers) == 0 {
		return searchOutcome{}, false, nil
	}
	searchCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	outcomes := make(chan searchOutcome, len(providers))
	for idx, p := range providers {
		idx, p := idx, p
		go func() {
			out := searchOutcome{index: idx, provider: "unknown"}
			defer func() {
				if rec := recover(); rec != nil {
					out.results, out.err = nil, fmt.Errorf("search provider %s goroutine panicked: %v", out.provider, rec)
					slog.ErrorContext(ctx, fmt.Sprintf("[webaccess] recovered fallback search provider=%s goroutine panic: %v", out.provider, rec))
				}
				outcomes <- out
			}()
			out = runSearchProviderWithin(searchCtx, p, req, timeout)
			out.index = idx
		}()
	}

	hadReachable := false
	failures := make([]error, 0, len(providers))
	ordered := make([]searchOutcome, len(providers))
	for range providers {
		var out searchOutcome
		select {
		case out = <-outcomes:
		case <-ctx.Done():
			return searchOutcome{}, hadReachable, append(failures, ctx.Err())
		}
		failures = append(failures, out.warnings...)
		if out.err != nil {
			failures = append(failures, out.err)
			slog.ErrorContext(ctx, fmt.Sprintf("[webaccess] fallback search provider=%s failed: %v", out.provider, out.err))
			continue
		}
		hadReachable = true
		out.results = sanitizeSearchResults(out.results, out.provider, req.MaxResults)
		if len(out.results) == 0 {
			slog.WarnContext(ctx, fmt.Sprintf("[webaccess] fallback search provider=%s returned no usable results", out.provider))
			continue
		}
		slog.WarnContext(ctx, fmt.Sprintf("[webaccess] fallback search provider=%s returned %d result(s)", out.provider, len(out.results)))
		ordered[out.index] = out
	}
	var names []string
	var sets [][]SearchResult
	for _, out := range ordered {
		if len(out.results) > 0 {
			names = append(names, out.provider)
			sets = append(sets, out.results)
		}
	}
	return searchOutcome{provider: strings.Join(names, "+"), results: interleaveSearchResults(sets, req.MaxResults)}, hadReachable, failures
}

func runSearchProviderWithin(ctx context.Context, p searchProvider, req providerSearchRequest, timeout time.Duration) searchOutcome {
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	return runSearchProvider(ctx, p, req)
}

func runSearchProvider(ctx context.Context, p searchProvider, req providerSearchRequest) (out searchOutcome) {
	out.provider = "unknown"
	defer func() {
		if rec := recover(); rec != nil {
			out.results, out.err = nil, fmt.Errorf("search provider %s panicked: %v", out.provider, rec)
			slog.ErrorContext(ctx, fmt.Sprintf("[webaccess] recovered search provider=%s panic: %v", out.provider, rec))
		}
	}()
	if p == nil {
		return searchOutcome{provider: "unknown", err: fmt.Errorf("search provider is nil")}
	}
	out.provider = p.Name()
	results, err := p.Search(ctx, req)
	if err != nil {
		out.err = fmt.Errorf("%s: %w", out.provider, err)
		return out
	}
	out.results = sanitizeSearchResults(results, out.provider, req.MaxResults)
	if out.provider == ProviderBing && len(out.results) > 0 {
		orig := len(out.results)
		out.results = filterSearchResultsByQuery(req.Query, out.results)
		if removed := orig - len(out.results); removed > 0 {
			out.warnings = append(out.warnings, fmt.Errorf("%s: filtered %d of %d result(s) that did not sufficiently match the query", out.provider, removed, orig))
		}
	}
	return out
}

func interleaveSearchResults(sets [][]SearchResult, maximum int) []SearchResult {
	seen, combined := make(map[string]struct{}), make([]SearchResult, 0, maximum)
	for rank := 0; ; rank++ {
		added := false
		for _, results := range sets {
			if rank >= len(results) {
				continue
			}
			added = true
			r := results[rank]
			key := normalizedSearchURL(r.URL)
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			combined = append(combined, r)
			if maximum > 0 && len(combined) >= maximum {
				return combined
			}
		}
		if !added {
			return combined
		}
	}
}

func sanitizeSearchResults(results []SearchResult, provider string, maximum int) []SearchResult {
	seen, out := make(map[string]struct{}, len(results)), make([]SearchResult, 0, len(results))
	for _, r := range results {
		r.Title = truncateRunes(strings.TrimSpace(r.Title), maxSearchTitleChars)
		r.URL = strings.TrimSpace(r.URL)
		r.Summary = truncateRunes(strings.TrimSpace(r.Summary), maxSearchSummaryChars)
		r.PublishedAt = truncateRunes(strings.TrimSpace(r.PublishedAt), 100)
		if r.Title == "" || len([]rune(r.URL)) > maxWebURLChars || !isHTTPURL(r.URL) {
			continue
		}
		key := normalizedSearchURL(r.URL)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		if strings.TrimSpace(r.Provider) == "" {
			r.Provider = provider
		}
		out = append(out, r)
		if maximum > 0 && len(out) >= maximum {
			break
		}
	}
	return out
}

// --- Hosted API search providers (DeepSeek / Perplexity / Tavily) ---

var apiProviderDefaults = map[string][2]string{
	ProviderDeepSeek:   {"https://api.deepseek.com/v1/tools/search", ""},
	ProviderPerplexity: {"https://api.perplexity.ai/search", "web"},
	ProviderTavily:     {"https://api.tavily.com/search", "basic"},
}

type apiSearchProvider struct {
	name, endpoint, apiKey, mode string
	client                       *http.Client
}

func newAPISearchProvider(name string, settings *config.SearchServiceSettings, client *http.Client) *apiSearchProvider {
	secured := *client
	secured.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	def := apiProviderDefaults[name]
	mode := settings.Mode
	if mode == "" {
		mode = def[1]
	}
	return &apiSearchProvider{name: name, endpoint: def[0], apiKey: strings.TrimSpace(settings.APIKey), mode: mode, client: &secured}
}

func (p *apiSearchProvider) Name() string { return p.name }

func (p *apiSearchProvider) Search(ctx context.Context, req providerSearchRequest) ([]SearchResult, error) {
	payload := map[string]any{"query": req.Query}
	switch p.name {
	case ProviderDeepSeek:
		q := req.Query
		if req.TimeRange != "" {
			d := time.Now().UTC()
			switch req.TimeRange {
			case "day":
				d = d.AddDate(0, 0, -1)
			case "week":
				d = d.AddDate(0, 0, -7)
			case "month":
				d = d.AddDate(0, -1, 0)
			case "year":
				d = d.AddDate(-1, 0, 0)
			}
			q += " after:" + d.Format("2006-01-02")
		}
		if utf8.RuneCountInString(q) > 128 {
			return nil, searchError("query_too_long", "DeepSeek search supports at most 128 Unicode characters, including time filters. Shorten the query; a time filter uses 17 characters.")
		}
		payload["query"], payload["count"], payload["need_content"] = q, req.MaxResults, false
	case ProviderPerplexity:
		payload["max_results"], payload["search_type"], payload["max_tokens_per_page"], payload["max_tokens"] = req.MaxResults, p.mode, 1024, req.MaxResults*1024
		if req.TimeRange != "" {
			payload["search_recency_filter"] = req.TimeRange
		}
	case ProviderTavily:
		payload["max_results"], payload["search_depth"] = req.MaxResults, p.mode
		payload["auto_parameters"], payload["include_answer"], payload["include_raw_content"], payload["include_images"], payload["include_published_date"] = false, false, false, false, true
		if req.TimeRange != "" {
			payload["time_range"] = req.TimeRange
		}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Authorization", "Bearer "+p.apiKey)
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")
	resp, err := p.client.Do(httpReq)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, searchError("unavailable", "Search service connection failed. Check connectivity or retry later.")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, searchHTTPError(resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxSearchAPIResponseBytes+1))
	if err != nil {
		return nil, searchError("unavailable", "Search service response could not be read.")
	}
	if len(data) > maxSearchAPIResponseBytes {
		return nil, searchError("invalid_response", "Search service response exceeds the size limit.")
	}
	var decoded struct {
		Results *[]struct {
			Title, URL, Summary, Snippet, Content, Date string
			PublishedDate                               string `json:"published_date"`
		} `json:"results"`
	}
	if err := json.Unmarshal(data, &decoded); err != nil || decoded.Results == nil {
		return nil, searchError("invalid_response", "Search service returned an invalid response.")
	}
	results := make([]SearchResult, 0, len(*decoded.Results))
	for _, it := range *decoded.Results {
		summary, date := it.Snippet, it.Date
		if p.name == ProviderDeepSeek && strings.TrimSpace(it.Summary) != "" {
			summary = it.Summary
		} else if p.name == ProviderTavily {
			summary, date = it.Content, it.PublishedDate
		}
		results = append(results, SearchResult{Title: it.Title, URL: it.URL, Summary: summary, PublishedAt: date, Provider: p.name})
	}
	return results, nil
}

func searchHTTPError(status int) error {
	switch status {
	case 400, 413, 422:
		return searchError("invalid_request", "Search service rejected the query or options. Adjust the query and retry.")
	case 401, 403:
		return searchError("authentication", "Search service authentication failed. Check its API key and permissions.")
	case 402, 432, 433:
		return searchError("quota", "Search service balance or quota is exhausted. Check the service account.")
	case 429:
		return searchError("rate_limit", "Search service rate limit reached. Wait before retrying.")
	case 408, 504:
		return searchError("unavailable", "Search service request timed out.")
	default:
		if status >= 500 {
			return searchError("unavailable", "Search service is temporarily unavailable.")
		}
		return searchError("invalid_response", "Search service returned an unexpected HTTP status.")
	}
}

// --- Built-in HTML/RSS search providers (DuckDuckGo & Bing) ---

type funcSearchProvider struct {
	name string
	fn   func(context.Context, providerSearchRequest) ([]SearchResult, error)
}

func (p *funcSearchProvider) Name() string { return p.name }
func (p *funcSearchProvider) Search(ctx context.Context, req providerSearchRequest) ([]SearchResult, error) {
	return p.fn(ctx, req)
}

var ddgTimeMap = map[string]string{"day": "d", "week": "w", "month": "m", "year": "y"}
var bingTimeMap = map[string]string{"day": `ex1:"ez1"`, "week": `ex1:"ez2"`, "month": `ex1:"ez3"`}

func newDuckDuckGoProvider(client *http.Client) searchProvider {
	return &funcSearchProvider{name: ProviderDuckDuckGo, fn: func(ctx context.Context, req providerSearchRequest) ([]SearchResult, error) {
		v := url.Values{"q": {req.Query}}
		if df, ok := ddgTimeMap[req.TimeRange]; ok {
			v.Set("df", df)
		}
		doc, err := fetchSearchDoc(ctx, client, http.MethodGet, "https://html.duckduckgo.com/html/?"+v.Encode(), nil, map[string]string{"Referer": "https://html.duckduckgo.com/"})
		if err != nil {
			return nil, err
		}
		return sanitizeSearchResults(parseDuckDuckGoResults(string(doc)), ProviderDuckDuckGo, req.MaxResults), nil
	}}
}

func newBingProvider(client *http.Client) searchProvider {
	return &funcSearchProvider{name: ProviderBing, fn: func(ctx context.Context, req providerSearchRequest) ([]SearchResult, error) {
		hdr := map[string]string{"Referer": "https://www.bing.com/"}
		htmlDoc, htmlErr := fetchSearchDoc(ctx, client, http.MethodGet, buildBingSearchURL(req, false), nil, hdr)
		if htmlErr == nil {
			if res := sanitizeSearchResults(parseBingHTMLResults(string(htmlDoc)), ProviderBing, req.MaxResults); len(res) > 0 {
				return res, nil
			}
		}
		rssDoc, rssErr := fetchSearchDoc(ctx, client, http.MethodGet, buildBingSearchURL(req, true), nil, hdr)
		if rssErr != nil {
			if htmlErr != nil {
				return nil, fmt.Errorf("HTML search failed (%v); RSS fallback failed: %w", htmlErr, rssErr)
			}
			return nil, rssErr
		}
		return sanitizeSearchResults(parseBingResults(string(rssDoc)), ProviderBing, req.MaxResults), nil
	}}
}

func buildBingSearchURL(req providerSearchRequest, rss bool) string {
	market, lang := "en-US", "en-US"
	for _, r := range req.Query {
		if unicode.Is(unicode.Han, r) {
			market, lang = "zh-CN", "zh-Hans"
			break
		}
	}
	v := url.Values{"q": {req.Query}, "mkt": {market}, "setlang": {lang}}
	if rss {
		v.Set("format", "rss")
	}
	if market == "zh-CN" {
		v.Set("cc", "cn")
	}
	if f, ok := bingTimeMap[req.TimeRange]; ok {
		v.Set("filters", f)
	}
	return "https://www.bing.com/search?" + v.Encode()
}

func fetchSearchDoc(ctx context.Context, client *http.Client, method, target string, body io.Reader, headers map[string]string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, fmt.Errorf("create search request: %w", err)
	}
	req.Header.Set("User-Agent", webAccessUserAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/rss+xml;q=0.9,application/xml;q=0.9")
	req.Header.Set("Accept-Language", "en-US,en;q=0.8,zh-CN;q=0.7")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("send search request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("search endpoint returned HTTP %d", resp.StatusCode)
	}
	return browser.ReadBoundedBody(resp, maxSearchDocumentBytes, "search response")
}

func parseDuckDuckGoResults(htmlText string) []SearchResult {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(htmlText))
	if err != nil {
		return nil
	}
	var out []SearchResult
	doc.Find(".result").Each(func(_ int, sel *goquery.Selection) {
		link := sel.Find("a.result__a").First()
		href, _ := link.Attr("href")
		if u, err := url.Parse(strings.TrimSpace(href)); err == nil {
			if target := u.Query().Get("uddg"); target != "" {
				href = target
			}
		}
		if title := strings.TrimSpace(link.Text()); title != "" && isHTTPURL(href) {
			out = append(out, SearchResult{Title: title, URL: href, Summary: strings.TrimSpace(sel.Find(".result__snippet").First().Text())})
		}
	})
	return out
}

func parseBingResults(text string) []SearchResult {
	var feed struct {
		Channel struct {
			Items []struct {
				Title       string `xml:"title"`
				Link        string `xml:"link"`
				Description string `xml:"description"`
			} `xml:"item"`
		} `xml:"channel"`
	}
	if xml.Unmarshal([]byte(text), &feed) == nil && len(feed.Channel.Items) > 0 {
		out := make([]SearchResult, 0, len(feed.Channel.Items))
		for _, it := range feed.Channel.Items {
			out = append(out, SearchResult{Title: strings.TrimSpace(it.Title), URL: strings.TrimSpace(it.Link), Summary: strings.TrimSpace(it.Description)})
		}
		return out
	}
	return parseBingHTMLResults(text)
}

func parseBingHTMLResults(htmlText string) []SearchResult {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(htmlText))
	if err != nil {
		return nil
	}
	var out []SearchResult
	doc.Find("li.b_algo").Each(func(_ int, sel *goquery.Selection) {
		link := sel.Find("h2 a").First()
		href, _ := link.Attr("href")
		if title := strings.TrimSpace(link.Text()); title != "" && isHTTPURL(href) {
			out = append(out, SearchResult{Title: title, URL: href, Summary: strings.TrimSpace(sel.Find(".b_caption p, .b_lineclamp4, p").First().Text())})
		}
	})
	return out
}

// --- SearXNG provider ---

var searXNGChallengeMarkers = []string{"making sure you&#39;re not a bot", "making sure you're not a bot", "/.within.website/", "cf-chl-", "captcha"}

type searXNGProvider struct {
	endpoint *url.URL
	client   *http.Client
}

func newSearXNGProvider(baseURL string, client *http.Client) (searchProvider, error) {
	ep, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || ep.Host == "" || (ep.Scheme != "http" && ep.Scheme != "https") {
		return nil, fmt.Errorf("SearXNG base URL must be an absolute HTTP(S) URL")
	}
	ep.RawQuery, ep.Fragment = "", ""
	p := strings.TrimRight(ep.Path, "/")
	if !strings.HasSuffix(p, "/search") && p != "search" {
		p += "/search"
	}
	ep.Path = p
	return &searXNGProvider{endpoint: ep, client: client}, nil
}

func (p *searXNGProvider) Name() string { return ProviderSearXNG }

func (p *searXNGProvider) Search(ctx context.Context, req providerSearchRequest) ([]SearchResult, error) {
	if res, jErr := p.searchJSON(ctx, req); jErr == nil {
		return res, nil
	} else if res, hErr := p.searchHTML(ctx, req); hErr == nil {
		return res, nil
	} else {
		return nil, fmt.Errorf("SearXNG endpoint %s: JSON search failed (%v); HTML form fallback failed: %w", p.endpoint.Redacted(), jErr, hErr)
	}
}

func (p *searXNGProvider) doRequest(ctx context.Context, method, target string, body io.Reader, headers map[string]string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, fmt.Errorf("create SearXNG request: %w", err)
	}
	req.Header.Set("User-Agent", webAccessUserAgent)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("send SearXNG request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, searchHTTPError(resp.StatusCode)
	}
	return browser.ReadBoundedBody(resp, maxSearchDocumentBytes, "SearXNG response")
}

func (p *searXNGProvider) searchJSON(ctx context.Context, req providerSearchRequest) ([]SearchResult, error) {
	ep, vals := *p.endpoint, searXNGSearchValues(req)
	vals.Set("format", "json")
	ep.RawQuery = vals.Encode()
	data, err := p.doRequest(ctx, http.MethodGet, ep.String(), nil, map[string]string{"Accept": "application/json"})
	if err != nil {
		return nil, err
	}
	var payload struct {
		Results []struct {
			URL, Title, Content string
			PublishedDate       string `json:"publishedDate"`
		} `json:"results"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		if results, ok := parseSearXNGHTMLResults(string(data)); ok {
			return sanitizeSearchResults(results, p.Name(), req.MaxResults), nil
		}
		if containsAnyMarker(strings.ToLower(string(data)), searXNGChallengeMarkers) {
			return nil, fmt.Errorf("received an HTML access challenge instead of JSON; this instance is blocking automated search requests")
		}
		return nil, fmt.Errorf("decode SearXNG JSON response: %w", err)
	}
	results := make([]SearchResult, 0, len(payload.Results))
	for _, it := range payload.Results {
		results = append(results, SearchResult{Title: it.Title, URL: it.URL, Summary: it.Content, PublishedAt: it.PublishedDate})
	}
	return sanitizeSearchResults(results, p.Name(), req.MaxResults), nil
}

func (p *searXNGProvider) searchHTML(ctx context.Context, req providerSearchRequest) ([]SearchResult, error) {
	ref := *p.endpoint
	ref.Path, ref.RawQuery, ref.Fragment = strings.TrimSuffix(ref.Path, "/search")+"/", "", ""
	data, err := p.doRequest(ctx, http.MethodPost, p.endpoint.String(), strings.NewReader(searXNGSearchValues(req).Encode()), map[string]string{
		"Accept": "text/html,application/xhtml+xml", "Content-Type": "application/x-www-form-urlencoded", "Referer": ref.String(),
	})
	if err != nil {
		return nil, err
	}
	results, ok := parseSearXNGHTMLResults(string(data))
	if !ok {
		if containsAnyMarker(strings.ToLower(string(data)), searXNGChallengeMarkers) {
			return nil, fmt.Errorf("received an HTML access challenge; this instance is blocking automated search requests")
		}
		return nil, fmt.Errorf("received HTML that is not a recognizable SearXNG results page")
	}
	return sanitizeSearchResults(results, p.Name(), req.MaxResults), nil
}

func searXNGSearchValues(req providerSearchRequest) url.Values {
	v := url.Values{"q": {req.Query}, "language": {"auto"}, "safesearch": {"0"}}
	if req.TimeRange == "day" || req.TimeRange == "month" || req.TimeRange == "year" {
		v.Set("time_range", req.TimeRange)
	}
	return v
}

func parseSearXNGHTMLResults(htmlText string) ([]SearchResult, bool) {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(htmlText))
	if err != nil {
		return nil, false
	}
	isPage := doc.Find("#urls, form#search").Length() > 0
	doc.Find(`meta[name="generator"]`).EachWithBreak(func(_ int, sel *goquery.Selection) bool {
		if c, _ := sel.Attr("content"); strings.Contains(strings.ToLower(c), "searxng") {
			isPage = true
			return false
		}
		return true
	})
	var out []SearchResult
	doc.Find("article.result").Each(func(_ int, sel *goquery.Selection) {
		link := sel.Find("h3 a[href]").First()
		href, _ := link.Attr("href")
		if title := strings.TrimSpace(link.Text()); title != "" && isHTTPURL(href) {
			pub, _ := sel.Find("time.published_date").First().Attr("datetime")
			out = append(out, SearchResult{Title: title, URL: href, Summary: strings.TrimSpace(sel.Find("p.content").First().Text()), PublishedAt: strings.TrimSpace(pub)})
		}
	})
	return out, isPage
}

// --- Coarse relevance filter (used for Bing fallback) & helpers ---

var (
	genericASCIISearchTerms = map[string]struct{}{
		"a": {}, "an": {}, "and": {}, "best": {}, "com": {}, "current": {}, "for": {}, "from": {},
		"in": {}, "latest": {}, "most": {}, "net": {}, "of": {}, "official": {}, "on": {}, "or": {},
		"org": {}, "popular": {}, "site": {}, "the": {}, "to": {}, "top": {}, "trending": {},
		"website": {}, "with": {}, "www": {},
	}
	genericCJKSearchPhrases = []string{"排行榜", "当前", "现在", "最新", "最热", "热门", "排行", "排名", "榜单", "推荐", "官网", "网站"}
)

type searchQueryTerm struct {
	value               string
	exactToken, numeric bool
}

func filterSearchResultsByQuery(query string, results []SearchResult) []SearchResult {
	terms := searchQueryTerms(query)
	if len(terms) == 0 {
		return results
	}
	required := min(3, max((len(terms)+3)/4, 1))
	if len(terms) >= 4 && required < 2 {
		required = 2
	}
	out := make([]SearchResult, 0, len(results))
	for _, r := range results {
		text := strings.ToLower(r.Title + " " + r.Summary + " " + r.URL)
		tokens := searchASCIITokenSet(text)
		matched, hasTopic, matchedTopic := 0, false, false
		for _, t := range terms {
			if !t.numeric {
				hasTopic = true
			}
			_, exact := tokens[t.value]
			if (t.exactToken && exact) || (!t.exactToken && strings.Contains(text, t.value)) {
				matched++
				if !t.numeric {
					matchedTopic = true
				}
			}
		}
		if matched >= required && (!hasTopic || matchedTopic) {
			out = append(out, r)
		}
	}
	return out
}

func isCJK(r rune) bool { return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul) }

func searchQueryTerms(query string) []searchQueryTerm {
	query = strings.ToLower(query)
	for _, phrase := range genericCJKSearchPhrases {
		query = strings.ReplaceAll(query, phrase, " ")
	}
	seen, terms := make(map[string]struct{}), make([]searchQueryTerm, 0, 8)
	add := func(term string, exact bool) {
		term = strings.TrimSpace(term)
		if term == "" {
			return
		}
		if _, g := genericASCIISearchTerms[term]; g {
			return
		}
		key := "text:" + term
		if exact {
			key = "token:" + term
		}
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		numeric := true
		for _, r := range term {
			if !unicode.IsDigit(r) {
				numeric = false
				break
			}
		}
		terms = append(terms, searchQueryTerm{value: term, exactToken: exact, numeric: numeric})
	}
	var ascii, cjk []rune
	flushASCII := func() {
		if len(ascii) > 0 {
			add(string(ascii), true)
			ascii = ascii[:0]
		}
	}
	flushCJK := func() {
		if len(cjk) == 1 {
			add(string(cjk), false)
		} else {
			for i := 0; i+1 < len(cjk); i++ {
				add(string(cjk[i:i+2]), false)
			}
		}
		cjk = cjk[:0]
	}
	for _, r := range query {
		switch {
		case isCJK(r):
			flushASCII()
			cjk = append(cjk, r)
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			flushCJK()
			ascii = append(ascii, r)
		default:
			flushASCII()
			flushCJK()
		}
	}
	flushASCII()
	flushCJK()
	return terms
}

func searchASCIITokenSet(text string) map[string]struct{} {
	tokens := make(map[string]struct{})
	var cur []rune
	for _, r := range text {
		if !isCJK(r) && (unicode.IsLetter(r) || unicode.IsDigit(r)) {
			cur = append(cur, r)
		} else if len(cur) > 0 {
			tokens[string(cur)] = struct{}{}
			cur = cur[:0]
		}
	}
	if len(cur) > 0 {
		tokens[string(cur)] = struct{}{}
	}
	return tokens
}

func truncateRunes(v string, max int) string {
	if max <= 0 {
		return ""
	}
	if r := []rune(v); len(r) > max {
		return string(r[:max])
	}
	return v
}

func isHTTPURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	return err == nil && u.Host != "" && (u.Scheme == "http" || u.Scheme == "https")
}

func normalizedSearchURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	u.Fragment, u.Host, u.Path = "", strings.ToLower(u.Host), strings.TrimRight(u.Path, "/")
	return u.String()
}

func normalizeTimeRange(value string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "":
		return "", nil
	case "d", "day":
		return "day", nil
	case "w", "week":
		return "week", nil
	case "m", "month":
		return "month", nil
	case "y", "year":
		return "year", nil
	default:
		return "", fmt.Errorf("unsupported web search time range %q", value)
	}
}
