// Package statistics owns the creator statistics read model and observed saved
// manuscript changes without activating or switching the foreground Project.
package statistics

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"denova/internal/app/projectbook"
	"denova/internal/book"
	"denova/internal/interactive"
	"denova/internal/project"
	stats "denova/internal/statistics"
	"denova/internal/workspace/filewatch"
)

var ErrDisabled = errors.New("local statistics are disabled")

type (
	Project struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	WritingProject struct {
		Project
		Words     int64 `json:"words"`
		Chapters  int   `json:"chapters"`
		Confirmed int   `json:"confirmed"`
	}
	WritingDay struct {
		Date  string `json:"date"`
		Delta *int64 `json:"delta"`
	}
	GameStory struct {
		ID             string `json:"id"`
		ProjectID      string `json:"project_id"`
		Name           string `json:"name"`
		Turns          int    `json:"turns"`
		ActiveDays     int    `json:"active_days"`
		LastActiveDate string `json:"last_active_date"`
		NewBranches    int    `json:"new_branches"`
	}
	GameDay struct {
		Date  string `json:"date"`
		Turns int    `json:"turns"`
	}
	GameReport struct {
		Stories     []GameStory `json:"stories"`
		Days        []GameDay   `json:"days"`
		NewBranches int         `json:"new_branches"`
	}
	UsageSummary struct {
		stats.Totals
		LatencyP50MS *int64 `json:"latency_p50_ms"`
		LatencyP95MS *int64 `json:"latency_p95_ms"`
	}
	UsageDay struct {
		Date string `json:"date"`
		UsageSummary
	}
	Model struct {
		Name    string `json:"name"`
		Runtime string `json:"runtime"`
		UsageSummary
	}
	Report struct {
		Projects []Project  `json:"projects"`
		Game     GameReport `json:"game"`
		Writing  struct {
			Projects []WritingProject `json:"projects"`
			Days     []WritingDay     `json:"days"`
		} `json:"writing"`
		Usage struct {
			Totals UsageSummary `json:"totals"`
			Days   []UsageDay   `json:"days"`
			Models []Model      `json:"models"`
		} `json:"usage"`
		Issues int `json:"issues"`
	}
	usageAccumulator struct {
		totals    stats.Totals
		durations []int64
	}
)

func (u *usageAccumulator) add(call stats.Call) {
	u.totals.Add(call)
	if call.Kind == stats.ModelCall {
		u.durations = append(u.durations, call.DurationMS)
	}
}

func (u *usageAccumulator) summary() UsageSummary {
	res := UsageSummary{Totals: u.totals}
	if len(u.durations) == 0 {
		return res
	}
	slices.Sort(u.durations)
	p50, p95 := u.durations[int(math.Ceil(float64(len(u.durations))*0.50))-1], u.durations[int(math.Ceil(float64(len(u.durations))*0.95))-1]
	res.LatencyP50MS, res.LatencyP95MS = &p50, &p95
	return res
}

type observationMode uint8

const (
	snapshotOnly observationMode = iota
	resyncBaseline
	savedChange
)

// Service coalesces ephemeral invalidations into saved-state observations.
type Service struct {
	registry               *project.Registry
	books                  *projectbook.Service
	mu, drainMu, observeMu sync.Mutex
	pending                map[string]bool
	closed                 bool
	wake, stop, done       chan struct{}
	baselines              map[string]int64
}

func New(registry *project.Registry, books *projectbook.Service) *Service {
	s := &Service{
		registry: registry, books: books, pending: map[string]bool{},
		wake: make(chan struct{}, 1), stop: make(chan struct{}), done: make(chan struct{}), baselines: map[string]int64{},
	}
	go s.run()
	return s
}

func (s *Service) Queue(event filewatch.Event) {
	if !event.Resync && !eventAffectsManuscript(event.Paths) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || !stats.Enabled() {
		return
	}
	s.pending[event.ProjectID] = s.pending[event.ProjectID] || event.Resync
	s.signalWake()
}

func eventAffectsManuscript(paths []string) bool {
	for _, p := range paths {
		p = strings.TrimPrefix(strings.TrimSpace(p), "./")
		if p == "chapters" || strings.HasPrefix(p, "chapters/") || p == "book.json" {
			return true
		}
	}
	return false
}

