package skills

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	urlpkg "net/url"
	"strings"

	"denova/internal/hostruntime"
	"denova/internal/publicnet"
)

var skillInstallHTTPClient = newSkillInstallHTTPClient()

func newSkillInstallHTTPClient() *http.Client {
	client := publicnet.NewHTTPClientWithProxy(hostruntime.NewHTTPProxy())
	client.CheckRedirect = skillInstallRedirectPolicy
	return client
}

func skillInstallRedirectPolicy(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return fmt.Errorf("remote Skill archive redirect limit exceeded")
	}
	return validateSkillArchiveURL(req.URL)
}

func validateSkillArchiveURL(parsed *urlpkg.URL) error {
	if parsed == nil || parsed.Scheme != "https" || parsed.Hostname() == "" {
		return fmt.Errorf("remote Skill archive URL must be an absolute https:// URL")
	}
	if parsed.User != nil {
		return fmt.Errorf("remote Skill archive URL must not contain user credentials")
	}
	return nil
}

// DownloadRemoteArchive downloads and validates an HTTPS Skill ZIP archive.
func DownloadRemoteArchive(ctx context.Context, archiveURL string) ([]byte, error) {
	parsed, err := urlpkg.Parse(strings.TrimSpace(archiveURL))
	if err != nil {
		return nil, err
	}
	if err := validateSkillArchiveURL(parsed); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/zip, application/octet-stream, */*")
	req.Header.Set("User-Agent", "denova-skill-installer")
	resp, err := skillInstallHTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("download Remote Skill archive failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("download Remote Skill archive failed: HTTP %d: %s", resp.StatusCode, readSmallResponse(resp.Body))
	}
	if resp.ContentLength > MaxInstallArchiveBytes {
		return nil, archiveTooLargeError("Remote")
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxInstallArchiveBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > MaxInstallArchiveBytes {
		return nil, archiveTooLargeError("Remote")
	}
	if _, err := zip.NewReader(bytes.NewReader(data), int64(len(data))); err != nil {
		return nil, fmt.Errorf("download Remote Skill archive failed: response is not a ZIP archive; use a GitHub repository/tree URL such as owner/repo, or an HTTPS URL that downloads a .zip file directly")
	}
	return data, nil
}

func archiveTooLargeError(sourceLabel string) error {
	return fmt.Errorf("%s Skill archive must be %dMB or smaller", sourceLabel, MaxInstallArchiveBytes/(1024*1024))
}

func readSmallResponse(reader io.Reader) string {
	data, err := io.ReadAll(io.LimitReader(reader, 4096))
	if err != nil {
		return err.Error()
	}
	return strings.TrimSpace(string(data))
}
