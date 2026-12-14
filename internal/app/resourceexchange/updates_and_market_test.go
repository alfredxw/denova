package resourceexchange

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"denova/internal/agents/skills"
	"denova/internal/platform"
	"denova/internal/revisionfile"
)

func TestUpdateDecisionMatrix(t *testing.T) {
	for _, tc := range []struct {
		name, source, local, incoming, choice, state string
		apply, acknowledge                           bool
	}{
		{"unchanged", "base", "base", "base", "", "unchanged", false, true},
		{"remote only", "next", "base", "next", "", "update", true, true},
		{"local only", "base", "mine", "base", "", "keep", false, true},
		{"converged", "next", "next", "next", "", "unchanged", false, true},
		{"conflict", "next", "mine", "next", "", "conflict", false, false},
		{"keep conflict", "next", "mine", "next", "keep", "keep", false, true},
		{"replace conflict", "next", "mine", "next", "remote", "update", true, true},
		{"deleted locally", "base", "missing", "base", "", "keep", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := updateReview{choices: map[string]map[string]string{"r": {"": tc.choice}}}
			apply, ack := r.decide("r", "", "Resource", "base", tc.source, "base", tc.local, tc.incoming)
			if apply != tc.apply || ack != tc.acknowledge || r.items[0].State != tc.state {
				t.Fatalf("got apply=%v ack=%v state=%s", apply, ack, r.items[0].State)
			}
		})
	}
}

