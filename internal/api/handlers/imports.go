package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/route"

	"denova/internal/app/resourceexchange"
	appsettings "denova/internal/app/settings"
	"denova/internal/book"
	"denova/internal/book/character"
	"denova/internal/book/lore"
	projectdomain "denova/internal/project"
	"denova/internal/revisionfile"
)

const (
	MaxCharacterCardUploadBytes int64 = 32 * 1024 * 1024
	MaxNovelImportUploadBytes   int64 = 64 * 1024 * 1024
)

var (
	errCharacterCardReviewPlanRequired = errors.New("confirmed character card import requires a review plan")
	errCharacterCardReviewUnavailable  = errors.New("character card review plan is unavailable or expired")
)

type (
	characterCardImportFields struct {
		newBook, confirmOverrides                                      bool
		bookTitle, userCharacterName, classificationMode, reviewPlanID string
		overrideReview                                                 []characterCardOverrideReview
	}
	characterCardOverrideReview struct {
		Name            string `json:"name"`
		ExistingID      string `json:"existing_id"`
		ExistingVersion string `json:"existing_version"`
		Choice          string `json:"choice"`
	}
)

func (h *Handlers) registerImportRoutes(api, projects *route.RouterGroup) {
	api.POST("/imports/character-card/preview", func(_ context.Context, c *app.RequestContext) {
		if fn, data, ok := readCharacterCardUpload(c); ok {
			if preview, err := character.PreviewTavernCard(fn, data); err != nil {
				writeErrorKey(c, 400, "api.characterCard.parseFailed", "detail", err.Error())
			} else {
				writeJSON(c, 200, preview)
			}
		}
	})
	api.POST("/books/import-character-card", func(ctx context.Context, c *app.RequestContext) {
		if fn, data, fields, ok := readCharacterCardImport(c); ok {
			res, err := h.importCharacterCardToNewBook(ctx, fn, data, fields)
			h.writeCharacterCardImportResult(ctx, c, fn, res, err)
		}
	})
	projects.POST("/book/import-character-card", scoped(func(ctx context.Context, c *app.RequestContext, scope projectdomain.Layout) {
		if fn, data, fields, ok := readCharacterCardImport(c); ok {
			slog.InfoContext(ctx, "[imports] importing character card into Project", "project_id", scope.ProjectID, "filename", fn, "size", len(data), "classification_mode", fields.classificationMode)
			var res character.ImportResult
			var err error
			if fields.confirmOverrides {
				res, err = h.confirmCharacterCardOverrides(ctx, scope.ProjectID, fields)
			} else {
				res, err = h.installCharacterResources(ctx, fn, data, scope.ProjectID, fields)
			}
			res.ProjectID, res.Workspace = scope.ProjectID, scope.ContentRoot
			h.writeCharacterCardImportResult(ctx, c, fn, res, err)
		}
	}))
	api.POST("/books/import-novel/preview", h.handlePreviewNovelImport)
	api.POST("/books/import-novel/preview/stream", h.handlePreviewNovelImportStream)
	api.POST("/books/import-novel", h.handleNovelImport)
}

func readCharacterCardUpload(c *app.RequestContext) (string, []byte, bool) {
	return readUploadedFile(c, MaxCharacterCardUploadBytes, "api.characterCard.uploadRequired", "api.characterCard.tooLarge", "api.characterCard.readFailed")
}

func readCharacterCardImport(c *app.RequestContext) (string, []byte, characterCardImportFields, bool) {
	fn, data, ok := readCharacterCardUpload(c)
	if !ok {
		return "", nil, characterCardImportFields{}, false
	}
	review, err := parseOverrideReview(string(c.FormValue("override_review")))
	if err != nil {
		writeErrorKey(c, 400, "api.characterCard.invalidOverrideChoices", "detail", err.Error())
		return "", nil, characterCardImportFields{}, false
	}
	return fn, data, characterCardImportFields{
		bookTitle: strings.TrimSpace(string(c.FormValue("book_title"))), userCharacterName: strings.TrimSpace(string(c.FormValue("user_character_name"))),
		classificationMode: firstNonEmpty(string(c.FormValue("lore_classification")), lore.ClassificationModeSemantic),
		confirmOverrides:   string(c.FormValue("confirm_overrides")) == "1", reviewPlanID: strings.TrimSpace(string(c.FormValue("review_plan_id"))), overrideReview: review,
	}, true
}

