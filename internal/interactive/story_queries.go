package interactive

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	interactivestate "denova/internal/interactive/state"
	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

const (
	DefaultStoryHistorySearchLimit = 8
	DefaultStoryHistoryResultBytes = 1024 * 1024
	storyHistoryUserExcerptRunes   = 320
	storyHistoryNarrativeRunes     = 1200
	storyHistoryStateSummaryRunes  = 480
	narrativeMentionPageTurns      = 20
	narrativeMentionLimit          = 20
	maxTokenUsageEventsPerAgent    = 10
)

type StoryActivity struct {
	Story       StorySummary
	TurnTimes   []time.Time
	NewBranches int
}

type NarrativeMentionPage struct {
	BranchID     string             `json:"branch_id"`
	ScannedTurns int                `json:"scanned_turns"`
	BeforeCursor string             `json:"before_cursor,omitempty"`
	HasMore      bool               `json:"has_more"`
	Hits         []NarrativeMention `json:"hits"`
}

type NarrativeMention struct {
	TurnID         string               `json:"turn_id"`
	Timestamp      string               `json:"timestamp"`
	SourceRevision string               `json:"source_revision"`
	Matches        []NarrativeTextMatch `json:"matches"`
	Truncated      bool                 `json:"truncated"`
}

type NarrativeTextMatch struct {
	Line    int    `json:"line"`
	Preview string `json:"preview"`
}

type NarrativeSource struct {
	TurnID    string `json:"turn_id"`
	Timestamp string `json:"timestamp"`
	Narrative string `json:"narrative"`
}

type StoryHistorySearchRequest struct {
	Keywords     []string `json:"keywords,omitempty"`
	Match        string   `json:"match,omitempty"`
	BeforeTurnID string   `json:"before_turn_id,omitempty"`
	Limit        int      `json:"limit,omitempty"`
	Cursor       string   `json:"cursor,omitempty"`
	MaxBytes     int      `json:"-"`
}

type StoryHistoryHit struct {
	TurnID       string   `json:"turn_id"`
	BranchID     string   `json:"branch_id"`
	Timestamp    string   `json:"timestamp"`
	UserAction   string   `json:"user_action"`
	Narrative    string   `json:"narrative"`
	StateChanges []string `json:"state_changes,omitempty"`
	Score        int      `json:"score,omitempty"`
}

type StoryHistorySearchResult struct {
	StoryID      string            `json:"story_id"`
	BranchID     string            `json:"branch_id"`
	Keywords     []string          `json:"keywords,omitempty"`
	Match        string            `json:"match"`
	Limit        int               `json:"limit"`
	ScannedTurns int               `json:"scanned_turns"`
	Truncated    bool              `json:"truncated"`
	NextCursor   string            `json:"next_cursor,omitempty"`
	Hits         []StoryHistoryHit `json:"hits"`
}

type scoredStoryHistoryHit struct {
	hit   StoryHistoryHit
	index int
}

type storyHistorySearchCursor struct {
	Version     int    `json:"v"`
	Fingerprint string `json:"f"`
	HeadTurnID  string `json:"head"`
	AfterTurnID string `json:"after_turn"`
	AfterScore  int    `json:"after_score"`
	AfterIndex  int    `json:"after_index"`
}

func (s *Store) ReadActivity(ctx context.Context, storyID string, from, until time.Time) (StoryActivity, error) {
	if err := ctx.Err(); err != nil {
		return StoryActivity{}, err
	}
	var res StoryActivity
	var branches []BranchMeta
	var heads []string
	var nodes map[string]storyModelNode
	if err := func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		release, err := s.acquireStoryReadLeaseLocked(storyID)
		if err != nil {
			return err
		}
		defer release()
		h, err := s.refreshStoryJournalLocked(storyID, false)
		if err != nil {
			return err
		}
		res.Story = storySummaryFromProjection(h.projection)
		if res.Story.Preview {
			return nil
		}
		for _, b := range h.projection.Meta.Branches {
			branches = append(branches, b)
		}
		for _, b := range h.projection.Branches {
			heads = append(heads, b.Head)
		}
		nodes = maps.Clone(h.projection.ModelNodes)
		return nil
	}(); err != nil || res.Story.Preview {
		return res, err
	}
	for _, b := range branches {
		if b.From == "" {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, b.CreatedAt)
		if err != nil {
			return StoryActivity{}, fmt.Errorf("invalid branch activity timestamp: %w", err)
		}
		if !at.Before(from) && at.Before(until) {
			res.NewBranches++
		}
	}
	visited := map[string]uint8{}
	for _, head := range heads {
		var path []string
		for id := head; id != ""; {
			if err := ctx.Err(); err != nil {
				return StoryActivity{}, err
			}
			if visited[id] == 2 {
				break
			}
			node, ok := nodes[id]
			if !ok || visited[id] == 1 {
				return StoryActivity{}, fmt.Errorf("Game activity ancestry is incomplete at %s", id)
			}
			visited[id], path = 1, append(path, id)
			if node.Count > 0 {
				at, err := time.Parse(time.RFC3339Nano, node.TurnAt)
				if err != nil {
					return StoryActivity{}, fmt.Errorf("invalid turn activity timestamp: %w", err)
				}
				if !at.Before(from) && at.Before(until) {
					res.TurnTimes = append(res.TurnTimes, at)
				}
			}
			id = node.Parent
		}
		for _, id := range path {
			visited[id] = 2
		}
	}
	slices.SortFunc(res.TurnTimes, time.Time.Compare)
	return res, nil
}

