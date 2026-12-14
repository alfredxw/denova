package generation

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strings"
	"time"

	"denova/config"
	"github.com/google/uuid"
)

const (
	comfyUIHistoryPollInterval = 500 * time.Millisecond
	maxComfyUIWorkflowBytes    = 5 << 20

	ComfyUIWorkflowStatusReady   = "ready"
	ComfyUIWorkflowStatusStale   = "stale"
	ComfyUIWorkflowStatusNotRun  = "not_run"
	ComfyUIWorkflowStatusInvalid = "invalid"
)

type ComfyUIAdapter struct{ httpClient *http.Client }

func NewComfyUIAdapter(c *http.Client) *ComfyUIAdapter { return &ComfyUIAdapter{defaultHTTPClient(c)} }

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
		Images []comfyUIImageRef `json:"images"`
	} `json:"outputs"`
	Status struct {
		StatusString string `json:"status_str"`
		Completed    bool   `json:"completed"`
	} `json:"status"`
}

type comfyUIImageRef struct {
	Filename  string `json:"filename"`
	Subfolder string `json:"subfolder"`
	Type      string `json:"type"`
}

type comfyUIUserFile struct {
	Path     string `json:"path"`
	Modified int64  `json:"modified"`
}

type comfyUIJobSummary struct {
	ID         string `json:"id"`
	Status     string `json:"status"`
	CreateTime int64  `json:"create_time"`
	WorkflowID string `json:"workflow_id"`
}

func (a *ComfyUIAdapter) Generate(ctx context.Context, profile config.ResolvedImageAPIProfile, request GenerateRequest) (Result, error) {
	workflow, err := prepareUploadedComfyUIWorkflow(profile.ComfyUI, request)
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
	if err := doJSON(ctx, a.httpClient, http.MethodPost, endpoint, bearerHeaders(profile.APIKey, profile.Headers), map[string]any{
		"prompt": workflow, "client_id": uuid.NewString(),
	}, &submitted); err != nil {
		return Result{}, err
	}
	if strings.TrimSpace(submitted.PromptID) == "" {
		if len(submitted.NodeErrors) > 0 {
			return Result{}, fmt.Errorf("ComfyUI rejected the workflow: %v", submitted.NodeErrors)
		}
		return Result{}, fmt.Errorf("ComfyUI response is missing prompt_id")
	}
	entry, err := a.waitForHistory(ctx, profile, submitted.PromptID)
	if err != nil {
		return Result{}, err
	}
	result := Result{
		ProfileID: profile.ProfileID, Provider: profile.Provider, Model: profile.Model,
		Created: time.Now().Unix(), Size: request.Size, Quality: request.Quality, OutputFormat: request.OutputFormat,
	}
	nodeIDs := make([]string, 0, len(entry.Outputs))
	for id := range entry.Outputs {
		nodeIDs = append(nodeIDs, id)
	}
	sort.Strings(nodeIDs)
	for _, id := range nodeIDs {
		for _, ref := range entry.Outputs[id].Images {
			img, err := a.downloadImage(ctx, profile, ref)
			if err != nil {
				result.Failures = append(result.Failures, Failure{Index: len(result.Images), Code: "invalid_image", Message: err.Error()})
				continue
			}
			result.OutputFormat = firstNonEmptyString(result.OutputFormat, img.Extension)
			result.Images = append(result.Images, img)
		}
	}
	if len(result.Images) == 0 {
		if len(result.Failures) > 0 {
			return Result{}, fmt.Errorf("%w: %s", ErrImageDataMissing, result.Failures[0].Message)
		}
		return Result{}, ErrImageDataMissing
	}
	return result, nil
}

func (a *ComfyUIAdapter) waitForHistory(ctx context.Context, profile config.ResolvedImageAPIProfile, promptID string) (comfyUIHistoryEntry, error) {
	endpoint, err := endpointURL(profile.BaseURL, "history/"+url.PathEscape(promptID))
	if err != nil {
		return comfyUIHistoryEntry{}, err
	}
	ticker := time.NewTicker(comfyUIHistoryPollInterval)
	defer ticker.Stop()
	for {
		var history map[string]comfyUIHistoryEntry
		if err := doJSON(ctx, a.httpClient, http.MethodGet, endpoint, bearerHeaders(profile.APIKey, profile.Headers), nil, &history); err != nil {
			return comfyUIHistoryEntry{}, err
		}
		if entry, ok := history[promptID]; ok {
			status := strings.ToLower(strings.TrimSpace(entry.Status.StatusString))
			if entry.Status.Completed {
				if status != "" && status != "success" {
					return comfyUIHistoryEntry{}, fmt.Errorf("ComfyUI execution failed with status %q", entry.Status.StatusString)
				}
				return entry, nil
			}
			if status == "error" || status == "failed" {
				return comfyUIHistoryEntry{}, fmt.Errorf("ComfyUI execution failed with status %q", entry.Status.StatusString)
			}
		}
		select {
		case <-ctx.Done():
			return comfyUIHistoryEntry{}, ctx.Err()
		case <-ticker.C:
		}
	}
}

