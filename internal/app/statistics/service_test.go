package statistics

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"denova/internal/app/projectbook"
	"denova/internal/interactive"
	"denova/internal/project"
	stats "denova/internal/statistics"
)

func setupStatsProject(t *testing.T, root string, reg *project.Registry, kind project.Type, name string) (project.Record, project.Layout) {
	t.Helper()
	content := filepath.Join(root, "projects", name)
	if err := os.MkdirAll(content, 0o700); err != nil {
		t.Fatal(err)
	}
	rec, err := reg.Add(content, kind, name)
	if err != nil {
		t.Fatal(err)
	}
	layout, err := reg.EnsureStore(rec)
	if err != nil {
		t.Fatal(err)
	}
	return rec, layout
}

func TestObservedSavedChangesAndBaselines(t *testing.T) {
	ctx, root := context.Background(), t.TempDir()
	reg := project.NewRegistry(root)
	rec, layout := setupStatsProject(t, root, reg, project.TypeBook, "Book")
	_ = os.MkdirAll(filepath.Join(layout.ContentRoot, "chapters"), 0o700)
	books := projectbook.NewService(reg)
	svc := New(reg, books)
	t.Cleanup(svc.Close)

	save := func(words int) {
		t.Helper()
		_ = os.WriteFile(filepath.Join(layout.ContentRoot, "chapters", "chapter1.md"), []byte(strings.Repeat("文", words)), 0o600)
		books.InvalidateSummary(rec.ID, nil, true)
	}
	observe := func(mode observationMode) {
		t.Helper()
		if _, err := svc.observe(ctx, rec, layout, mode); err != nil {
			t.Fatal(err)
		}
	}
	save(100)
	observe(resyncBaseline)
	save(130)
	observe(snapshotOnly)
	observe(savedChange)
	save(80)
	observe(savedChange)
	save(150)
	observe(resyncBaseline)
	svc.Close()
	svc = New(reg, books)
	t.Cleanup(svc.Close)
	save(180)
	observe(resyncBaseline)
	save(190)
	observe(savedChange)

	report, err := svc.Query(ctx, rec.ID, 1, time.UTC, time.Now())
	if err != nil || len(report.Writing.Projects) != 1 || report.Writing.Projects[0].Words != 190 {
		t.Fatalf("manuscript = %+v err=%v", report.Writing.Projects, err)
	}
	if delta := report.Writing.Days[0].Delta; delta == nil || *delta != -10 {
		t.Fatalf("delta = %v want -10", delta)
	}
}