func TestFileAndAutomaticUpdatesWithDependencyGuards(t *testing.T) {
	ctx := context.Background()
	s := testService(t)
	src := Source{Kind: "github", URL: "https://github.com/author/review", Ref: "main", Path: "examples/story", Commit: strings.Repeat("a", 40)}
	makePreview := func(text string) Preview {
		m := Manifest{
			Format: "denova.resource-pack", SchemaVersion: 1, Package: PackageInfo{ID: "review", Name: "Review"},
			Resources: []Resource{
				{ID: "base", Kind: "skill", Path: "base"},
				{ID: "dependent", Kind: "skill", Path: "dependent", Requires: []string{"base"}},
				{ID: "independent", Kind: "skill", Path: "independent"},
			},
		}
		files := map[string][]byte{"denova-pack.json": jsonBytes(t, m)}
		for _, n := range []string{"base", "dependent", "independent"} {
			files[n+"/SKILL.md"] = []byte(skills.DefaultContent(n, text))
		}
		p, err := s.previewFiles(ctx, src, files)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	p := makePreview("Before")
	req := PlanRequest{PreviewID: p.ID, CandidateID: p.Candidates[0].ID, Resources: []string{"dependent", "independent"}, UpdateMode: "auto_apply"}
	_, inst := mustPlanApply(t, s, req)

	// Local edit on base blocks dependent while independent still updates via UpdateDue.
	_ = os.WriteFile(filepath.Join(s.root, "skills", "base", "SKILL.md"), []byte(skills.DefaultContent("base", "Mine")), 0o600)
	p2 := makePreview("After")
	item, snap, _ := s.loadInstallation(ctx, inst.ID)
	item.CheckedAt, item.RemoteState, item.PendingPreviewID = time.Now().UTC(), "update_available", p2.ID
	recFile, _ := resolveTarget(s.root, s.registry, installationTarget(item.ID))
	_, _ = revisionfile.ReplaceIfRevision(ctx, recFile, snap.Revision, jsonBytes(t, item), revisionfile.Options{})

	// Busy apply retains pending preview across restart.
	calls := 0
	s.UpdateDue(ctx, time.Now(), func(context.Context, string) (Installation, error) { calls++; return Installation{}, ErrResourcesBusy })
	if _, _, err := s.loadPreview(p2.ID); calls != 1 || err != nil {
		t.Fatalf("busy retry lost pending preview: calls=%d err=%v", calls, err)
	}
	s = New(s.root, s.registry, s.catalog, platform.New(s.root, s.registry))
	s.UpdateDue(ctx, time.Now(), s.Apply)
	for name, want := range map[string]string{"base": "Mine", "dependent": "Before", "independent": "After"} {
		if raw, _ := os.ReadFile(filepath.Join(s.root, "skills", name, "SKILL.md")); string(raw) != skills.DefaultContent(name, want) {
			t.Fatalf("%s mismatch: %s", name, raw)
		}
	}

	// File upload update preserves remote tracking, rejects wrong source, and detects post-plan added skill files.
	p3 := makePreview("After")
	req.PreviewID, req.CandidateID, req.InstallationID = p3.ID, p3.Candidates[0].ID, inst.ID
	req.Resolutions = map[string]map[string]string{"base": {"": "remote"}}
	guardPlan, err := s.Plan(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	extra := filepath.Join(s.root, "skills", "base", "my-script.txt")
	_ = os.WriteFile(extra, []byte("new work"), 0o600)
	if _, err := s.Apply(ctx, guardPlan.ID); !errors.Is(err, ErrLocalModified) {
		t.Fatalf("expected ErrLocalModified on post-plan skill file: %v", err)
	}
	// Re-plan, apply, and restore recovers my-script.txt.
	appliedPlan, _ := mustPlanApply(t, s, req)
	if _, err := os.Stat(extra); !os.IsNotExist(err) {
		t.Fatal("replacement kept untracked file")
	}
	rest, err := s.PlanRestore(ctx, appliedPlan.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Apply(ctx, rest.ID); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(extra); err != nil || string(raw) != "new work" {
		t.Fatalf("restore lost local script: %q %v", raw, err)
	}
	// Switching to manual prevents automatic UpdateDue runs.
	if err := s.SetUpdateMode(ctx, inst.ID, "manual"); err != nil {
		t.Fatal(err)
	}
	s.UpdateDue(ctx, time.Now().Add(48*time.Hour), func(context.Context, string) (Installation, error) {
		t.Fatal("manual subscription updated automatically")
		return Installation{}, nil
	})
	// Wrong remote source rejected.
	otherSrc := src
	otherSrc.URL += "-other"
	pOther, _ := s.previewFiles(ctx, otherSrc, map[string][]byte{"denova-pack.json": jsonBytes(t, Manifest{Format: "denova.resource-pack", SchemaVersion: 1, Package: PackageInfo{ID: "review", Name: "Review"}, Resources: []Resource{{ID: "base", Kind: "skill", Path: "base"}}}), "base/SKILL.md": []byte(skills.DefaultContent("base", "X"))})
	if _, err := s.Plan(ctx, PlanRequest{PreviewID: pOther.ID, CandidateID: pOther.Candidates[0].ID, Resources: []string{"base"}, InstallationID: inst.ID}); !errors.Is(err, ErrSourceChanged) {
		t.Fatalf("expected ErrSourceChanged: %v", err)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestMarketProxyCacheOfflineAndValidation(t *testing.T) {
	ctx := context.Background()
	var connects atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		connects.Add(1)
		http.Error(w, "offline", http.StatusBadGateway)
	}))
	t.Cleanup(proxy.Close)
	for _, k := range []string{"HTTPS_PROXY", "https_proxy"} {
		t.Setenv(k, proxy.URL)
	}
	for _, k := range []string{"NO_PROXY", "no_proxy"} {
		t.Setenv(k, "")
	}
	mProxy := NewMarket(t.TempDir())
	mProxy.client.Timeout = time.Second
	if _, err := mProxy.Catalog(ctx, CatalogURL, true); err == nil || connects.Load() != 1 {
		t.Fatalf("proxy bypassed: connects=%d err=%v", connects.Load(), err)
	}

	cat := Catalog{SchemaVersion: 1, Entries: []MarketEntry{{
		ID: "writing", Name: map[string]string{"en-US": "Writing"}, Description: map[string]string{"en-US": "Skill"},
		Author: "Author", Format: "skill", Kinds: []string{"skill"}, Tags: []string{"writing"}, UpdatedAt: "2026-09-24",
		Discovery: "github_topic", Source: Source{Kind: "github", URL: "https://github.com/author/skills", Ref: "main"},
	}}}
	m := NewMarket(t.TempDir())
	bodyBytes, _ := json.Marshal(cat)
	body, calls, fail := string(bodyBytes), 0, false
	m.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls++
		if fail {
			return nil, errors.New("offline")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	first, err := m.Catalog(ctx, CatalogURL, false)
	if err != nil || len(first.Entries) != 1 || calls != 1 {
		t.Fatalf("first fetch: %+v %v", first, err)
	}
	if _, err := m.Catalog(ctx, CatalogURL, false); err != nil || calls != 1 {
		t.Fatal("fresh cache refetched")
	}
	fail = true
	if stale, err := m.Catalog(ctx, CatalogURL, true); err != nil || !stale.Stale || len(stale.Entries) != 1 {
		t.Fatalf("offline fallback failed: %+v %v", stale, err)
	}
	fail, body = false, `{"schema_version":2,"entries":[]}`
	if bad, err := m.Catalog(ctx, CatalogURL, true); err != nil || !bad.Stale || len(bad.Entries) != 1 {
		t.Fatalf("invalid refresh replaced cache: %+v %v", bad, err)
	}
	// Validation checks.
	dup := cat
	dup.Entries = append(slices.Clone(cat.Entries), cat.Entries[0])
	if validateCatalog(dup) == nil {
		t.Fatal("duplicate entry accepted")
	}
	for _, s := range []Source{{Kind: "github", URL: "https://user:pass@github.com/a/b"}, {Kind: "https_zip", URL: "http://example.com/a.zip"}, {Kind: "command", URL: "https://example.com"}} {
		if validateSource(s) == nil {
			t.Fatalf("invalid source accepted: %+v", s)
		}
	}
}
