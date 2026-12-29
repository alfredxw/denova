package generation

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/big"
	"net/http"
	"net/url"
	"path"
	"slices"
	"sort"
	"strings"
	"time"

	"denova/config"
	"github.com/google/uuid"
)

const (
	comfyUIHistoryPollInterval = 500 * time.Millisecond
	maxComfyUIWorkflowBytes    = 5 << 20

	// DefaultComfyUIHistoryTimeout bounds total wait time for one queued ComfyUI
	// prompt so stalled or dropped jobs cannot poll forever.
	DefaultComfyUIHistoryTimeout = 10 * time.Minute
	// DefaultComfyUIPollRequestTimeout bounds each ComfyUI /history or metadata
	// HTTP request so a stalled connection fails fast instead of hanging.
	DefaultComfyUIPollRequestTimeout = 15 * time.Second
	// DefaultComfyUISubmitTimeout bounds POST /prompt submission to ComfyUI.
	DefaultComfyUISubmitTimeout = 30 * time.Second

	comfyUIWorkflowStatusReady   = "ready"
	comfyUIWorkflowStatusStale   = "stale"
	comfyUIWorkflowStatusNotRun  = "not_run"
	comfyUIWorkflowStatusInvalid = "invalid"
)

type ComfyUIAdapter struct {
	httpClient         *http.Client
	historyTimeout     time.Duration
	pollRequestTimeout time.Duration
	pollInterval       time.Duration
}

func NewComfyUIAdapter(c *http.Client) *ComfyUIAdapter {
	if c == nil {
		c = defaultHTTPClient()
	}
	return &ComfyUIAdapter{
		httpClient:         c,
		historyTimeout:     DefaultComfyUIHistoryTimeout,
		pollRequestTimeout: DefaultComfyUIPollRequestTimeout,
		pollInterval:       comfyUIHistoryPollInterval,
	}
}

func (a *ComfyUIAdapter) effectiveHistoryTimeout() time.Duration {
	if a != nil && a.historyTimeout > 0 {
		return a.historyTimeout
	}
	return DefaultComfyUIHistoryTimeout
}

func (a *ComfyUIAdapter) effectivePollRequestTimeout() time.Duration {
	if a != nil && a.pollRequestTimeout > 0 {
		return a.pollRequestTimeout
	}
	return DefaultComfyUIPollRequestTimeout
}

func (a *ComfyUIAdapter) effectivePollInterval() time.Duration {
	if a != nil && a.pollInterval > 0 {
		return a.pollInterval
	}
	return comfyUIHistoryPollInterval
}

type comfyUIWorkflow map[string]any

type ComfyUIInputCandidate struct {
	NodeID    string `json:"node_id"`
	InputName string `json:"input_name"`
	Label     string `json:"label"`
}

type ComfyUIBindingCandidates struct {
	Prompt []ComfyUIInputCandidate `json:"prompt,omitempty"`
	Count  []ComfyUIInputCandidate `json:"count,omitempty"`
	Width  []ComfyUIInputCandidate `json:"width,omitempty"`
	Height []ComfyUIInputCandidate `json:"height,omitempty"`
}

type ComfyUIWorkflowSummary struct {
	Name       string `json:"name"`
	Path       string `json:"path"`
	WorkflowID string `json:"workflow_id,omitempty"`
	Modified   int64  `json:"modified"`
	Status     string `json:"status"`
	JobID      string `json:"job_id,omitempty"`
	JobTime    int64  `json:"job_time,omitempty"`
	Detail     string `json:"detail,omitempty"`
}

type ComfyUIWorkflowCatalog struct {
	Workflows []ComfyUIWorkflowSummary `json:"workflows"`
}

type ComfyUIWorkflowSnapshot struct {
	ComfyUIWorkflowSummary
	Workflow   string                   `json:"workflow"`
	Bindings   *config.ComfyUIBindings  `json:"bindings,omitempty"`
	Candidates ComfyUIBindingCandidates `json:"candidates"`
}

