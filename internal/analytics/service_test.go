package analytics

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alfredxw/denova/agent"
	"github.com/alfredxw/denova/agent/engine/execution"
	agentmodel "github.com/alfredxw/denova/agent/model"
	"github.com/alfredxw/denova/agent/model/providers"
	"github.com/alfredxw/denova/agent/model/stream"
	"github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
	"github.com/google/uuid"
)

type collector struct {
	mu     sync.Mutex
	events []event
	bodies []string
}

func openCollector(t *testing.T, path string) (*Service, *collector) {
	t.Helper()
	c := &collector{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Content-Type") != "application/json" {
			t.Error("missing JSON content type")
		}
		var raw json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&raw); err != nil {
			t.Error(err)
		}
		var e event
		if err := json.Unmarshal(raw, &e); err != nil {
			t.Error(err)
		}
		c.mu.Lock()
		c.events = append(c.events, e)
		c.bodies = append(c.bodies, string(raw))
		c.mu.Unlock()
		_, _ = w.Write([]byte(`{"status":"Ok"}`))
	}))
	t.Cleanup(server.Close)
	s, err := Open(Options{Version: "0.6.3", StatePath: path, Endpoint: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s, c
}

func (c *collector) snapshot() []event {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.events)
}

func awaitEvents(t *testing.T, c *collector, count int) []event {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		if events := c.snapshot(); len(events) >= count {
			return events
		}
	}
	t.Fatalf("expected %d events, received %d", count, len(c.snapshot()))
	return nil
}

func eventsNamed(events []event, name string) (found []event) {
	for _, e := range events {
		if e.Event == name {
			found = append(found, e)
		}
	}
	return found
}

func TestPostHogConsentProtocolAndActivityCounts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "analytics.json")
	s, c := openCollector(t, path)
	s.Opened()
	s.Activity(Writing)
	if len(c.snapshot()) != 0 || len(s.queue) != 0 {
		t.Fatal("collected before acknowledgement")
	}
	if _, err := s.SetEnabled(true); err != nil {
		t.Fatal(err)
	}
	s.Opened()
	s.Opened()
	s.Activity(Writing)
	s.Activity(Writing)
	s.Activity(Game)
	events := awaitEvents(t, c, 9)
	for name, count := range map[string]int{"app_first_seen": 1, "app_opened": 1, "app_first_active": 1, "app_active_day": 1, "feature_active": 2, "feature_used": 3} {
		if got := len(eventsNamed(events, name)); got != count {
			t.Fatalf("%s count=%d; events=%+v", name, got, events)
		}
	}
	for _, e := range events {
		if e.APIKey != projectToken || !strings.HasPrefix(e.DistinctID, "app_") || e.Timestamp.IsZero() ||
			e.Properties.AppVersion != "0.6.3" || e.Properties.OS != runtime.GOOS || e.Properties.Source != "app" || e.Properties.SchemaVersion != 2 {
			t.Fatalf("invalid capture: %+v", e)
		}
		var raw map[string]any
		body, _ := json.Marshal(e)
		_ = json.Unmarshal(body, &raw)
		if len(raw) != 5 {
			t.Fatalf("unexpected envelope: %s", body)
		}
	}
	id := s.state.ID
	s.Close()
	restored, c2 := openCollector(t, path)
	restored.Opened()
	restored.Activity(Writing)
	restarted := awaitEvents(t, c2, 2)
	if restored.state.ID != id || len(eventsNamed(restarted, "app_first_seen")) != 0 || len(eventsNamed(restarted, "feature_active")) != 0 || len(eventsNamed(restarted, "app_active_day")) != 0 {
		t.Fatalf("restart changed identity or duplicated daily counters: %+v", restarted)
	}
}

func TestMigrationPreservesIdentityConsentAndCohort(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		t.Run(fmt.Sprint(enabled), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "analytics.json")
			identity, first := "app_"+uuid.NewString(), "2026-10-18"
			if err := saveState(path, state{Format: 1, ID: identity, Enabled: enabled, NoticeSeen: true, FirstActive: first, Day: time.Now().UTC().Format("2006-01-02"), Features: []Feature{Writing}, Week: "2026-W43", Month: "2026-10", Retention: []int{1}}); err != nil {
				t.Fatal(err)
			}
			s, c := openCollector(t, path)
			s.Activity(Writing)
			if !enabled {
				if len(s.queue) != 0 || len(c.snapshot()) != 0 {
					t.Fatal("disabled migration collected")
				}
				return
			}
			if s.Preferences().NoticeSeen || len(s.queue) != 0 || len(c.snapshot()) != 0 {
				t.Fatal("migration sent before acknowledging the new collector")
			}
			if _, err := s.SetEnabled(true); err != nil {
				t.Fatal(err)
			}
			s.Activity(Writing)
			events := awaitEvents(t, c, 4)
			for _, e := range events {
				if e.DistinctID != identity || e.Properties.CohortDate != first || e.Properties.CohortOrigin != "migrated" || e.Properties.FirstAppVersion != "unknown" {
					t.Fatalf("migration changed cohort: %+v", e)
				}
			}
			if len(eventsNamed(events, "app_first_active")) != 0 {
				t.Fatal("existing instance counted as new")
			}
		})
	}
}