func parseOverrideReview(raw string) ([]characterCardOverrideReview, error) {
	if raw = strings.TrimSpace(raw); raw == "" {
		return nil, nil
	}
	var review []characterCardOverrideReview
	if err := json.Unmarshal([]byte(raw), &review); err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, e := range review {
		switch {
		case e.Name == "":
			return nil, errors.New("review entry missing name")
		case e.Choice != "override" && e.Choice != "keep":
			return nil, errors.New("invalid review choice for " + e.Name)
		case seen[e.Name]:
			return nil, errors.New("duplicate review entry for " + e.Name)
		}
		seen[e.Name] = true
	}
	return review, nil
}

func (fields characterCardImportFields) confirmedReview(held resourceexchange.Plan) (*resourceexchange.ConfirmReview, error) {
	confirm := &resourceexchange.ConfirmReview{Duplicates: held.ImportDuplicates, Choices: map[string]string{}}
	for _, entry := range fields.overrideReview {
		if !slices.ContainsFunc(held.ImportDuplicates, func(d resourceexchange.ImportDuplicate) bool {
			return d.Name == entry.Name && d.ExistingID == entry.ExistingID && d.ExistingVersion == entry.ExistingVersion
		}) {
			return nil, errCharacterCardReviewUnavailable
		}
		confirm.Choices[entry.Name] = entry.Choice
	}
	return confirm, nil
}

func (h *Handlers) writeCharacterCardImportResult(ctx context.Context, c *app.RequestContext, fn string, res character.ImportResult, err error) {
	if err != nil {
		slog.ErrorContext(ctx, "[imports] character card import failed", "filename", fn, "project_id", res.ProjectID, "error", err)
		if !writeErrRules(c, err, []errRule{
			{400, "api.characterCard.reviewPlanRequired", []error{errCharacterCardReviewPlanRequired}},
			{400, "api.characterCard.reviewExpired", []error{errCharacterCardReviewUnavailable}},
		}) {
			writeErrorKey(c, choose(strings.Contains(err.Error(), "已存在"), 409, 400), "api.characterCard.importFailed", "detail", err.Error())
		}
		return
	}
	res.Message = messageKey(c, "api.characterCard.imported", "name", res.Name)
	slog.InfoContext(ctx, "[imports] character card import completed", "project_id", res.ProjectID, "name", res.Name, "target", res.TargetPath, "entries", res.EntryCount, "items", res.ItemCount)
	writeJSON(c, 200, res)
}

func (h *Handlers) importCharacterCardToNewBook(ctx context.Context, fn string, data []byte, fields characterCardImportFields) (character.ImportResult, error) {
	if fields.reviewPlanID != "" {
		return character.ImportResult{}, errors.New("new book import does not support override confirmation")
	}
	fields.newBook = true
	preview, err := character.PreviewTavernCard(fn, data)
	if err != nil {
		return character.ImportResult{}, err
	}
	layered, err := h.app.SettingsService().Snapshot(appsettings.Global())
	if err != nil {
		return character.ImportResult{}, err
	}
	if layered.Paths.DenovaDir == "" {
		return character.ImportResult{}, errors.New("Denova data directory is not configured")
	}
	created, err := h.app.CreateBook(ctx, layered.Paths.DenovaDir, firstNonEmpty(fields.bookTitle, preview.Name), "", "", "")
	if err != nil {
		return character.ImportResult{}, err
	}
	res, err := h.installCharacterResources(ctx, fn, data, created.ProjectID, fields)
	if err != nil || len(res.PendingOverrides) > 0 {
		if _, rmErr := h.app.RemoveBook(created.Workspace); rmErr != nil {
			slog.ErrorContext(ctx, "[imports] failed to archive new Book", "project_id", created.ProjectID, "error", rmErr)
		}
		if rmErr := os.RemoveAll(created.Workspace); rmErr != nil {
			slog.ErrorContext(ctx, "[imports] failed to remove new Book directory", "project_id", created.ProjectID, "error", rmErr)
		}
		if err != nil {
			return character.ImportResult{ProjectID: created.ProjectID, Workspace: created.Workspace}, err
		}
		res.ProjectID, res.Workspace, res.BookMeta = "", "", nil
		return res, nil
	}
	res.ProjectID, res.Workspace, res.BookMeta = created.ProjectID, created.Workspace, &created.Meta
	return res, nil
}

