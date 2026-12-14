package builtin

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Grep runs ripgrep directly with fixed, safe flags derived from structured
// request parameters (never invoking a shell), and paginates deterministic
// logical entries with a stable continuation cursor.
func (workspace *LocalWorkspace) Grep(ctx context.Context, request GrepRequest) (SearchResult, error) {
	if workspace == nil || workspace.Root() == "" {
		return SearchResult{}, errors.New("grep workspace is not configured")
	}
	request = normalizeGrepRequest(request)
	if request.Pattern == "" {
		return SearchResult{}, errors.New("grep pattern is required")
	}
	switch request.OutputMode {
	case "", "content", "files_with_matches", "count":
	default:
		return SearchResult{}, fmt.Errorf("unsupported grep output_mode %q", request.OutputMode)
	}
	if request.Context < 0 || request.Context > 20 {
		return SearchResult{}, fmt.Errorf("grep context %d must be between 0 and 20", request.Context)
	}
	resolvedPaths, warnings, _, err := workspace.resolveGrepPaths(request.Paths)
	if err != nil {
		return SearchResult{}, err
	}
	args := workspace.buildGrepArgs(request, resolvedPaths)
	fingerprint := grepRequestFingerprint(request)
	cursor, err := decodeGrepCursorFingerprint(request.Cursor, fingerprint)
	if err != nil {
		return SearchResult{}, err
	}

	limits := workspace.Limits()
	limit := request.Limit
	if limit <= 0 {
		limit = limits.DefaultDirectoryItems
	}
	entries := make([]string, 0, min(limit, 64))
	seen := make(map[string]struct{}, min(limit, 64))
	eligible, outputBytes := 0, 0
	truncated, oversizedEntry, cursorStale := false, false, false
	prefix := ""
	prefixVerified := cursor.Offset == 0

	consume := func(entry string) bool {
		entry = normalizeGrepEntry(entry)
		if entry == "" {
			return true
		}
		if _, duplicate := seen[entry]; duplicate {
			return true
		}
		seen[entry] = struct{}{}
		if eligible < cursor.Offset {
			eligible++
			prefix = advanceGrepPrefix(prefix, []string{entry})
			if eligible == cursor.Offset {
				prefixVerified = prefix == cursor.Prefix
				if !prefixVerified {
					cursorStale = true
					return false
				}
			}
			return true
		}
		if len(entries) >= limit {
			truncated = true
			return false
		}
		additional := len(entry)
		if len(entries) > 0 {
			additional++
		}
		if outputBytes+additional > limits.MaxResultBytes {
			oversizedEntry = len(entries) == 0
			truncated = true
			return false
		}
		entries = append(entries, entry)
		outputBytes += additional
		eligible++
		return true
	}

	groupsContext := (request.OutputMode == "" || request.OutputMode == "content") && request.Context > 0
	stopped, err := workspace.runRipgrep(ctx, args, groupsContext, limits.MaxResultBytes, consume)
	if err != nil {
		return SearchResult{}, err
	}
	if cursorStale || !prefixVerified {
		return SearchResult{}, errors.New("grep cursor is stale because preceding results changed; rerun without cursor")
	}
	if stopped {
		truncated = true
	}
	if oversizedEntry {
		return SearchResult{}, fmt.Errorf("grep result block exceeds the %d-byte result limit; reduce context or narrow the search", limits.MaxResultBytes)
	}
	result := SearchResult{Entries: entries, Truncated: truncated, Warnings: warnings}
	if truncated {
		next := grepCursorState{
			Offset: cursor.Offset + len(entries),
			Prefix: advanceGrepPrefix(cursor.Prefix, entries),
		}
		encoded, err := encodeGrepCursorFingerprint(next, fingerprint)
		if err != nil {
			return SearchResult{}, fmt.Errorf("encode grep cursor: %w", err)
		}
		result.NextCursor = encoded
	}
	return result, nil
}

func (workspace *LocalWorkspace) resolveGrepPaths(inputs []string) ([]string, []string, FilesystemReadPlan, error) {
	if len(inputs) == 0 {
		return nil, nil, FilesystemReadPlan{}, nil
	}
	resolved := make([]string, 0, len(inputs))
	seen := make(map[string]struct{}, len(inputs))
	var warnings []string
	var plan FilesystemReadPlan
	for _, raw := range inputs {
		value := strings.TrimSpace(raw)
		if value == "" {
			continue
		}
		target, err := workspace.resolveReadPath(value, true)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				warnings = append(warnings, fmt.Sprintf("skipped missing grep path: %s", filepath.ToSlash(value)))
				continue
			}
			return nil, nil, FilesystemReadPlan{}, err
		}
		execPath := target.relative
		if target.scope == FilesystemScopeExternal {
			execPath = target.absolute
			plan.External = append(plan.External, readGrant(target))
		} else if execPath == "" {
			execPath = "."
		}
		if _, dup := seen[execPath]; dup {
			continue
		}
		seen[execPath] = struct{}{}
		resolved = append(resolved, execPath)
	}
	if len(resolved) == 0 {
		if len(inputs) == 1 {
			return nil, nil, FilesystemReadPlan{}, fmt.Errorf("grep path %q does not exist", inputs[0])
		}
		return nil, nil, FilesystemReadPlan{}, errors.New("none of the requested grep paths exists")
	}
	return resolved, warnings, normalizeFilesystemReadPlan(plan), nil
}