type comfyUIHistoryEntry struct {
	Outputs map[string]struct {
		Images []struct {
			Filename  string `json:"filename"`
			Subfolder string `json:"subfolder"`
			Type      string `json:"type"`
		} `json:"images"`
	} `json:"outputs"`
	Status struct {
		StatusString string `json:"status_str"`
		Completed    bool   `json:"completed"`
	} `json:"status"`
}

type comfyUIUserFile struct {
	Path     string `json:"path"`
	Modified int64  `json:"modified"`
}

func (a *ComfyUIAdapter) getJSON(ctx context.Context, profile config.ResolvedImageAPIProfile, suffix, escapedSeg string, query url.Values, target any) error {
	ep, err := endpointURL(profile.BaseURL, suffix)
	if err != nil {
		return err
	}
	if escapedSeg != "" {
		ep += "/" + url.PathEscape(escapedSeg)
	}
	if len(query) > 0 {
		ep += "?" + query.Encode()
	}
	return doJSON(ctx, a.httpClient, http.MethodGet, ep, bearerHeaders(profile.APIKey, profile.Headers), nil, target)
}

func (a *ComfyUIAdapter) generate(ctx context.Context, profile config.ResolvedImageAPIProfile, req GenerateRequest) (Result, error) {
	workflow, err := prepareUploadedComfyUIWorkflow(profile.ComfyUI, req)
	if err != nil {
		return Result{}, err
	}
	endpoint, err := endpointURL(profile.BaseURL, "prompt")
	if err != nil {
		return Result{}, err
	}
	var submitted struct {
		PromptID   string         `json:"prompt_id"`
		NodeErrors map[string]any `json:"node_errors"`
	}
	headers := bearerHeaders(profile.APIKey, profile.Headers)
	submitCtx, cancelSubmit := withDefaultTimeout(ctx, DefaultComfyUISubmitTimeout)
	defer cancelSubmit()
	if err := doJSON(submitCtx, a.httpClient, http.MethodPost, endpoint, headers, map[string]any{"prompt": workflow, "client_id": uuid.NewString()}, &submitted); err != nil {
		return Result{}, err
	}
	if strings.TrimSpace(submitted.PromptID) == "" {
		if len(submitted.NodeErrors) > 0 {
			return Result{}, fmt.Errorf("ComfyUI rejected the workflow: %v", submitted.NodeErrors)
		}
		return Result{}, errors.New("ComfyUI response is missing prompt_id")
	}
	entry, err := a.waitForHistory(ctx, profile, submitted.PromptID)
	if err != nil {
		return Result{}, err
	}
	viewEndpoint, err := endpointURL(profile.BaseURL, "view")
	if err != nil {
		return Result{}, err
	}
	result := Result{
		ProfileID: profile.ProfileID, Provider: profile.Provider, Model: profile.Model,
		Created: time.Now().Unix(), Size: req.Size, Quality: req.Quality, OutputFormat: req.OutputFormat,
	}
	for _, id := range slices.Sorted(maps.Keys(entry.Outputs)) {
		for _, ref := range entry.Outputs[id].Images {
			q := url.Values{"filename": {ref.Filename}, "subfolder": {ref.Subfolder}, "type": {ref.Type}}.Encode()
			img, err := downloadImage(ctx, a.httpClient, viewEndpoint+"?"+q, headers, "", strings.TrimPrefix(strings.ToLower(path.Ext(ref.Filename)), "."))
			if err != nil {
				result.Failures = append(result.Failures, Failure{Index: len(result.Images), Code: "invalid_image", Message: err.Error()})
				continue
			}
			result.OutputFormat = cmp.Or(result.OutputFormat, img.Extension)
			result.Images = append(result.Images, img)
		}
	}
	return finalizeImageResult(result, "")
}