func (h *Handlers) installCharacterResources(ctx context.Context, fn string, data []byte, projectID string, fields characterCardImportFields) (character.ImportResult, error) {
	ex := h.app.ResourceExchange()
	cats, err := h.app.Lore().Categories(ctx, projectID)
	if err != nil {
		return character.ImportResult{}, err
	}
	opts := character.ImportOptions{
		UserCharacterName: fields.userCharacterName, ClassificationMode: fields.classificationMode,
		ClassifyLore: func(in []lore.ClassificationInput) ([]lore.ClassificationSuggestion, error) {
			return h.app.Lore().ClassifyItems(ctx, projectID, in)
		},
	}
	preview, err := ex.PreviewCharacter(ctx, resourceexchange.Source{Kind: "file", Filename: fn}, data, opts, cats)
	if err != nil {
		return character.ImportResult{}, err
	}
	cand, selected := preview.Candidates[0], make([]string, 0, len(preview.Candidates[0].Resources))
	for _, r := range cand.Resources {
		if r.Kind == "project.cover" && !fields.newBook {
			preview.Character.CoverPath = ""
			continue
		}
		selected = append(selected, r.ID)
	}
	plan, err := ex.Plan(ctx, resourceexchange.PlanRequest{PreviewID: preview.ID, CandidateID: cand.ID, ProjectID: projectID, Resources: selected, OverrideByDetail: true})
	if err != nil {
		discardExchangeRecords(ctx, ex, "", preview.ID)
		return character.ImportResult{}, err
	}
	res := *preview.Character
	res.ProjectID = projectID
	if plan.NeedsImportReview() {
		return holdCharacterCardReview(res, plan, false), nil
	}
	installed, err := h.app.ApplyResourcePlan(ctx, plan.ID)
	discardExchangeRecords(ctx, ex, plan.ID, preview.ID)
	if err != nil {
		return character.ImportResult{}, err
	}
	return finalizeCharacterCardImport(res, plan, installed), nil
}

func (h *Handlers) confirmCharacterCardOverrides(ctx context.Context, projectID string, fields characterCardImportFields) (character.ImportResult, error) {
	if fields.reviewPlanID == "" {
		return character.ImportResult{}, errCharacterCardReviewPlanRequired
	}
	ex := h.app.ResourceExchange()
	held, err := ex.ReadPlan(ctx, fields.reviewPlanID)
	if err != nil || held.Installation.ProjectID != projectID || len(held.ImportDuplicates) == 0 || time.Now().After(held.ExpiresAt) {
		return character.ImportResult{}, errCharacterCardReviewUnavailable
	}
	preview, err := ex.ReadPreview(ctx, held.PreviewID)
	if err != nil {
		return character.ImportResult{}, errCharacterCardReviewUnavailable
	}
	if preview.Character == nil {
		return character.ImportResult{}, errors.New("character card review preview has no character data")
	}
	confirm, err := fields.confirmedReview(held)
	if err != nil {
		return character.ImportResult{}, err
	}
	resources := make([]string, len(held.Items))
	for i, item := range held.Items {
		resources[i] = item.ResourceID
	}
	req := resourceexchange.PlanRequest{PreviewID: held.PreviewID, CandidateID: held.CandidateID, ProjectID: projectID, Resources: resources, OverrideByDetail: true, ConfirmReview: confirm}
	plan, err := ex.Plan(ctx, req)
	if err != nil {
		return character.ImportResult{}, err
	}
	res := *preview.Character
	res.ProjectID = projectID
	if !plan.NeedsImportReview() {
		installed, applyErr := h.app.ApplyResourcePlan(ctx, plan.ID)
		if applyErr == nil {
			discardExchangeRecords(ctx, ex, plan.ID, held.PreviewID)
			discardExchangeRecords(ctx, ex, held.ID, "")
			return finalizeCharacterCardImport(res, plan, installed), nil
		}
		discardExchangeRecords(ctx, ex, plan.ID, "")
		var conflict *revisionfile.ConflictError
		if !errors.As(applyErr, &conflict) {
			return character.ImportResult{}, applyErr
		}
		req.ConfirmReview = nil
		if plan, err = ex.Plan(ctx, req); err != nil {
			return character.ImportResult{}, err
		}
	}
	discardExchangeRecords(ctx, ex, held.ID, "")
	if len(plan.ImportDuplicates) == 0 {
		discardExchangeRecords(ctx, ex, plan.ID, held.PreviewID)
		return character.ImportResult{}, errCharacterCardReviewUnavailable
	}
	return holdCharacterCardReview(res, plan, true), nil
}