func (workspace *LocalWorkspace) buildGrepArgs(request GrepRequest, resolvedPaths []string) []string {
	args := []string{
		"--no-config", "--no-messages", "--no-require-git",
		"--no-ignore-global", "--no-ignore-parent", "--color=never",
		"--path-separator=/", "--sort=path", "--glob", "!.git/**",
	}
	if request.Hidden {
		args = append(args, "--hidden")
	}
	if !request.Gitignore {
		args = append(args, "--no-ignore")
	}
	if request.IgnoreCase {
		args = append(args, "--ignore-case")
	}
	if request.FixedStrings {
		args = append(args, "--fixed-strings")
	}
	if request.Glob != "" {
		args = append(args, "--glob", request.Glob)
	}
	if request.Type != "" {
		args = append(args, "--type", request.Type)
	}
	switch request.OutputMode {
	case "files_with_matches":
		args = append(args, "--files-with-matches")
	case "count":
		args = append(args, "--count-matches")
	default:
		args = append(args, "--line-number", "--with-filename", "--no-heading")
		if request.Context > 0 {
			args = append(args, "--context", strconv.Itoa(request.Context))
		}
	}
	args = append(args, "--", request.Pattern)
	args = append(args, resolvedPaths...)
	return args
}

func (workspace *LocalWorkspace) runRipgrep(
	ctx context.Context,
	args []string,
	groupsContext bool,
	maxBytes int,
	consume func(string) bool,
) (bool, error) {
	if err := workspace.verifyRootIdentity(); err != nil {
		return false, err
	}
	cmd := exec.CommandContext(ctx, workspace.ripgrepExecutable, args...)
	cmd.Dir = workspace.root
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return false, fmt.Errorf("create grep stdout: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = stdout.Close()
		return false, fmt.Errorf("create grep stderr: %w", err)
	}
	diagnostics := readProcessDiagnostics(stderr, maxBytes)
	if err := cmd.Start(); err != nil {
		_ = stdout.Close()
		_ = stderr.Close()
		<-diagnostics
		return false, fmt.Errorf("start ripgrep: %w", err)
	}

	stopped := false
	var scanErr error
	var block strings.Builder
	stop := func() {
		stopped = true
		_ = cmd.Process.Kill()
	}
	emit := func(entry string) bool {
		if entry == "" {
			return true
		}
		if !consume(entry) {
			stop()
			return false
		}
		return true
	}
	reader := bufio.NewReaderSize(stdout, 64*1024)
	for {
		if err := contextError(ctx); err != nil {
			scanErr = err
			stop()
			break
		}
		line, readErr := reader.ReadString('\n')
		if len(line) > 0 {
			line = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
			if !utf8.ValidString(line) {
				scanErr = errors.New("grep encountered non-UTF-8 output")
				stop()
				break
			}
			if groupsContext {
				if line == "--" {
					if block.Len() > 0 {
						text := block.String()
						block.Reset()
						if !emit(text) {
							break
						}
					}
				} else {
					extra := len(line)
					if block.Len() > 0 {
						extra++
					}
					if block.Len()+extra > maxBytes {
						scanErr = fmt.Errorf("grep context block exceeds the %d-byte result limit; reduce context or narrow the search", maxBytes)
						stop()
						break
					}
					if block.Len() > 0 {
						block.WriteByte('\n')
					}
					block.WriteString(line)
				}
			} else if !emit(line) {
				break
			}
		}
		if readErr != nil {
			if !errors.Is(readErr, io.EOF) {
				scanErr = fmt.Errorf("read grep output: %w", readErr)
				stop()
			}
			break
		}
	}
	if scanErr == nil && !stopped && groupsContext && block.Len() > 0 {
		emit(block.String())
	}
	_ = stdout.Close()
	diagnostic := <-diagnostics
	waitErr := cmd.Wait()
	if scanErr != nil {
		return false, scanErr
	}
	if stopped {
		return true, nil
	}
	if diagnostic.err != nil {
		return false, diagnostic.err
	}
	if waitErr != nil {
		var exitError *exec.ExitError
		if !errors.As(waitErr, &exitError) || exitError.ExitCode() != 1 {
			return false, fmt.Errorf("grep failed: %s", boundedString(diagnostic.content, maxBytes))
		}
	}
	return false, nil
}

func normalizeGrepEntry(entry string) string {
	entry = strings.ReplaceAll(entry, "\r\n", "\n")
	lines := strings.Split(entry, "\n")
	for i, line := range lines {
		lines[i] = strings.TrimPrefix(line, "./")
	}
	return strings.Join(lines, "\n")
}

func normalizeGrepRequest(request GrepRequest) GrepRequest {
	request.Pattern = strings.TrimSpace(request.Pattern)
	request.Glob = strings.TrimSpace(request.Glob)
	request.Type = strings.TrimSpace(request.Type)
	request.OutputMode = strings.ToLower(strings.TrimSpace(request.OutputMode))
	if request.OutputMode == "" {
		request.OutputMode = "content"
	}
	request.Cursor = strings.TrimSpace(request.Cursor)
	cleaned := make([]string, 0, len(request.Paths))
	for _, p := range request.Paths {
		if trimmed := filepath.ToSlash(strings.TrimSpace(p)); trimmed != "" {
			cleaned = append(cleaned, trimmed)
		}
	}
	request.Paths = cleaned
	return request
}