func (s *Store) FindNarrativeMentions(ctx context.Context, storyID, branchID, query, before string) (NarrativeMentionPage, error) {
	if query = strings.TrimSpace(query); query == "" || utf8.RuneCountInString(query) > 1024 {
		return NarrativeMentionPage{}, errors.New("a non-empty narrative query of at most 1024 characters is required")
	}
	if err := ctx.Err(); err != nil {
		return NarrativeMentionPage{}, err
	}
	matcher, err := regexp.Compile("(?i)" + regexp.QuoteMeta(query))
	if err != nil {
		return NarrativeMentionPage{}, err
	}
	s.mu.Lock()
	loaded, err := s.readStoryHistoryForViewLocked(storyID, branchID, before, narrativeMentionPageTurns, true, storyHistoryDisplay)
	s.mu.Unlock()
	if err != nil {
		return NarrativeMentionPage{}, err
	}
	res := NarrativeMentionPage{BranchID: loaded.page.BranchID, ScannedTurns: len(loaded.page.Turns), BeforeCursor: loaded.page.BeforeCursor, HasMore: loaded.page.HasMore, Hits: []NarrativeMention{}}
	for i := len(loaded.page.Turns) - 1; i >= 0; i-- {
		if err := ctx.Err(); err != nil {
			return NarrativeMentionPage{}, err
		}
		t := loaded.page.Turns[i]
		pos := matcher.FindAllStringIndex(t.Narrative, narrativeMentionLimit+1)
		if len(pos) == 0 {
			continue
		}
		hit := NarrativeMention{TurnID: t.ID, Timestamp: t.Ts, SourceRevision: TurnNarrativeRevision(t), Matches: []NarrativeTextMatch{}, Truncated: len(pos) > narrativeMentionLimit}
		line, prev := 1, 0
		for _, p := range pos[:min(len(pos), narrativeMentionLimit)] {
			line += strings.Count(t.Narrative[prev:p[0]], "\n")
			prev = p[0]
			hit.Matches = append(hit.Matches, NarrativeTextMatch{Line: line, Preview: narrativeMentionExcerpt(t.Narrative, p[0], p[1])})
		}
		res.Hits = append(res.Hits, hit)
	}
	return res, nil
}

func narrativeMentionExcerpt(text string, start, end int) string {
	l, r := start, end
	for c := 0; l > 0 && c < 64; c++ {
		_, sz := utf8.DecodeLastRuneInString(text[:l])
		l -= sz
	}
	for c := 0; r < len(text) && c < 96; c++ {
		_, sz := utf8.DecodeRuneInString(text[r:])
		r += sz
	}
	out := text[l:r]
	if l > 0 {
		out = "…" + out
	}
	if r < len(text) {
		out += "…"
	}
	return out
}