func TestDailyActivityCoreValueAndRuns(t *testing.T) {
	// UTC daily activity & core value
	s, c := openCollector(t, filepath.Join(t.TempDir(), "analytics.json"))
	_, _ = s.SetEnabled(true)
	first := time.Date(2026, 12, 31, 23, 59, 0, 0, time.UTC)
	s.mu.Lock()
	for _, day := range []int{0, 0, 1, 7, 30} {
		s.trackUseLocked(Writing, eventData{Operation: "read", Trigger: User}, first.AddDate(0, 0, day))
	}
	s.mu.Unlock()
	events := awaitEvents(t, c, 15)
	if len(eventsNamed(events, "app_active_day")) != 4 || len(eventsNamed(events, "feature_used")) != 5 || len(eventsNamed(events, "app_activated")) != 0 {
		t.Fatalf("invalid activity counts: %+v", events)
	}
	s.ContentEdited()
	s.ContentEdited()
	events = awaitEvents(t, c, 21)
	if len(eventsNamed(events, "app_activated")) != 1 || len(eventsNamed(events, "core_active_day")) != 1 {
		t.Fatal("edits did not produce deduplicated value metrics")
	}

	// Paired run start & failure without raw error text
	s2, c2 := openCollector(t, filepath.Join(t.TempDir(), "run.json"))
	_, _ = s2.SetEnabled(true)
	run := s2.BeginRun(Writing, Native, User)
	run.Fail(fmt.Errorf("wrapped: %w", &providers.APIError{StatusCode: 429, Message: "private manuscript secret-api-key https://private.example"}))
	run.Finish(Success)
	events = awaitEvents(t, c2, 6)
	starts, ends := eventsNamed(events, "feature_used"), eventsNamed(events, "feature_failed")
	if len(starts) != 1 || len(ends) != 1 || starts[0].Properties.RunID == "" || starts[0].Properties.RunID != ends[0].Properties.RunID ||
		ends[0].Properties.ErrorCode != ErrorRateLimit || ends[0].Properties.DurationMS == nil || len(eventsNamed(events, "app_activated")) != 0 {
		t.Fatalf("invalid run failure events: %+v", events)
	}
	for _, e := range events {
		if body, _ := json.Marshal(e); strings.Contains(string(body), "private") || strings.Contains(string(body), "secret-api-key") {
			t.Fatal("raw error crossed exporter")
		}
	}

	// Scheduled runs and interrupted runs
	s3, c3 := openCollector(t, filepath.Join(t.TempDir(), "sched.json"))
	_, _ = s3.SetEnabled(true)
	sched := s3.BeginRun(Automation, Codex, Scheduled)
	sched.started = time.Now().Add(-25 * time.Hour)
	sched.Finish(Success)
	events = awaitEvents(t, c3, 2)
	if events[1].Properties.DurationMS == nil || *events[1].Properties.DurationMS < 25*time.Hour.Milliseconds() || s3.state.FirstActive != "" || s3.state.PostHogSeen != "" {
		t.Fatalf("automation inflated activity: %+v", events)
	}
	for _, result := range []Result{Cancelled, Suspended, Preempted} {
		s3.BeginRun(Game, Claude, User).Finish(result)
	}
	events = awaitEvents(t, c3, 12)
	if len(eventsNamed(events, "feature_ended")) != 3 || len(eventsNamed(events, "feature_failed")) != 0 || len(eventsNamed(events, "app_activated")) != 0 {
		t.Fatalf("interruption counted as success/failure: %+v", events)
	}

	// Successful runs activate each feature once + zero duration serialization
	s4, c4 := openCollector(t, filepath.Join(t.TempDir(), "ok.json"))
	_, _ = s4.SetEnabled(true)
	for _, feature := range []Feature{Writing, Writing, Game} {
		s4.BeginRun(feature, Native, User).Finish(Success)
	}
	events = awaitEvents(t, c4, 15)
	if len(eventsNamed(events, "feature_completed")) != 3 || len(eventsNamed(events, "app_activated")) != 2 || len(eventsNamed(events, "core_active_day")) != 2 {
		t.Fatalf("invalid successful work metrics: %+v", events)
	}
	var value eventData
	if err := json.Unmarshal([]byte(`{"duration_ms":0}`), &value); err != nil {
		t.Fatal(err)
	}
	if raw, _ := json.Marshal(value); !strings.Contains(string(raw), `"duration_ms":0`) {
		t.Fatal("zero duration omitted")
	}
}