func (a *ComfyUIAdapter) downloadImage(ctx context.Context, profile config.ResolvedImageAPIProfile, ref comfyUIImageRef) (Image, error) {
	viewEndpoint, err := endpointURL(profile.BaseURL, "view")
	if err != nil {
		return Image{}, err
	}
	parsed, err := url.Parse(viewEndpoint)
	if err != nil {
		return Image{}, err
	}
	q := parsed.Query()
	q.Set("filename", ref.Filename)
	q.Set("subfolder", ref.Subfolder)
	q.Set("type", ref.Type)
	parsed.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		return Image{}, fmt.Errorf("create ComfyUI image request: %w", err)
	}
	for k, v := range bearerHeaders(profile.APIKey, profile.Headers) {
		req.Header.Set(k, v)
	}
	resp, err := a.httpClient.Do(req)
	if err != nil {
		return Image{}, fmt.Errorf("download ComfyUI image: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		payload, _ := readLimited(resp.Body, 64<<10)
		return Image{}, imageAPIStatusError(resp.StatusCode, payload)
	}
	data, err := readLimited(resp.Body, 64<<20)
	if err != nil {
		return Image{}, fmt.Errorf("read ComfyUI image: %w", err)
	}
	format, mimeType, err := inferImageFormat(data, resp.Header.Get("Content-Type"), ref.Filename)
	if err != nil {
		return Image{}, err
	}
	return Image{Data: data, MIMEType: mimeType, Extension: format, SourceURL: parsed.String()}, nil
}