func (a *ComfyUIAdapter) waitForHistory(ctx context.Context, profile config.ResolvedImageAPIProfile, promptID string) (comfyUIHistoryEntry, error) {
	timeout := a.effectiveHistoryTimeout()
	waitCtx, cancelWait := withDefaultTimeout(ctx, timeout)
	defer cancelWait()

	ticker := time.NewTicker(a.effectivePollInterval())
	defer ticker.Stop()
	for {
		pollCtx, cancelPoll := withDefaultTimeout(waitCtx, a.effectivePollRequestTimeout())
		var history map[string]comfyUIHistoryEntry
		err := a.getJSON(pollCtx, profile, "history", promptID, nil, &history)
		cancelPoll()
		if err != nil {
			if ctx.Err() == nil && errors.Is(waitCtx.Err(), context.DeadlineExceeded) {
				return comfyUIHistoryEntry{}, fmt.Errorf("ComfyUI job %q timed out after %s: %w", promptID, timeout, context.DeadlineExceeded)
			}
			return comfyUIHistoryEntry{}, err
		}
		if entry, ok := history[promptID]; ok {
			status := strings.ToLower(strings.TrimSpace(entry.Status.StatusString))
			if (entry.Status.Completed && status != "" && status != "success") || status == "error" || status == "failed" {
				return comfyUIHistoryEntry{}, fmt.Errorf("ComfyUI execution failed with status %q", entry.Status.StatusString)
			}
			if entry.Status.Completed {
				return entry, nil
			}
		}
		select {
		case <-waitCtx.Done():
			if ctx.Err() == nil && errors.Is(waitCtx.Err(), context.DeadlineExceeded) {
				return comfyUIHistoryEntry{}, fmt.Errorf("ComfyUI job %q timed out after %s: %w", promptID, timeout, context.DeadlineExceeded)
			}
			return comfyUIHistoryEntry{}, waitCtx.Err()
		case <-ticker.C:
		}
	}
}

func (a *ComfyUIAdapter) DiscoverWorkflows(ctx context.Context, profile config.ResolvedImageAPIProfile) (ComfyUIWorkflowCatalog, error) {
	files, err := a.listSavedWorkflows(ctx, profile)
	if err != nil {
		return ComfyUIWorkflowCatalog{}, err
	}
	workflows := make([]ComfyUIWorkflowSummary, 0, len(files))
	for _, f := range files {
		workflows = append(workflows, a.inspectSavedWorkflow(ctx, profile, f))
	}
	sort.Slice(workflows, func(i, j int) bool { return strings.ToLower(workflows[i].Path) < strings.ToLower(workflows[j].Path) })
	return ComfyUIWorkflowCatalog{Workflows: workflows}, nil
}

func (a *ComfyUIAdapter) LoadWorkflow(ctx context.Context, profile config.ResolvedImageAPIProfile, workflowPath string) (ComfyUIWorkflowSnapshot, error) {
	workflowPath, err := normalizeComfyUIWorkflowPath(workflowPath)
	if err != nil {
		return ComfyUIWorkflowSnapshot{}, err
	}
	files, err := a.listSavedWorkflows(ctx, profile)
	if err != nil {
		return ComfyUIWorkflowSnapshot{}, err
	}
	idx := slices.IndexFunc(files, func(f comfyUIUserFile) bool { return f.Path == workflowPath })
	if idx < 0 {
		return ComfyUIWorkflowSnapshot{}, fmt.Errorf("saved workflow %q was not found", workflowPath)
	}
	summary := a.inspectSavedWorkflow(ctx, profile, files[idx])
	switch summary.Status {
	case comfyUIWorkflowStatusReady:
	case comfyUIWorkflowStatusNotRun:
		return ComfyUIWorkflowSnapshot{}, fmt.Errorf("saved workflow %q has not been run", workflowPath)
	case comfyUIWorkflowStatusStale:
		return ComfyUIWorkflowSnapshot{}, fmt.Errorf("saved workflow %q changed after it was last run", workflowPath)
	default:
		return ComfyUIWorkflowSnapshot{}, fmt.Errorf("saved workflow %q: %s", workflowPath, cmp.Or(summary.Detail, "invalid"))
	}
	var detail struct {
		Workflow struct {
			Prompt json.RawMessage `json:"prompt"`
		} `json:"workflow"`
	}
	if err := a.getJSON(ctx, profile, "api/jobs", summary.JobID, nil, &detail); err != nil {
		return ComfyUIWorkflowSnapshot{}, fmt.Errorf("load ComfyUI job %q: %w", summary.JobID, err)
	}
	wf, err := parseComfyUIWorkflow(detail.Workflow.Prompt)
	if err != nil {
		return ComfyUIWorkflowSnapshot{}, err
	}
	bindings, candidates := analyzeComfyUIBindings(wf)
	return ComfyUIWorkflowSnapshot{
		ComfyUIWorkflowSummary: summary, Workflow: strings.TrimSpace(string(detail.Workflow.Prompt)),
		Bindings: bindings, Candidates: candidates,
	}, nil
}