func (s *Service) SetEnabled(enabled bool) {
	s.drainMu.Lock()
	defer s.drainMu.Unlock()
	s.observeMu.Lock()
	defer s.observeMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if !stats.SetEnabled(enabled) {
		return
	}
	clear(s.pending)
	clear(s.baselines)
	slog.Info("Local statistics setting changed", "enabled", enabled)
	if !enabled || s.closed {
		return
	}
	records, err := s.registry.List(true)
	if err != nil {
		slog.Warn("Refresh manuscript statistics baselines failed", "error", err)
		return
	}
	for _, rec := range records {
		if rec.Type == project.TypeBook && rec.Status == project.StatusAvailable {
			s.pending[rec.ID] = true
		}
	}
	s.signalWake()
}

func (s *Service) Close() {
	s.mu.Lock()
	if !s.closed {
		s.closed = true
		close(s.stop)
	}
	s.mu.Unlock()
	<-s.done
}

func (s *Service) signalWake() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Service) run() {
	defer close(s.done)
	defer func() {
		if v := recover(); v != nil {
			slog.Error("Statistics observer panic recovered", "error", v)
		}
	}()
	for {
		select {
		case <-s.stop:
			s.drain()
			return
		case <-s.wake:
			s.drain()
		}
	}
}

func (s *Service) drain() {
	s.drainMu.Lock()
	defer s.drainMu.Unlock()
	s.mu.Lock()
	pending := s.pending
	s.pending = map[string]bool{}
	s.mu.Unlock()
	for id, reset := range pending {
		rec, layout, err := s.registry.Resolve(id, true)
		if err != nil || rec.Type != project.TypeBook {
			continue
		}
		mode := savedChange
		if reset {
			mode = resyncBaseline
		}
		if _, err := s.observe(context.Background(), rec, layout, mode); err != nil {
			slog.Warn("Observe manuscript statistics failed", "project_id", id, "error", err)
		}
	}
}

func (s *Service) observe(ctx context.Context, record project.Record, layout project.Layout, mode observationMode) (book.WorkspaceSummary, error) {
	s.observeMu.Lock()
	defer s.observeMu.Unlock()
	if !stats.Enabled() {
		return book.WorkspaceSummary{}, ErrDisabled
	}
	_, summary, err := s.books.Summary(ctx, record.ID)
	if err != nil || summary.Incomplete {
		delete(s.baselines, record.ID)
		if err == nil {
			err = errors.New("incomplete manuscript scan")
		}
		return summary, err
	}
	words := int64(summary.TotalWords)
	before, known := s.baselines[record.ID]
	if known && (mode == snapshotOnly || before == words) {
		return summary, nil
	}
	obs := stats.Writing{At: time.Now().UTC(), Words: words}
	if known && mode == savedChange {
		delta := words - before
		obs.Delta = &delta
	}
	if err := stats.AppendWriting(layout.StoreRoot, obs); err != nil {
		return summary, err
	}
	s.baselines[record.ID] = words
	return summary, nil
}