func (s *Store) SearchStoryHistory(storyID, branchID string, req StoryHistorySearchRequest) (StoryHistorySearchResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	keywords := normalizeStoryHistoryKeywords(req.Keywords)
	match := "any"
	if strings.EqualFold(strings.TrimSpace(req.Match), "all") {
		match = "all"
	}
	limit := req.Limit
	if limit <= 0 {
		limit = DefaultStoryHistorySearchLimit
	}
	beforeTurnID := strings.TrimSpace(req.BeforeTurnID)
	fp := storyHistoryRequestFingerprint(storyID, branchID, keywords, match, beforeTurnID)
	pageCursor, err := decodeStoryHistorySearchCursor(req.Cursor, fp)
	if err != nil {
		return StoryHistorySearchResult{}, err
	}
	if req.MaxBytes <= 0 {
		req.MaxBytes = DefaultStoryHistoryResultBytes
	}
	retainLimit := min(limit, req.MaxBytes/64+1) + 1
	var (
		cursor, resolvedBranch                      string
		allTop, beforeTop                           = make([]scoredStoryHistoryHit, 0, retainLimit), make([]scoredStoryHistoryHit, 0, retainLimit)
		allScanned, beforeScanned, allMat, befMat   int
		newestIndex                                 int
		foundBefore                                 = beforeTurnID == ""
		withinSnap                                  = pageCursor.HeadTurnID == ""
		foundHead                                   = withinSnap
		headTurnID                                  = pageCursor.HeadTurnID
	)
	for {
		loaded, err := s.readStoryHistoryPageLocked(storyID, branchID, cursor, maxStoryHistoryPageTurns, true)
		if err != nil {
			return StoryHistorySearchResult{}, err
		}
		if resolvedBranch == "" {
			resolvedBranch = loaded.page.BranchID
		}
		for i := len(loaded.page.Turns) - 1; i >= 0; i-- {
			turn := loaded.page.Turns[i]
			if !withinSnap {
				if turn.ID != pageCursor.HeadTurnID {
					continue
				}
				withinSnap, foundHead = true, true
			}
			if headTurnID == "" {
				headTurnID = turn.ID
			}
			pos := -newestIndex
			newestIndex++
			allScanned++
			allTop, allMat = retainStoryHistorySearchHit(allTop, allMat, turn, keywords, match, pos, retainLimit, pageCursor)
			if beforeTurnID != "" && turn.ID == beforeTurnID {
				foundBefore = true
				continue
			}
			if !foundBefore {
				continue
			}
			beforeScanned++
			beforeTop, befMat = retainStoryHistorySearchHit(beforeTop, befMat, turn, keywords, match, pos, retainLimit, pageCursor)
		}
		if !loaded.page.HasMore || strings.TrimSpace(loaded.page.BeforeCursor) == "" {
			break
		}
		cursor = loaded.page.BeforeCursor
	}
	if !foundHead {
		return StoryHistorySearchResult{}, errors.New("search_story_history cursor is stale because its history head no longer exists; search again")
	}
	scored, scanned, matched := beforeTop, beforeScanned, befMat
	if beforeTurnID != "" && !foundBefore {
		scored, scanned, matched = allTop, allScanned, allMat
	}
	sortStoryHistoryHits(scored)
	res := StoryHistorySearchResult{StoryID: storyID, BranchID: resolvedBranch, Keywords: keywords, Match: match, Limit: limit, ScannedTurns: scanned, Hits: []StoryHistoryHit{}}
	for i := 0; i < min(limit, len(scored)); i++ {
		cand := res
		cand.Hits = append(append([]StoryHistoryHit(nil), res.Hits...), scored[i].hit)
		cand.Truncated = matched > len(cand.Hits)
		if cand.Truncated {
			if cand.NextCursor, err = encodeStoryHistorySearchCursor(storyHistorySearchCursor{Version: 1, Fingerprint: fp, HeadTurnID: headTurnID, AfterTurnID: scored[i].hit.TurnID, AfterScore: scored[i].hit.Score, AfterIndex: scored[i].index}); err != nil {
				return StoryHistorySearchResult{}, fmt.Errorf("encode story history cursor: %w", err)
			}
		}
		enc, err := json.Marshal(cand)
		if err != nil {
			return StoryHistorySearchResult{}, err
		}
		if len(enc) > req.MaxBytes {
			if len(res.Hits) == 0 {
				return StoryHistorySearchResult{}, fmt.Errorf("one story history hit exceeds the %d-byte shared result budget", req.MaxBytes)
			}
			break
		}
		res = cand
	}
	res.Truncated = matched > len(res.Hits)
	if res.Truncated && len(res.Hits) > 0 {
		last := scored[len(res.Hits)-1]
		if res.NextCursor, err = encodeStoryHistorySearchCursor(storyHistorySearchCursor{Version: 1, Fingerprint: fp, HeadTurnID: headTurnID, AfterTurnID: last.hit.TurnID, AfterScore: last.hit.Score, AfterIndex: last.index}); err != nil {
			return StoryHistorySearchResult{}, fmt.Errorf("encode story history cursor: %w", err)
		}
	}
	return res, nil
}