func holdCharacterCardReview(res character.ImportResult, plan resourceexchange.Plan, changed bool) character.ImportResult {
	res.PendingOverrides = make([]character.ImportDuplicatePreview, len(plan.ImportDuplicates))
	for i, d := range plan.ImportDuplicates {
		res.PendingOverrides[i] = character.ImportDuplicatePreview(d)
	}
	res.ReviewPlanID, res.ReviewChanged = plan.ID, changed
	return res
}

func finalizeCharacterCardImport(res character.ImportResult, plan resourceexchange.Plan, installed resourceexchange.Installation) character.ImportResult {
	res.Overridden, res.Skipped = plan.ImportOverrides, plan.ImportSkipped
	for _, b := range installed.Bindings {
		if b.Local.Kind == "lore.collection" {
			for _, id := range slices.Sorted(maps.Keys(b.Members)) {
				res.ItemIDs = append(res.ItemIDs, b.Members[id].ID)
			}
		}
	}
	return res
}

func discardExchangeRecords(ctx context.Context, ex *resourceexchange.Service, planID, previewID string) {
	if planID != "" {
		if err := ex.DiscardPlan(planID); err != nil {
			slog.WarnContext(ctx, "[imports] failed to discard exchange plan", "plan_id", planID, "error", err)
		}
	}
	if previewID != "" {
		if err := ex.DiscardPreview(previewID); err != nil {
			slog.WarnContext(ctx, "[imports] failed to discard exchange preview", "preview_id", previewID, "error", err)
		}
	}
}

func (h *Handlers) readNovelImport(ctx context.Context, c *app.RequestContext) (string, []byte, book.NovelImportOptions, bool) {
	fn, data, ok := readUploadedFile(c, MaxNovelImportUploadBytes, "api.novelImport.uploadRequired", "api.novelImport.tooLarge", "api.novelImport.readFailed")
	if !ok {
		return "", nil, book.NovelImportOptions{}, false
	}
	opts := book.NovelImportOptions{
		Structure:  book.ChapterStructure(strings.TrimSpace(string(c.FormValue("structure")))),
		SplitRegex: strings.TrimSpace(string(c.FormValue("split_regex"))), SplitStrategy: strings.TrimSpace(string(c.FormValue("split_strategy"))),
	}
	if v, err := strconv.Atoi(strings.TrimSpace(string(c.FormValue("sample_chars")))); err == nil {
		opts.SampleChars = v
	}
	if opts.SplitRegex == "" && opts.SplitStrategy != book.NovelImportSplitStrategyBuiltin {
		opts.InferSplitRegex = func(sample string) (string, error) { return h.app.InferNovelSplitRegex(ctx, sample) }
	}
	return fn, data, opts, true
}

func (h *Handlers) previewNovelImport(ctx context.Context, c *app.RequestContext, fn string, data []byte, opts book.NovelImportOptions) (book.NovelImportPreview, bool) {
	preview, err := book.PreviewNovelImport(fn, data, opts)
	if err != nil {
		slog.ErrorContext(ctx, "novel_import_preview_failed", "filename", fn, "error", err)
		writeErrorKey(c, 400, "api.novelImport.parseFailed", "detail", err.Error())
		return preview, false
	}
	return preview, true
}

func (h *Handlers) handlePreviewNovelImport(ctx context.Context, c *app.RequestContext) {
	if fn, data, opts, ok := h.readNovelImport(ctx, c); ok {
		slog.InfoContext(ctx, "novel_import_preview_begin", "filename", fn, "size", len(data), "strategy", opts.SplitStrategy)
		if preview, ok := h.previewNovelImport(ctx, c, fn, data, opts); ok {
			localizeNovelImportWarnings(requestLocalizer(c).T, &preview)
			writeJSON(c, 200, preview)
		}
	}
}