func (s *Service) Query(ctx context.Context, projectID string, days int, location *time.Location, now time.Time) (Report, error) {
	if !stats.Enabled() {
		return Report{}, ErrDisabled
	}
	s.drain()
	local := now.In(location)
	until := time.Date(local.Year(), local.Month(), local.Day()+1, 0, 0, 0, 0, location)
	from := until.AddDate(0, 0, -days)
	report := Report{Projects: []Project{}, Game: GameReport{Stories: []GameStory{}, Days: make([]GameDay, days)}}
	report.Writing.Projects, report.Writing.Days = []WritingProject{}, make([]WritingDay, days)
	report.Usage.Days, report.Usage.Models = make([]UsageDay, days), []Model{}
	dayIndex := make(map[string]int, days)
	for i := range days {
		date := from.AddDate(0, 0, i).Format(time.DateOnly)
		dayIndex[date] = i
		report.Writing.Days[i].Date, report.Usage.Days[i].Date, report.Game.Days[i].Date = date, date, date
	}
	records, err := s.registry.List(true)
	if err != nil {
		return report, err
	}
	var usage usageAccumulator
	usageDays := make([]usageAccumulator, days)
	type modelKey struct{ name, runtime string }
	models := map[modelKey]*usageAccumulator{}
	for _, rec := range records {
		if !stats.Enabled() {
			return Report{}, ErrDisabled
		}
		if err := ctx.Err(); err != nil {
			return report, err
		}
		report.Projects = append(report.Projects, Project{ID: rec.ID, Name: rec.Name})
		if projectID != "" && projectID != rec.ID {
			continue
		}
		layout, err := s.registry.Layout(rec)
		if err != nil {
			report.Issues++
			continue
		}
		if rec.Type == project.TypeBook && rec.Status == project.StatusAvailable {
			if summary, err := s.observe(ctx, rec, layout, snapshotOnly); err != nil {
				report.Issues++
			} else {
				item := WritingProject{Project: Project{rec.ID, rec.Name}, Words: int64(summary.TotalWords), Chapters: summary.ChapterCount}
				for _, ch := range summary.Chapters {
					if ch.Confirmed {
						item.Confirmed++
					}
				}
				report.Writing.Projects = append(report.Writing.Projects, item)
			}
		}
		if rec.Status == project.StatusMissing {
			report.Issues++
		}
		if rec.Status == project.StatusAvailable {
			report.readGame(ctx, rec, layout, from, until, dayIndex)
		}
		if err := stats.ReadWriting(layout.StoreRoot, from, until, func(obs stats.Writing) {
			if obs.Delta == nil {
				return
			}
			idx := dayIndex[obs.At.In(location).Format(time.DateOnly)]
			if report.Writing.Days[idx].Delta == nil {
				report.Writing.Days[idx].Delta = new(int64)
			}
			*report.Writing.Days[idx].Delta += *obs.Delta
		}); err != nil {
			report.Issues++
			slog.Warn("Read manuscript statistics failed", "project_id", rec.ID, "error", err)
		}
		if err := stats.ReadCalls(layout.StoreRoot, from, until, func(call stats.Call) {
			usage.add(call)
			usageDays[dayIndex[call.At.In(location).Format(time.DateOnly)]].add(call)
			key := modelKey{call.Model, call.Runtime}
			if models[key] == nil {
				models[key] = &usageAccumulator{}
			}
			models[key].add(call)
		}); err != nil {
			report.Issues++
			slog.Warn("Read model statistics failed", "project_id", rec.ID, "error", err)
		}
	}
	report.Usage.Totals = usage.summary()
	for i := range usageDays {
		report.Usage.Days[i].UsageSummary = usageDays[i].summary()
	}
	for key, m := range models {
		report.Usage.Models = append(report.Usage.Models, Model{key.name, key.runtime, m.summary()})
	}
	if err := ctx.Err(); err != nil {
		return report, err
	}
	slices.SortFunc(report.Game.Stories, func(a, b GameStory) int {
		return cmp.Or(cmp.Compare(b.Turns, a.Turns), cmp.Compare(a.ProjectID, b.ProjectID), cmp.Compare(a.ID, b.ID))
	})
	slices.SortFunc(report.Usage.Models, func(a, b Model) int {
		return cmp.Or(cmp.Compare(b.Tokens, a.Tokens), cmp.Compare(a.Runtime, b.Runtime), cmp.Compare(a.Name, b.Name))
	})
	slices.SortFunc(report.Writing.Projects, func(a, b WritingProject) int {
		return cmp.Or(cmp.Compare(b.Words, a.Words), cmp.Compare(a.ID, b.ID))
	})
	return report, nil
}

func (r *Report) readGame(ctx context.Context, record project.Record, layout project.Layout, from, until time.Time, dayIndex map[string]int) {
	store := interactive.NewStore(layout.ContentRoot)
	defer func() {
		if err := store.Close(); err != nil {
			slog.WarnContext(ctx, "Close Game statistics store failed", "project_id", record.ID, "error", err)
		}
	}()
	index, err := store.Index()
	if err != nil {
		r.Issues++
		slog.WarnContext(ctx, "Read Game statistics catalog failed", "project_id", record.ID, "error", err)
		return
	}
	for _, story := range index.Stories {
		if ctx.Err() != nil {
			return
		}
		if story.Preview {
			continue
		}
		act, err := store.ReadActivity(ctx, story.ID, from, until)
		if err = errors.Join(err, store.Close()); err != nil {
			r.Issues++
			slog.WarnContext(ctx, "Read Game statistics failed", "project_id", record.ID, "story_id", story.ID, "error", err)
			continue
		}
		if act.Story.Preview {
			continue
		}
		item, activeDays := GameStory{ID: act.Story.ID, ProjectID: record.ID, Name: act.Story.Title, Turns: len(act.TurnTimes), NewBranches: act.NewBranches}, map[string]bool{}
		r.Game.NewBranches += act.NewBranches
		for _, at := range act.TurnTimes {
			date := at.In(from.Location()).Format(time.DateOnly)
			activeDays[date] = true
			if date > item.LastActiveDate {
				item.LastActiveDate = date
			}
			r.Game.Days[dayIndex[date]].Turns++
		}
		item.ActiveDays = len(activeDays)
		r.Game.Stories = append(r.Game.Stories, item)
	}
}