func retainStoryHistorySearchHit(top []scoredStoryHistoryHit, matched int, turn TurnEvent, keywords []string, match string, pos, limit int, cur storyHistorySearchCursor) ([]scoredStoryHistoryHit, int) {
	score, ok := storyHistoryMatchScore(turn, keywords, match)
	if !ok || (cur.AfterTurnID != "" && !(score < cur.AfterScore || (score == cur.AfterScore && pos < cur.AfterIndex))) {
		return top, matched
	}
	user := turn.User
	if turn.UserContextOnly {
		user = ""
	}
	top = append(top, scoredStoryHistoryHit{index: pos, hit: StoryHistoryHit{
		TurnID: turn.ID, BranchID: turn.BranchID, Timestamp: turn.Ts,
		UserAction: boundedStoryHistoryText(user, storyHistoryUserExcerptRunes), Narrative: boundedStoryHistoryText(turn.Narrative, storyHistoryNarrativeRunes),
		StateChanges: storyHistoryStateChanges(turn.StateDelta), Score: score,
	}})
	sortStoryHistoryHits(top)
	if len(top) > limit {
		top = top[:limit]
	}
	return top, matched + 1
}

func sortStoryHistoryHits(vals []scoredStoryHistoryHit) {
	sort.SliceStable(vals, func(i, j int) bool {
		if vals[i].hit.Score != vals[j].hit.Score {
			return vals[i].hit.Score > vals[j].hit.Score
		}
		return vals[i].index > vals[j].index
	})
}

func normalizeStoryHistoryKeywords(vals []string) []string {
	seen, res := map[string]bool{}, make([]string, 0, len(vals))
	for _, v := range vals {
		if v = normalizeStoryHistoryText(v); v != "" && !seen[v] {
			seen[v], res = true, append(res, v)
		}
	}
	return res
}

func storyHistoryRequestFingerprint(storyID, branchID string, keywords []string, match, beforeTurnID string) string {
	enc, _ := json.Marshal(struct {
		StoryID      string   `json:"story_id"`
		BranchID     string   `json:"branch_id"`
		Keywords     []string `json:"keywords,omitempty"`
		Match        string   `json:"match"`
		BeforeTurnID string   `json:"before_turn_id,omitempty"`
	}{storyID, branchID, keywords, match, beforeTurnID})
	sum := sha256.Sum256(enc)
	return hex.EncodeToString(sum[:16])
}

func encodeStoryHistorySearchCursor(c storyHistorySearchCursor) (string, error) {
	enc, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(enc), nil
}

func decodeStoryHistorySearchCursor(val, fp string) (storyHistorySearchCursor, error) {
	if val = strings.TrimSpace(val); val == "" {
		return storyHistorySearchCursor{Version: 1, Fingerprint: fp}, nil
	}
	dec, err := base64.RawURLEncoding.DecodeString(val)
	if err != nil {
		return storyHistorySearchCursor{}, errors.New("search_story_history cursor is invalid")
	}
	var c storyHistorySearchCursor
	if err := json.Unmarshal(dec, &c); err != nil || c.Version != 1 || c.HeadTurnID == "" || c.AfterTurnID == "" {
		return storyHistorySearchCursor{}, errors.New("search_story_history cursor is invalid")
	}
	if c.Fingerprint != fp {
		return storyHistorySearchCursor{}, errors.New("search_story_history cursor does not belong to this query")
	}
	return c, nil
}

func storyHistoryMatchScore(turn TurnEvent, keywords []string, match string) (int, bool) {
	if len(keywords) == 0 {
		return 1, true
	}
	user := ""
	if !turn.UserContextOnly {
		user = normalizeStoryHistoryText(turn.User)
	}
	narr, st := normalizeStoryHistoryText(turn.Narrative), normalizeStoryHistoryText(strings.Join(storyHistoryStateChanges(turn.StateDelta), " "))
	matched, score := 0, 0
	for _, kw := range keywords {
		ks := 0
		if strings.Contains(user, kw) {
			ks += 5
		}
		if strings.Contains(narr, kw) {
			ks += 3
		}
		if strings.Contains(st, kw) {
			ks += 4
		}
		if ks > 0 {
			matched, score = matched+1, score+ks
		}
	}
	if match == "all" {
		return score, matched == len(keywords)
	}
	return score, matched > 0
}

func normalizeStoryHistoryText(v string) string {
	v = cases.Fold().String(norm.NFKC.String(strings.TrimSpace(v)))
	return strings.Join(strings.FieldsFunc(v, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r) }), " ")
}