func (h *Handlers) handlePreviewNovelImportStream(ctx context.Context, c *app.RequestContext) {
	fn, data, opts, ok := h.readNovelImport(ctx, c)
	if !ok {
		return
	}
	localizer := requestLocalizer(c)
	c.Response.Header.Set("Content-Type", "text/event-stream")
	c.Response.Header.Set("Cache-Control", "no-cache")
	c.Response.Header.Set("Connection", "keep-alive")
	c.Response.ImmediateHeaderFlush = true

	pr, pw := io.Pipe()
	go func() {
		defer func() {
			if r := recover(); r != nil {
				slog.ErrorContext(ctx, "novel_import_stream_panic", "filename", fn, "error", r)
				_ = writeSSE(pw, "error", map[string]string{"error": fmt.Sprint(r)})
			}
			_ = pw.Close()
		}()
		progress := func(step string) error { return writeSSE(pw, "progress", map[string]string{"step": step}) }
		if progress("uploaded") != nil {
			return
		}
		if baseInfer := opts.InferSplitRegex; baseInfer != nil {
			opts.InferSplitRegex = func(sample string) (string, error) {
				if err := progress("agent_start"); err != nil {
					return "", err
				}
				regex, err := baseInfer(sample)
				if err != nil {
					_ = progress("agent_error")
					return "", err
				}
				_ = progress("agent_done")
				return regex, nil
			}
		}
		if progress("split_start") != nil {
			return
		}
		if preview, err := book.PreviewNovelImport(fn, data, opts); err != nil {
			slog.ErrorContext(ctx, "novel_import_stream_failed", "filename", fn, "error", err)
			_ = writeSSE(pw, "error", map[string]string{"error": err.Error()})
		} else {
			localizeNovelImportWarnings(localizer.T, &preview)
			if writeSSE(pw, "preview", preview) == nil {
				_ = writeSSE(pw, "done", map[string]string{"status": "ok"})
			}
		}
	}()
	c.Response.SetBodyStream(pr, -1)
}

func (h *Handlers) handleNovelImport(ctx context.Context, c *app.RequestContext) {
	fn, data, opts, ok := h.readNovelImport(ctx, c)
	if !ok {
		return
	}
	preview, ok := h.previewNovelImport(ctx, c, fn, data, opts)
	if !ok {
		return
	}
	denovaDir, ok := h.requireDenovaDir(c)
	if !ok {
		return
	}
	created, err := h.app.CreateBook(ctx, denovaDir, firstNonEmpty(string(c.FormValue("book_title")), preview.Title), strings.TrimSpace(string(c.FormValue("author"))), strings.TrimSpace(string(c.FormValue("description"))), preview.Structure)
	if err != nil {
		writeErrorKey(c, choose(strings.Contains(err.Error(), "已存在"), 409, 500), "api.novelImport.importFailed", "detail", err.Error())
	} else if importPreview, paths, err := book.ImportNovelToWorkspace(created.Workspace, fn, data, opts); err != nil {
		slog.ErrorContext(ctx, "novel_import_failed", "filename", fn, "workspace", created.Workspace, "error", err)
		writeErrorKey(c, 500, "api.novelImport.importFailed", "detail", err.Error())
	} else {
		writeJSON(c, 200, book.NovelImportResult{
			Workspace: created.Workspace, BookMeta: &created.Meta, Title: importPreview.Title,
			ChapterCount: importPreview.ChapterCount, TotalChars: importPreview.TotalChars,
			ChapterPaths: paths, Message: messageKey(c, "api.novelImport.imported"),
		})
	}
}

var novelImportWarningKeys = map[string]string{
	book.NovelImportSingleChapterWarning:    "api.novelImport.singleChapterWarning",
	book.NovelImportAgentFallbackWarning:    "api.novelImport.agentFallbackWarning",
	book.NovelImportRegexFewChaptersWarning: "api.novelImport.regexFewChaptersWarning",
}

func localizeNovelImportWarnings(message func(key string, args ...any) string, preview *book.NovelImportPreview) {
	for i, w := range preview.Warnings {
		if key, ok := novelImportWarningKeys[w]; ok {
			preview.Warnings[i] = message(key)
		} else if detail, ok := strings.CutPrefix(w, book.NovelImportRegexFallbackWarningPrefix); ok {
			preview.Warnings[i] = message("api.novelImport.regexFallbackWarning", "detail", detail)
		}
	}
}