func TestClosedPayloadsErrorClassificationAndFencing(t *testing.T) {
	s, c := openCollector(t, filepath.Join(t.TempDir(), "closed.json"))
	_, _ = s.SetEnabled(true)
	s.SettingChanged("api_key", "private")
	s.SettingChanged("theme", "private")
	s.ClientError("private")
	s.APIError(Game, "private route", ErrorHTTP, 503)
	s.APIError(Game, "read", "private error", 503)
	if len(s.queue) != 0 || len(c.snapshot()) != 0 {
		t.Fatal("unapproved properties admitted")
	}
	s.SettingChanged("theme", "dark")
	s.ClientError(ErrorRender)
	s.APIError(Game, "read", ErrorHTTP, 503)
	s.RecoveredPanic()
	events := awaitEvents(t, c, 4)
	want := eventData{AppVersion: "0.6.3", OS: runtime.GOOS, Source: "app", SchemaVersion: 2, SettingName: "theme", SettingValue: "dark"}
	if !reflect.DeepEqual(events[0].Properties, want) || events[1].Properties.ErrorSource != Frontend ||
		events[2].Properties.StatusCode != 503 || events[2].Properties.Operation != "read" || events[3].Properties.ErrorCode != ErrorPanic || s.state.FirstActive != "" {
		t.Fatalf("invalid diagnostic events: %+v", events)
	}

	for _, tc := range []struct {
		err  error
		want ErrorCode
	}{
		{context.DeadlineExceeded, ErrorTimeout}, {context.Canceled, ErrorCancelled}, {os.ErrPermission, ErrorPermission}, {os.ErrNotExist, ErrorNotFound},
		{&providers.APIError{StatusCode: 401}, ErrorAuthentication}, {&providers.APIError{StatusCode: 503}, ErrorProvider},
		{&providers.APIError{StatusCode: 400}, ErrorInvalidRequest}, {errors.New("401 private error"), ErrorUnknown},
	} {
		if got := classifyError(tc.err); got != tc.want {
			t.Fatalf("classification=%s, want %s", got, tc.want)
		}
	}

	// Failed disable still fences collection
	failPath := filepath.Join(t.TempDir(), "fence.json")
	sf, cf := openCollector(t, failPath)
	_, _ = sf.SetEnabled(true)
	run := sf.BeginRun(Automation, Native, Scheduled)
	before := awaitEvents(t, cf, 1)
	sf.path = t.TempDir()
	if _, err := sf.SetEnabled(false); err == nil || sf.Preferences().Enabled {
		t.Fatal("failed disable should return error and disable collection")
	}
	run.Finish(Success)
	sf.Activity(Game)
	if len(sf.queue) > 0 || len(cf.snapshot()) != len(before) {
		t.Fatal("activity escaped failed preference write")
	}
	sf.path = failPath
	if _, err := sf.SetEnabled(false); err != nil {
		t.Fatal(err)
	}
	if stored, err := loadState(failPath); err != nil || stored.Enabled {
		t.Fatalf("retry did not persist disabled preference: %+v %v", stored, err)
	}
}

type cancelTransport struct {
	started, cancelled chan struct{}
	once               sync.Once
}

func (tr *cancelTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	tr.once.Do(func() { close(tr.started) })
	<-r.Context().Done()
	close(tr.cancelled)
	return nil, r.Context().Err()
}