func (a *ComfyUIAdapter) inspectSavedWorkflow(ctx context.Context, profile config.ResolvedImageAPIProfile, f comfyUIUserFile) ComfyUIWorkflowSummary {
	s := ComfyUIWorkflowSummary{Name: strings.TrimSuffix(path.Base(f.Path), path.Ext(f.Path)), Path: f.Path, Modified: f.Modified, Status: comfyUIWorkflowStatusInvalid}
	var saved struct {
		ID string `json:"id"`
	}
	if err := a.getJSON(ctx, profile, "userdata", path.Join("workflows", f.Path), nil, &saved); err != nil {
		s.Detail = fmt.Errorf("load saved ComfyUI workflow %q: %w", f.Path, err).Error()
		return s
	}
	if s.WorkflowID = strings.TrimSpace(saved.ID); s.WorkflowID == "" {
		s.Detail = "saved workflow is missing id"
		return s
	}
	var resp struct {
		Jobs []struct {
			ID         string `json:"id"`
			CreateTime int64  `json:"create_time"`
		} `json:"jobs"`
	}
	q := url.Values{"sort_by": {"created_at"}, "sort_order": {"desc"}, "limit": {"1"}, "offset": {"0"}, "workflow_id": {s.WorkflowID}}
	if err := a.getJSON(ctx, profile, "api/jobs", "", q, &resp); err != nil {
		s.Detail = fmt.Errorf("find latest ComfyUI job for workflow %q: %w", s.WorkflowID, err).Error()
		return s
	}
	if len(resp.Jobs) == 0 || resp.Jobs[0].ID == "" {
		s.Status = comfyUIWorkflowStatusNotRun
		return s
	}
	s.JobID, s.JobTime, s.Status = resp.Jobs[0].ID, resp.Jobs[0].CreateTime, comfyUIWorkflowStatusReady
	if f.Modified > s.JobTime {
		s.Status = comfyUIWorkflowStatusStale
	}
	return s
}

func (a *ComfyUIAdapter) listSavedWorkflows(ctx context.Context, profile config.ResolvedImageAPIProfile) ([]comfyUIUserFile, error) {
	var files []comfyUIUserFile
	if err := a.getJSON(ctx, profile, "userdata", "", url.Values{"dir": {"workflows"}, "full_info": {"true"}, "recurse": {"true"}}, &files); err != nil {
		var statusErr *imageAPIHTTPError
		if errors.As(err, &statusErr) && statusErr.status == http.StatusNotFound {
			return []comfyUIUserFile{}, nil
		}
		return nil, fmt.Errorf("list saved ComfyUI workflows: %w", err)
	}
	out := make([]comfyUIUserFile, 0, len(files))
	for _, f := range files {
		if norm, err := normalizeComfyUIWorkflowPath(f.Path); err == nil && strings.EqualFold(path.Ext(norm), ".json") {
			f.Path = norm
			out = append(out, f)
		}
	}
	return out, nil
}

func normalizeComfyUIWorkflowPath(value string) (string, error) {
	cleaned := path.Clean(strings.ReplaceAll(strings.TrimSpace(value), "\\", "/"))
	if cleaned == "." || path.IsAbs(cleaned) || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", fmt.Errorf("invalid saved ComfyUI workflow path %q", value)
	}
	return cleaned, nil
}