func TestProjectScopeViewerMidnightAndPercentiles(t *testing.T) {
	root := t.TempDir()
	reg := project.NewRegistry(root)
	recA, layA := setupStatsProject(t, root, reg, project.TypeGeneral, "A")
	_, layB := setupStatsProject(t, root, reg, project.TypeGeneral, "B")
	for i, lay := range []project.Layout{layA, layB} {
		name := []string{"A", "B"}[i]
		for _, at := range []time.Time{time.Date(2026, 10, 25, 15, 59, 0, 0, time.UTC), time.Date(2026, 10, 25, 16, 1, 0, 0, time.UTC)} {
			if err := stats.AppendCall(lay.StoreRoot, stats.Call{ID: name, At: at, Kind: stats.ModelCall, Model: name, Runtime: "native", Usage: &stats.Usage{Total: 10}}); err != nil {
				t.Fatal(err)
			}
		}
	}
	svc := New(reg, projectbook.NewService(reg))
	defer svc.Close()
	sh := time.FixedZone("Asia/Shanghai", 480*60)
	now := time.Date(2026, 10, 26, 1, 0, 0, 0, time.UTC)
	if rep, err := svc.Query(context.Background(), recA.ID, 1, sh, now); err != nil || rep.Usage.Totals.Requests != 1 || rep.Usage.Totals.Tokens != 10 || rep.Usage.Days[0].Date != "2026-10-26" || len(rep.Usage.Models) != 1 {
		t.Fatalf("scoped midnight = %+v err=%v", rep.Usage, err)
	}
	if rep, err := svc.Query(context.Background(), "", 1, sh, now); err != nil || rep.Usage.Totals.Requests != 2 || rep.Usage.Totals.Tokens != 20 {
		t.Fatalf("global usage = %+v err=%v", rep.Usage.Totals, err)
	}
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	for _, at := range []time.Time{time.Date(2026, 11, 1, 3, 59, 0, 0, time.UTC), time.Date(2026, 11, 1, 4, 1, 0, 0, time.UTC), time.Date(2026, 11, 2, 4, 59, 0, 0, time.UTC)} {
		_ = stats.AppendCall(layA.StoreRoot, stats.Call{ID: "dst", At: at, Kind: stats.ModelCall, Runtime: "native"})
	}
	if rep, err := svc.Query(context.Background(), recA.ID, 1, ny, time.Date(2026, 11, 1, 17, 0, 0, 0, time.UTC)); err != nil || rep.Usage.Totals.Requests != 2 {
		t.Fatalf("DST usage = %+v err=%v", rep.Usage.Totals, err)
	}

	// Percentiles & runtime/date boundaries
	root2 := t.TempDir()
	reg2 := project.NewRegistry(root2)
	recU, layU := setupStatsProject(t, root2, reg2, project.TypeGeneral, "Usage")
	at := time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)
	for i := int64(1); i <= 20; i++ {
		_ = stats.AppendCall(layU.StoreRoot, stats.Call{ID: "native", At: at, Kind: stats.ModelCall, Runtime: "native", Model: "model", DurationMS: i * 100, Failed: i == 20, Usage: &stats.Usage{Prompt: 10, Output: 2}})
	}
	_ = stats.AppendCall(layU.StoreRoot, stats.Call{ID: "opaque", At: at, Kind: stats.RuntimeTurn, Runtime: "codex", Model: "model", DurationMS: 99999})
	_ = stats.AppendCall(layU.StoreRoot, stats.Call{ID: "yesterday", At: at.Add(-24 * time.Hour), Kind: stats.ModelCall, Runtime: "native", Model: "model", DurationMS: 0})
	svc2 := New(reg2, projectbook.NewService(reg2))
	defer svc2.Close()
	checkLat := func(sum UsageSummary, p50, p95 int64) {
		t.Helper()
		if sum.LatencyP50MS == nil || *sum.LatencyP50MS != p50 || sum.LatencyP95MS == nil || *sum.LatencyP95MS != p95 {
			t.Fatalf("latency = %+v, want %d/%d", sum, p50, p95)
		}
	}
	rep, err := svc2.Query(context.Background(), recU.ID, 1, time.UTC, at)
	if err != nil {
		t.Fatal(err)
	}
	checkLat(rep.Usage.Totals, 1000, 1900)
	checkLat(rep.Usage.Days[0].UsageSummary, 1000, 1900)
	if rep.Usage.Totals.Requests != 20 || rep.Usage.Totals.ExternalTurns != 1 || rep.Usage.Totals.UnknownUsage != 1 || rep.Usage.Totals.FailedRequests != 1 || rep.Usage.Totals.Tokens != 240 || len(rep.Usage.Models) != 2 {
		t.Fatalf("usage = %+v models=%+v", rep.Usage.Totals, rep.Usage.Models)
	}
	for _, m := range rep.Usage.Models {
		if m.Runtime == "native" {
			checkLat(m.UsageSummary, 1000, 1900)
		} else if m.LatencyP50MS != nil || m.LatencyP95MS != nil {
			t.Fatalf("opaque turn has latency: %+v", m)
		}
	}
	rep, _ = svc2.Query(context.Background(), recU.ID, 1, time.UTC, at.Add(-24*time.Hour))
	checkLat(rep.Usage.Totals, 0, 0)
	if rep, err = svc2.Query(context.Background(), recU.ID, 1, time.UTC, at.Add(-48*time.Hour)); err != nil || rep.Usage.Totals.LatencyP50MS != nil || rep.Usage.Totals.LatencyP95MS != nil {
		t.Fatalf("empty period = %+v err=%v", rep.Usage.Totals, err)
	}
}

func TestGameStatisticsProjectScopePreviewAndPartialSources(t *testing.T) {
	root := t.TempDir()
	reg := project.NewRegistry(root)
	var projects []project.Record
	var layouts []project.Layout
	for _, name := range []string{"First", "Second"} {
		rec, lay := setupStatsProject(t, root, reg, project.TypeGeneral, name)
		projects, layouts = append(projects, rec), append(layouts, lay)
		st := interactive.NewStore(lay.ContentRoot)
		for _, preview := range []bool{false, true} {
			story, err := st.CreateStory(interactive.CreateStoryRequest{Title: "Same title", Preview: preview})
			if err != nil {
				t.Fatal(err)
			}
			turn, err := st.AppendTurn(story.ID, interactive.AppendTurnRequest{BranchID: "main", Narrative: "Opening."})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := st.CreateBranch(story.ID, interactive.CreateBranchRequest{ParentEventID: turn.ID, Title: "Alternative"}); err != nil {
				t.Fatal(err)
			}
		}
		_ = st.Close()
	}
	svc := New(reg, projectbook.NewService(reg))
	defer svc.Close()
	loc := time.FixedZone("Asia/Shanghai", 480*60)
	read := func(id string, wantStories, wantTurns, wantIssues int) {
		t.Helper()
		rep, err := svc.Query(context.Background(), id, 7, loc, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		turns, today := 0, time.Now().In(loc).Format(time.DateOnly)
		for _, d := range rep.Game.Days {
			turns += d.Turns
			if d.Turns > 0 && d.Date != today {
				t.Fatalf("bucket = %+v", d)
			}
		}
		if len(rep.Game.Stories) != wantStories || turns != wantTurns || rep.Game.NewBranches != wantStories || rep.Issues != wantIssues {
			t.Fatalf("game report = %+v issues=%d", rep.Game, rep.Issues)
		}
		for _, st := range rep.Game.Stories {
			if st.ActiveDays != 1 || st.LastActiveDate != today || st.NewBranches != 1 || (id != "" && st.ProjectID != id) {
				t.Fatalf("story = %+v", st)
			}
		}
	}
	read("", 2, 2, 0)
	read(projects[0].ID, 1, 1, 0)
	_ = os.WriteFile(filepath.Join(layouts[1].ContentRoot, "interactive", "story", "index.json"), []byte("broken"), 0o600)
	read("", 1, 1, 1)
}