func TestDisableCancelsDeliveryAndSourceBuildsNeverCollect(t *testing.T) {
	tr := &cancelTransport{started: make(chan struct{}), cancelled: make(chan struct{})}
	s, err := Open(Options{Version: "0.6.0", StatePath: filepath.Join(t.TempDir(), "analytics.json"), Client: &http.Client{Transport: tr}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	_, _ = s.SetEnabled(true)
	run := s.BeginRun(Writing, Native, User)
	select {
	case <-tr.started:
	case <-time.After(time.Second):
		t.Fatal("delivery did not start")
	}
	_, _ = s.SetEnabled(false)
	select {
	case <-tr.cancelled:
	case <-time.After(time.Second):
		t.Fatal("delivery was not cancelled")
	}
	s.Activity(Game)
	_, _ = s.SetEnabled(true)
	run.Finish(Success)
	if len(s.queue) != 0 {
		t.Fatal("disabled generation replayed")
	}
	_, _ = s.SetEnabled(false)
	if stored, err := loadState(s.path); err != nil || stored.Enabled || !stored.NoticeSeen {
		t.Fatalf("disabled preference not persisted: %+v %v", stored, err)
	}

	devPath := filepath.Join(t.TempDir(), "dev.json")
	dev, err := Open(Options{Version: "dev", StatePath: devPath})
	if err != nil {
		t.Fatal(err)
	}
	defer dev.Close()
	_, _ = dev.SetEnabled(true)
	dev.Activity(Writing)
	if _, err = os.Stat(devPath); !os.IsNotExist(err) || dev.Preferences().Available || len(dev.queue) > 0 {
		t.Fatal("source build accessed host statistics")
	}
	_ = os.WriteFile(devPath, []byte("invalid preserved state"), 0o600)
	if _, err = Open(Options{Version: "0.6.0", StatePath: devPath}); err == nil {
		t.Fatal("corrupt state overwritten")
	}
	if data, _ := os.ReadFile(devPath); string(data) != "invalid preserved state" {
		t.Fatal("corrupt state changed")
	}
}

type receiptTransport struct {
	status int
	body   string
}

func (r receiptTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: r.status, Body: io.NopCloser(strings.NewReader(r.body)), Header: make(http.Header)}, nil
}

func TestCaptureRequiresSuccessfulReceiptAndNoQuotaLimit(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
		rejected   bool
	}{
		{"cloud receipt", `{"status":"Ok"}`, 200, false},
		{"numeric receipt", `{"status":1}`, 200, false},
		{"http only", `{}`, 200, true},
		{"quota limited", `{"status":"Ok","quota_limited":["events"]}`, 200, true},
		{"rejected", `{"status":1}`, 400, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var output bytes.Buffer
			prev := slog.Default()
			slog.SetDefault(slog.New(slog.NewJSONHandler(&output, nil)))
			defer slog.SetDefault(prev)
			s := &Service{available: true, state: state{Enabled: true, NoticeSeen: true, ID: "test"}, sendContext: context.Background(),
				client: &http.Client{Transport: receiptTransport{status: tc.status, body: tc.body}}, endpoint: "https://collector.example/i/v0/e"}
			s.send(queuedEvent{event: event{Event: "test"}})
			if got := strings.Contains(output.String(), "analytics_delivery_rejected"); got != tc.rejected {
				t.Fatalf("receipt rejection=%v, want %v; logs=%s", got, tc.rejected, output.String())
			}
		})
	}
}

type failingNativeModel struct{ cause error }

func (m failingNativeModel) Generate(context.Context, []*schema.Message, ...agentmodel.ModelOption) (*schema.Message, error) {
	return nil, m.cause
}
func (m failingNativeModel) Stream(context.Context, []*schema.Message, ...agentmodel.ModelOption) (*stream.StreamReader[*schema.Message], error) {
	return nil, m.cause
}

func TestNativeRunFailureAnalytics(t *testing.T) {
	for _, tc := range []struct {
		name  string
		cause error
		code  ErrorCode
	}{
		{"authentication", &providers.APIError{StatusCode: 401}, ErrorAuthentication},
		{"rate_limit", &providers.APIError{StatusCode: 429}, ErrorRateLimit},
		{"timeout", context.DeadlineExceeded, ErrorTimeout},
		{"network", &net.OpError{Op: "read", Net: "tcp", Err: errors.New("private diagnostic")}, ErrorNetwork},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			owner, err := agent.New(ctx, agent.Definition{Name: "failure", Model: failingNativeModel{tc.cause}, Execution: execution.ExecutionPolicy{ModelMaxAttempts: 1}})
			if err != nil {
				t.Fatal(err)
			}
			defer owner.Close(context.Background())
			session, err := owner.Session(ctx, agentsession.Named("failure"))
			if err != nil {
				t.Fatal(err)
			}
			run, err := session.Run(ctx, schema.Text("private user input"))
			if err != nil {
				t.Fatal(err)
			}
			result, runErr := run.Wait(ctx)
			if result.Status != schema.ResultFailed || runErr == nil || !errors.Is(runErr, tc.cause) {
				t.Fatalf("result=%+v error=%v", result, runErr)
			}
			s, c := openCollector(t, filepath.Join(t.TempDir(), "analytics.json"))
			_, _ = s.SetEnabled(true)
			s.BeginRun(Automation, Native, Scheduled).Fail(runErr)
			events := awaitEvents(t, c, 2)
			if failures := eventsNamed(events, "feature_failed"); len(failures) != 1 || failures[0].Properties.ErrorCode != tc.code {
				t.Fatalf("expected %s, events=%+v", tc.code, events)
			}
			c.mu.Lock()
			defer c.mu.Unlock()
			for _, body := range c.bodies {
				if strings.Contains(body, "private") {
					t.Fatalf("uploaded diagnostic or content: %s", body)
				}
			}
		})
	}
}