func prepareUploadedComfyUIWorkflow(settings config.ComfyUIProfileSettings, req GenerateRequest) (comfyUIWorkflow, error) {
	raw := strings.TrimSpace(settings.Workflow)
	if raw == "" {
		return nil, errors.New("ComfyUI API-format workflow is missing")
	}
	wf, err := parseComfyUIWorkflow([]byte(raw))
	if err != nil {
		return nil, err
	}
	width, height := 1024, 1024
	if w, h, ok := parseImageDimensions(req.Size); ok {
		width, height = w, h
	}
	switch settings.WorkflowMode {
	case config.ComfyUIWorkflowRemote:
		b := settings.Bindings
		if b == nil || b.Prompt == nil {
			return nil, errors.New("ComfyUI workflow prompt binding is missing")
		}
		for _, pair := range []struct {
			binding *config.ComfyUIInputBinding
			val     any
		}{{b.Prompt, req.Prompt}, {b.Count, req.N}, {b.Width, width}, {b.Height, height}} {
			if pair.binding == nil {
				continue
			}
			inputs, _ := nodeInputs(wf[pair.binding.NodeID])
			if inputs == nil {
				return nil, fmt.Errorf("ComfyUI binding node %q is missing or invalid", pair.binding.NodeID)
			}
			if _, ok := inputs[pair.binding.InputName]; !ok {
				return nil, fmt.Errorf("ComfyUI binding %s.%s is missing", pair.binding.NodeID, pair.binding.InputName)
			}
			inputs[pair.binding.InputName] = pair.val
		}
	case config.ComfyUIWorkflowAPI:
		if err := injectComfyUIPrompt(wf, req.Prompt); err != nil {
			return nil, err
		}
		for _, rawNode := range wf {
			if inputs, classType := nodeInputs(rawNode); strings.Contains(classType, "LatentImage") {
				setExistingKeys(inputs, map[string]any{"width": width, "height": height, "batch_size": req.N})
			}
		}
	default:
		return nil, fmt.Errorf("unsupported ComfyUI workflow mode %q", settings.WorkflowMode)
	}
	seed, err := rand.Int(rand.Reader, big.NewInt(1<<62))
	if err != nil {
		return nil, fmt.Errorf("create ComfyUI seed: %w", err)
	}
	for _, rawNode := range wf {
		if inputs, classType := nodeInputs(rawNode); strings.Contains(classType, "KSampler") {
			setExistingKeys(inputs, map[string]any{"seed": seed.Int64(), "noise_seed": seed.Int64()})
		}
	}
	return wf, nil
}