func (a *ComfyUIAdapter) DiscoverWorkflows(ctx context.Context, profile config.ResolvedImageAPIProfile) (ComfyUIWorkflowCatalog, error) {
	files, err := a.listSavedWorkflows(ctx, profile)
	if err != nil {
		return ComfyUIWorkflowCatalog{}, err
	}
	workflows := make([]ComfyUIWorkflowSummary, 0, len(files))
	for _, f := range files {
		s := ComfyUIWorkflowSummary{Name: strings.TrimSuffix(path.Base(f.Path), path.Ext(f.Path)), Path: f.Path, Modified: f.Modified, Status: ComfyUIWorkflowStatusInvalid}
		if wfID, err := a.savedWorkflowID(ctx, profile, f.Path); err != nil {
			s.Detail = err.Error()
		} else if s.WorkflowID = wfID; wfID == "" {
			s.Detail = "saved workflow is missing id"
		} else if job, err := a.latestWorkflowJob(ctx, profile, wfID); err != nil {
			s.Detail = err.Error()
		} else if job.ID == "" {
			s.Status = ComfyUIWorkflowStatusNotRun
		} else {
			s.JobID, s.JobTime, s.Status = job.ID, job.CreateTime, ComfyUIWorkflowStatusReady
			if f.Modified > job.CreateTime {
				s.Status = ComfyUIWorkflowStatusStale
			}
		}
		workflows = append(workflows, s)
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
	var file *comfyUIUserFile
	for i := range files {
		if files[i].Path == workflowPath {
			file = &files[i]
			break
		}
	}
	if file == nil {
		return ComfyUIWorkflowSnapshot{}, fmt.Errorf("saved workflow %q was not found", workflowPath)
	}
	workflowID, err := a.savedWorkflowID(ctx, profile, workflowPath)
	if err != nil {
		return ComfyUIWorkflowSnapshot{}, err
	}
	if workflowID == "" {
		return ComfyUIWorkflowSnapshot{}, fmt.Errorf("saved workflow %q is missing id", workflowPath)
	}
	job, err := a.latestWorkflowJob(ctx, profile, workflowID)
	if err != nil {
		return ComfyUIWorkflowSnapshot{}, err
	}
	if job.ID == "" {
		return ComfyUIWorkflowSnapshot{}, fmt.Errorf("saved workflow %q has not been run", workflowPath)
	}
	if file.Modified > job.CreateTime {
		return ComfyUIWorkflowSnapshot{}, fmt.Errorf("saved workflow %q changed after it was last run", workflowPath)
	}
	jobEndpoint, err := endpointURL(profile.BaseURL, "api/jobs/"+url.PathEscape(job.ID))
	if err != nil {
		return ComfyUIWorkflowSnapshot{}, err
	}
	var detail struct {
		Workflow struct {
			Prompt json.RawMessage `json:"prompt"`
		} `json:"workflow"`
	}
	if err := doJSON(ctx, a.httpClient, http.MethodGet, jobEndpoint, bearerHeaders(profile.APIKey, profile.Headers), nil, &detail); err != nil {
		return ComfyUIWorkflowSnapshot{}, fmt.Errorf("load ComfyUI job %q: %w", job.ID, err)
	}
	if len(detail.Workflow.Prompt) > maxComfyUIWorkflowBytes {
		return ComfyUIWorkflowSnapshot{}, fmt.Errorf("ComfyUI workflow exceeds %d bytes", maxComfyUIWorkflowBytes)
	}
	wf, err := decodeComfyUIWorkflowJSON(detail.Workflow.Prompt)
	if err != nil {
		return ComfyUIWorkflowSnapshot{}, fmt.Errorf("decode ComfyUI job workflow: %w", err)
	}
	if err := validateComfyUIWorkflow(wf); err != nil {
		return ComfyUIWorkflowSnapshot{}, err
	}
	bindings, candidates := analyzeComfyUIBindings(wf)
	return ComfyUIWorkflowSnapshot{
		ComfyUIWorkflowSummary: ComfyUIWorkflowSummary{
			Name: strings.TrimSuffix(path.Base(file.Path), path.Ext(file.Path)), Path: file.Path,
			WorkflowID: workflowID, Modified: file.Modified, Status: ComfyUIWorkflowStatusReady, JobID: job.ID, JobTime: job.CreateTime,
		},
		Workflow: strings.TrimSpace(string(detail.Workflow.Prompt)), Bindings: bindings, Candidates: candidates,
	}, nil
}

func (a *ComfyUIAdapter) listSavedWorkflows(ctx context.Context, profile config.ResolvedImageAPIProfile) ([]comfyUIUserFile, error) {
	endpoint, err := endpointURL(profile.BaseURL, "userdata")
	if err != nil {
		return nil, err
	}
	var files []comfyUIUserFile
	if err := doJSON(ctx, a.httpClient, http.MethodGet, endpoint+"?dir=workflows&full_info=true&recurse=true", bearerHeaders(profile.APIKey, profile.Headers), nil, &files); err != nil {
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

func (a *ComfyUIAdapter) savedWorkflowID(ctx context.Context, profile config.ResolvedImageAPIProfile, workflowPath string) (string, error) {
	endpoint, err := endpointURL(profile.BaseURL, "userdata")
	if err != nil {
		return "", err
	}
	var saved struct {
		ID string `json:"id"`
	}
	if err := doJSON(ctx, a.httpClient, http.MethodGet, endpoint+"/"+url.PathEscape(path.Join("workflows", workflowPath)), bearerHeaders(profile.APIKey, profile.Headers), nil, &saved); err != nil {
		return "", fmt.Errorf("load saved ComfyUI workflow %q: %w", workflowPath, err)
	}
	return strings.TrimSpace(saved.ID), nil
}

func (a *ComfyUIAdapter) latestWorkflowJob(ctx context.Context, profile config.ResolvedImageAPIProfile, workflowID string) (comfyUIJobSummary, error) {
	endpoint, err := endpointURL(profile.BaseURL, "api/jobs")
	if err != nil {
		return comfyUIJobSummary{}, err
	}
	parsed, _ := url.Parse(endpoint)
	q := url.Values{"sort_by": {"created_at"}, "sort_order": {"desc"}, "limit": {"1"}, "offset": {"0"}}
	if wfID := strings.TrimSpace(workflowID); wfID != "" {
		q.Set("workflow_id", wfID)
	}
	parsed.RawQuery = q.Encode()
	var resp struct {
		Jobs []comfyUIJobSummary `json:"jobs"`
	}
	if err := doJSON(ctx, a.httpClient, http.MethodGet, parsed.String(), bearerHeaders(profile.APIKey, profile.Headers), nil, &resp); err != nil {
		return comfyUIJobSummary{}, fmt.Errorf("find latest ComfyUI job for workflow %q: %w", workflowID, err)
	}
	if len(resp.Jobs) == 0 {
		return comfyUIJobSummary{}, nil
	}
	return resp.Jobs[0], nil
}

func normalizeComfyUIWorkflowPath(value string) (string, error) {
	cleaned := path.Clean(strings.ReplaceAll(strings.TrimSpace(value), "\\", "/"))
	if cleaned == "." || path.IsAbs(cleaned) || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", fmt.Errorf("invalid saved ComfyUI workflow path %q", value)
	}
	return cleaned, nil
}

func prepareUploadedComfyUIWorkflow(settings config.ComfyUIProfileSettings, request GenerateRequest) (comfyUIWorkflow, error) {
	raw := strings.TrimSpace(settings.Workflow)
	if raw == "" {
		return nil, fmt.Errorf("ComfyUI API-format workflow is missing")
	}
	if len(raw) > maxComfyUIWorkflowBytes {
		return nil, fmt.Errorf("ComfyUI workflow exceeds %d bytes", maxComfyUIWorkflowBytes)
	}
	wf, err := decodeComfyUIWorkflowJSON([]byte(raw))
	if err != nil {
		return nil, fmt.Errorf("decode ComfyUI API-format workflow: %w", err)
	}
	if len(wf) == 0 {
		return nil, fmt.Errorf("ComfyUI API-format workflow is empty")
	}
	if err := validateComfyUIWorkflow(wf); err != nil {
		return nil, err
	}
	width, height := 1024, 1024
	if w, h, ok := parseImageDimensions(request.Size); ok {
		width, height = w, h
	}
	switch settings.WorkflowMode {
	case config.ComfyUIWorkflowRemote:
		b := settings.Bindings
		if b == nil || b.Prompt == nil {
			return nil, fmt.Errorf("ComfyUI workflow prompt binding is missing")
		}
		for _, pair := range []struct {
			binding *config.ComfyUIInputBinding
			val     any
		}{{b.Prompt, request.Prompt}, {b.Count, request.N}, {b.Width, width}, {b.Height, height}} {
			if pair.binding == nil {
				continue
			}
			node, ok := wf[pair.binding.NodeID].(map[string]any)
			if !ok {
				return nil, fmt.Errorf("ComfyUI binding node %q is missing", pair.binding.NodeID)
			}
			inputs, ok := node["inputs"].(map[string]any)
			if !ok {
				return nil, fmt.Errorf("ComfyUI binding node %q has invalid inputs", pair.binding.NodeID)
			}
			if _, ok := inputs[pair.binding.InputName]; !ok {
				return nil, fmt.Errorf("ComfyUI binding %s.%s is missing", pair.binding.NodeID, pair.binding.InputName)
			}
			inputs[pair.binding.InputName] = pair.val
		}
	case config.ComfyUIWorkflowAPI:
		if err := injectComfyUIPrompt(wf, request.Prompt); err != nil {
			return nil, err
		}
		for _, rawNode := range wf {
			node, _ := rawNode.(map[string]any)
			inputs, _ := node["inputs"].(map[string]any)
			if strings.Contains(nodeString(node, "class_type"), "LatentImage") {
				if _, ok := inputs["width"]; ok {
					inputs["width"] = width
				}
				if _, ok := inputs["height"]; ok {
					inputs["height"] = height
				}
				if _, ok := inputs["batch_size"]; ok {
					inputs["batch_size"] = request.N
				}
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
		node, _ := rawNode.(map[string]any)
		inputs, _ := node["inputs"].(map[string]any)
		if strings.Contains(nodeString(node, "class_type"), "KSampler") {
			if _, ok := inputs["seed"]; ok {
				inputs["seed"] = seed.Int64()
			}
			if _, ok := inputs["noise_seed"]; ok {
				inputs["noise_seed"] = seed.Int64()
			}
		}
	}
	return wf, nil
}

func decodeComfyUIWorkflowJSON(raw []byte) (comfyUIWorkflow, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var wf comfyUIWorkflow
	if err := dec.Decode(&wf); err != nil {
		return nil, err
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("workflow contains multiple JSON values")
		}
		return nil, err
	}
	return wf, nil
}

func validateComfyUIWorkflow(wf comfyUIWorkflow) error {
	for id, rawNode := range wf {
		node, ok := rawNode.(map[string]any)
		if !ok {
			return fmt.Errorf("ComfyUI workflow node %q must be an object", id)
		}
		if nodeString(node, "class_type") == "" {
			return fmt.Errorf("ComfyUI workflow node %q is missing class_type", id)
		}
		if _, ok := node["inputs"].(map[string]any); !ok {
			return fmt.Errorf("ComfyUI workflow node %q is missing inputs", id)
		}
	}
	return nil
}

func injectComfyUIPrompt(wf comfyUIWorkflow, prompt string) error {
	setText := func(rawNode any) bool {
		node, ok := rawNode.(map[string]any)
		if !ok || !strings.HasPrefix(nodeString(node, "class_type"), "CLIPTextEncode") {
			return false
		}
		inputs, ok := node["inputs"].(map[string]any)
		if !ok {
			return false
		}
		if _, ok := inputs["text"]; !ok {
			return false
		}
		inputs["text"] = prompt
		return true
	}
	for _, rawNode := range wf {
		node, _ := rawNode.(map[string]any)
		if !strings.Contains(nodeString(node, "class_type"), "KSampler") {
			continue
		}
		inputs, _ := node["inputs"].(map[string]any)
		if link, ok := inputs["positive"].([]any); ok && len(link) > 0 {
			if nodeID, ok := link[0].(string); ok && setText(wf[nodeID]) {
				return nil
			}
		}
	}
	nodeIDs := make([]string, 0, len(wf))
	for id := range wf {
		nodeIDs = append(nodeIDs, id)
	}
	sort.Strings(nodeIDs)
	var candidates []any
	for _, id := range nodeIDs {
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
	return fmt.Errorf("ComfyUI workflow has no unambiguous writable positive CLIPTextEncode prompt")
}

func analyzeComfyUIBindings(wf comfyUIWorkflow) (*config.ComfyUIBindings, ComfyUIBindingCandidates) {
	positive := map[string]config.ComfyUIInputBinding{}
	geometry := map[string]map[string]config.ComfyUIInputBinding{"width": {}, "height": {}, "batch_size": {}}
	isLink := func(v any) bool {
		link, ok := v.([]any)
		if !ok || len(link) != 2 {
			return false
		}
		if _, ok := link[0].(string); !ok {
			return false
		}
		switch link[1].(type) {
		case json.Number, float64, int, int64:
			return true
		}
		return false
	}
	for id, rawNode := range wf {
		node, _ := rawNode.(map[string]any)
		inputs, _ := node["inputs"].(map[string]any)
		if strings.Contains(nodeString(node, "class_type"), "KSampler") {
			if link, ok := inputs["positive"].([]any); ok && len(link) == 2 {
				if startID, ok := link[0].(string); ok {
					queue, visited := []string{startID}, map[string]bool{}
					for len(queue) > 0 {
						cur := queue[0]
						queue = queue[1:]
						if visited[cur] {
							continue
						}
						visited[cur] = true
						cn, _ := wf[cur].(map[string]any)
						ci, _ := cn["inputs"].(map[string]any)
						for _, name := range []string{"text", "prompt", "positive_prompt"} {
							if v, ok := ci[name]; ok && !isLink(v) {
								if _, ok := v.(string); ok {
									positive[cur+"\x00"+name] = config.ComfyUIInputBinding{NodeID: cur, InputName: name}
								}
							}
						}
						for _, v := range ci {
							if up, ok := v.([]any); ok && len(up) == 2 {
								if upID, ok := up[0].(string); ok {
									queue = append(queue, upID)
								}
							}
						}
					}
				}
			}
		}
		for name := range geometry {
			if v, ok := inputs[name]; ok && !isLink(v) {
				geometry[name][id+"\x00"+name] = config.ComfyUIInputBinding{NodeID: id, InputName: name}
			}
		}
	}
	only := func(m map[string]config.ComfyUIInputBinding) *config.ComfyUIInputBinding {
		if len(m) != 1 {
			return nil
		}
		for _, b := range m {
			cp := b
			return &cp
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
			out = append(out, ComfyUIInputCandidate{NodeID: b.NodeID, InputName: b.InputName, Label: firstNonEmptyString(nodeString(meta, "title"), nodeString(node, "class_type"))})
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

func nodeString(node map[string]any, key string) string {
	v, _ := node[key].(string)
	return strings.TrimSpace(v)
}
