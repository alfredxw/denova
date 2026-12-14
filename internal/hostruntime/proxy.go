package hostruntime

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/http/httpproxy"
)

// NewHTTPProxy returns a proxy selector that snapshots the process environment
// layered over host OS system proxy defaults on first use.
func NewHTTPProxy() func(*http.Request) (*url.URL, error) {
	resolve := sync.OnceValue(func() func(*url.URL) (*url.URL, error) {
		return httpProxyFromEnvironment(WithSystemProxy(context.Background(), os.Environ()))
	})
	return func(request *http.Request) (*url.URL, error) {
		return resolve()(request.URL)
	}
}

func httpProxyFromEnvironment(environment []string) func(*url.URL) (*url.URL, error) {
	var cfg httpproxy.Config
	for _, entry := range environment {
		key, value, _ := strings.Cut(entry, "=")
		switch strings.ToUpper(key) {
		case "HTTP_PROXY":
			cfg.HTTPProxy = value
		case "HTTPS_PROXY":
			cfg.HTTPSProxy = value
		case "NO_PROXY":
			cfg.NoProxy = value
		case "REQUEST_METHOD":
			cfg.CGI = value != ""
		}
	}
	slog.Debug("[hostruntime] HTTP proxy policy initialized", "http_proxy_configured", cfg.HTTPProxy != "", "https_proxy_configured", cfg.HTTPSProxy != "")
	return cfg.ProxyFunc()
}

// WithSystemProxy fills GUI-launch proxy defaults from the host OS. Explicit
// process values win, including empty values that disable a system default.
func WithSystemProxy(ctx context.Context, environment []string) []string {
	probe, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	defaults, err := systemProxyEnvironment(probe)
	if err != nil {
		slog.WarnContext(ctx, "[hostruntime] system proxy lookup failed; using inherited environment", "error", err)
	}
	if len(defaults) > 0 {
		slog.InfoContext(ctx, "[hostruntime] applying system proxy defaults; inherited proxy values take precedence")
	}
	return mergeProxyEnvironment(runtime.GOOS, defaults, environment)
}

func mergeProxyEnvironment(platform string, sources ...[]string) []string {
	merged := make(map[string]string)
	for _, source := range sources {
		proxies := make(map[string]string)
		for _, entry := range source {
			key, value, ok := strings.Cut(entry, "=")
			if !ok || key == "" {
				continue
			}
			switch canonical := strings.ToUpper(key); canonical {
			case "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY":
				if _, exists := proxies[canonical]; !exists || key == strings.ToLower(key) {
					proxies[canonical] = value
				}
			default:
				merged[key] = value
			}
		}
		for key, value := range proxies {
			merged[key] = value
			if platform != "windows" {
				merged[strings.ToLower(key)] = value
			}
		}
	}
	return sortedEnvironment(merged)
}

func windowsProxyEnvironment(enabled uint64, server, bypass string) []string {
	if enabled != 1 || strings.TrimSpace(server) == "" {
		return nil
	}
	proxies := make(map[string]string)
	if strings.Contains(server, "=") {
		for entry := range strings.SplitSeq(server, ";") {
			if kind, value, ok := strings.Cut(entry, "="); ok {
				switch strings.ToLower(strings.TrimSpace(kind)) {
				case "http":
					proxies["HTTP_PROXY"] = proxyURL(value, "http")
				case "https":
					proxies["HTTPS_PROXY"] = proxyURL(value, "http")
				case "socks":
					proxies["ALL_PROXY"] = proxyURL(value, "socks5")
				}
			}
		}
	} else {
		proxies["HTTP_PROXY"] = proxyURL(server, "http")
		proxies["HTTPS_PROXY"] = proxies["HTTP_PROXY"]
	}
	return systemProxyValues(proxies, strings.FieldsFunc(bypass, func(r rune) bool { return r == ';' || r == ',' }))
}

func macProxyEnvironment(output string) []string {
	values := make(map[string]string)
	var bypass []string
	inExceptions := false
	for line := range strings.SplitSeq(output, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "ExceptionsList :") {
			inExceptions = true
			continue
		}
		if inExceptions && line == "}" {
			inExceptions = false
			continue
		}
		if key, value, ok := strings.Cut(line, " : "); ok {
			if inExceptions {
				bypass = append(bypass, value)
			} else {
				values[key] = value
			}
		}
	}
	proxies := make(map[string]string)
	for _, entry := range []struct{ prefix, key, scheme string }{{"HTTP", "HTTP_PROXY", "http"}, {"HTTPS", "HTTPS_PROXY", "http"}, {"SOCKS", "ALL_PROXY", "socks5"}} {
		if values[entry.prefix+"Enable"] == "1" && values[entry.prefix+"Proxy"] != "" && values[entry.prefix+"Port"] != "" {
			proxies[entry.key] = proxyURL(net.JoinHostPort(strings.Trim(values[entry.prefix+"Proxy"], "[]"), values[entry.prefix+"Port"]), entry.scheme)
		}
	}
	return systemProxyValues(proxies, bypass)
}

func proxyURL(value, scheme string) string {
	if value = strings.TrimSpace(value); value == "" {
		return ""
	}
	if !strings.Contains(value, "://") {
		value = scheme + "://" + value
	}
	if parsed, err := url.Parse(value); err != nil || parsed.Hostname() == "" {
		return ""
	}
	return value
}

func systemProxyValues(proxies map[string]string, bypass []string) []string {
	for key, value := range proxies {
		if value == "" {
			delete(proxies, key)
		}
	}
	if len(proxies) == 0 {
		return nil
	}
	items := []string{"localhost", "127.0.0.1", "::1"}
	for _, item := range bypass {
		item = strings.TrimSpace(item)
		if item == "<local>" {
			item = ".local"
		}
		if strings.HasPrefix(item, "*.") {
			item = item[1:]
		}
		if item != "" && !slices.Contains(items, item) {
			items = append(items, item)
		}
	}
	proxies["NO_PROXY"] = strings.Join(items, ",")
	return sortedEnvironment(proxies)
}