func storyHistoryStateChanges(delta *StateDelta) []string {
	if delta == nil {
		return nil
	}
	formatVal := func(v any) string {
		if v == nil {
			return ""
		}
		b, _ := json.Marshal(v)
		return string(b)
	}
	out := make([]string, 0, len(delta.Ops)+len(delta.ActorOps))
	for _, op := range delta.Ops {
		if lc, ok := storyHistoryActorLifecycleChange(op); ok {
			out = append(out, boundedStoryHistoryText(lc, storyHistoryStateSummaryRunes))
			continue
		}
		out = append(out, boundedStoryHistoryText(op.Op+" "+op.Path+" "+formatVal(op.Value)+" "+op.Reason, storyHistoryStateSummaryRunes))
	}
	for _, op := range delta.ActorOps {
		out = append(out, boundedStoryHistoryText(op.Op+" /"+op.ActorID+"/"+op.FieldID+" "+formatVal(op.Value)+" "+op.Reason, storyHistoryStateSummaryRunes))
	}
	return out
}

func storyHistoryActorLifecycleChange(op interactivestate.Op) (string, bool) {
	if !strings.HasPrefix(op.Path, actorArchiveRoot+".") {
		return "", false
	}
	aid := strings.TrimPrefix(op.Path, actorArchiveRoot+".")
	if normalizeStatePanelActorID(aid) == "" {
		return "", false
	}
	switch strings.TrimSpace(op.Op) {
	case "set":
		return "archive /" + aid + " " + op.Reason, true
	case "unset":
		return "restore /" + aid + " " + op.Reason, true
	}
	return "", false
}

func boundedStoryHistoryText(v string, maxRunes int) string {
	v = strings.TrimSpace(v)
	if maxRunes <= 0 || utf8.RuneCountInString(v) <= maxRunes {
		return v
	}
	return strings.TrimSpace(string([]rune(v)[:maxRunes-1])) + "…"
}

func (s *Store) AppendTokenUsageEvent(storyID string, ev TokenUsageEvent) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	meta, _, err := s.readStoryRecentLocked(storyID, ev.BranchID)
	if err != nil {
		return err
	}
	if ev.BranchID == "" {
		ev.BranchID = meta.CurrentBranch
	}
	if _, ok := meta.Branches[ev.BranchID]; !ok {
		return fmt.Errorf("branch does not exist: %s", ev.BranchID)
	}
	ev.StoryID = storyID
	if ev.CreatedAt == "" {
		ev.CreatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	}
	ev = sanitizeTokenUsageEvent(ev)
	if ev.TotalTokens == 0 && ev.PromptTokens == 0 && ev.CompletionTokens == 0 && len(ev.UsageCalls) == 0 {
		return nil
	}
	events, err := s.readAllTokenUsageEventsLocked(storyID)
	if err != nil {
		return err
	}
	events = trimTokenUsageEvents(append(events, ev))
	lines := make([]any, len(events))
	for i, item := range events {
		lines[i] = item
	}
	return writeJSONL(s.usagePath(storyID), lines)
}

func (s *Store) readTokenUsageEventsLocked(storyID, branchID string) ([]TokenUsageEvent, error) {
	events, err := s.readAllTokenUsageEventsLocked(storyID)
	if err != nil {
		return nil, err
	}
	res := make([]TokenUsageEvent, 0, len(events))
	for _, ev := range events {
		if ev.BranchID == branchID {
			res = append(res, ev)
		}
	}
	return res, nil
}

func (s *Store) readAllTokenUsageEventsLocked(storyID string) ([]TokenUsageEvent, error) {
	f, err := os.Open(s.usagePath(storyID))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), maxStoryLineBytes)
	events := []TokenUsageEvent{}
	for sc.Scan() {
		var ev TokenUsageEvent
		if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
			return nil, fmt.Errorf("parse token usage record: %w", err)
		}
		if ev.Type != "" && ev.Type != TokenUsageEventType {
			continue
		}
		ev = sanitizeTokenUsageEvent(ev)
		if ev.StoryID == "" {
			ev.StoryID = storyID
		}
		events = append(events, ev)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	sort.SliceStable(events, func(i, j int) bool { return events[i].CreatedAt < events[j].CreatedAt })
	return events, nil
}

func trimTokenUsageEvents(events []TokenUsageEvent) []TokenUsageEvent {
	sort.SliceStable(events, func(i, j int) bool { return events[i].CreatedAt < events[j].CreatedAt })
	counts := map[string]int{}
	for i := len(events) - 1; i >= 0; i-- {
		k := firstNonEmptyString(events[i].BranchID, "__unknown_branch__") + "\x00" + firstNonEmptyString(events[i].AgentKind, "__unknown_agent__")
		counts[k]++
		if counts[k] > maxTokenUsageEventsPerAgent {
			events = append(events[:i], events[i+1:]...)
		}
	}
	return events
}