func parseComfyUIWorkflow(raw []byte) (comfyUIWorkflow, error) {
	if len(raw) > maxComfyUIWorkflowBytes {
		return nil, fmt.Errorf("ComfyUI workflow exceeds %d bytes", maxComfyUIWorkflowBytes)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var wf comfyUIWorkflow
	if err := dec.Decode(&wf); err != nil {
		return nil, fmt.Errorf("decode ComfyUI workflow: %w", err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return nil, cmp.Or(err, errors.New("workflow contains multiple JSON values"))
	}
	if len(wf) == 0 {
		return nil, errors.New("ComfyUI API-format workflow is empty")
	}
	for id, rawNode := range wf {
		if inputs, classType := nodeInputs(rawNode); classType == "" || inputs == nil {
			return nil, fmt.Errorf("ComfyUI workflow node %q must be an object with class_type and inputs", id)
		}
	}
	return wf, nil
}

func injectComfyUIPrompt(wf comfyUIWorkflow, prompt string) error {
	setText := func(rawNode any) bool {
		inputs, classType := nodeInputs(rawNode)
		if _, ok := inputs["text"]; !ok || !strings.HasPrefix(classType, "CLIPTextEncode") {
			return false
		}
		inputs["text"] = prompt
		return true
	}
	for _, rawNode := range wf {
		if inputs, classType := nodeInputs(rawNode); strings.Contains(classType, "KSampler") {
			if nodeID, ok := linkedNodeID(inputs["positive"]); ok && setText(wf[nodeID]) {
				return nil
			}
		}
	}
	var candidates []any
	for _, id := range slices.Sorted(maps.Keys(wf)) {
		node, _ := wf[id].(map[string]any)
		meta, _ := node["_meta"].(map[string]any)
		title := strings.ToLower(nodeString(meta, "title"))
		if !strings.HasPrefix(nodeString(node, "class_type"), "CLIPTextEncode") || strings.Contains(title, "negative") {
			continue
		}
		if (strings.Contains(title, "positive") || strings.Contains(title, "prompt")) && setText(node) {
			return nil
		}
		candidates = append(candidates, node)
	}
	if len(candidates) == 1 && setText(candidates[0]) {
		return nil
	}
	return errors.New("ComfyUI workflow has no unambiguous writable positive CLIPTextEncode prompt")
}

func analyzeComfyUIBindings(wf comfyUIWorkflow) (*config.ComfyUIBindings, ComfyUIBindingCandidates) {
	positive := map[string]config.ComfyUIInputBinding{}
	geometry := map[string]map[string]config.ComfyUIInputBinding{"width": {}, "height": {}, "batch_size": {}}
	for id, rawNode := range wf {
		inputs, classType := nodeInputs(rawNode)
		if strings.Contains(classType, "KSampler") {
			if startID, ok := linkedNodeID(inputs["positive"]); ok {
				for queue, visited := []string{startID}, map[string]bool{}; len(queue) > 0; {
					cur := queue[0]
					queue = queue[1:]
					if visited[cur] {
						continue
					}
					visited[cur] = true
					ci, _ := nodeInputs(wf[cur])
					for _, name := range []string{"text", "prompt", "positive_prompt"} {
						if _, isStr := ci[name].(string); isStr {
							positive[cur+"\x00"+name] = config.ComfyUIInputBinding{NodeID: cur, InputName: name}
						}
					}
					for _, v := range ci {
						if upID, ok := linkedNodeID(v); ok {
							queue = append(queue, upID)
						}
					}
				}
			}
		}
		for name := range geometry {
			if v, ok := inputs[name]; ok {
				if _, isLink := linkedNodeID(v); !isLink {
					geometry[name][id+"\x00"+name] = config.ComfyUIInputBinding{NodeID: id, InputName: name}
				}
			}
		}
	}
	only := func(m map[string]config.ComfyUIInputBinding) *config.ComfyUIInputBinding {
		if len(m) != 1 {
			return nil
		}
		for _, b := range m {
			return &b
		}
		return nil
	}
	cands := func(m map[string]config.ComfyUIInputBinding) []ComfyUIInputCandidate {
		if len(m) == 0 {
			return nil
		}
		out := make([]ComfyUIInputCandidate, 0, len(m))
		for _, b := range m {
			node, _ := wf[b.NodeID].(map[string]any)
			meta, _ := node["_meta"].(map[string]any)
			out = append(out, ComfyUIInputCandidate{NodeID: b.NodeID, InputName: b.InputName, Label: cmp.Or(nodeString(meta, "title"), nodeString(node, "class_type"))})
		}
		sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Label) < strings.ToLower(out[j].Label) })
		return out
	}
	b := &config.ComfyUIBindings{Prompt: only(positive), Count: only(geometry["batch_size"]), Width: only(geometry["width"]), Height: only(geometry["height"])}
	if b.Prompt == nil && b.Count == nil && b.Width == nil && b.Height == nil {
		b = nil
	}
	return b, ComfyUIBindingCandidates{Prompt: cands(positive), Count: cands(geometry["batch_size"]), Width: cands(geometry["width"]), Height: cands(geometry["height"])}
}

func nodeInputs(raw any) (map[string]any, string) {
	node, ok := raw.(map[string]any)
	if !ok {
		return nil, ""
	}
	inputs, _ := node["inputs"].(map[string]any)
	return inputs, nodeString(node, "class_type")
}

func linkedNodeID(v any) (string, bool) {
	link, ok := v.([]any)
	if !ok || len(link) != 2 {
		return "", false
	}
	id, ok := link[0].(string)
	if !ok {
		return "", false
	}
	switch link[1].(type) {
	case json.Number, float64, int, int64:
		return id, true
	}
	return "", false
}

func setExistingKeys(dst, values map[string]any) {
	for k, v := range values {
		if _, ok := dst[k]; ok {
			dst[k] = v
		}
	}
}

func nodeString(node map[string]any, key string) string {
	v, _ := node[key].(string)
	return strings.TrimSpace(v)
}
