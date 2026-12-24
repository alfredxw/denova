package conversation

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"denova/config"
	"denova/internal/agents/conversationconfig"
	"denova/internal/agents/session"

	agentinteraction "github.com/alfredxw/denova/agent/lifecycle/interaction"
)

// IsReservedSessionID reports whether an ID belongs to a fixed Agent surface.
func IsReservedSessionID(id string) bool {
	if id = strings.TrimSpace(id); id == "" {
		return false
	}
	match := func(base string) bool { return base != "" && (id == base || strings.HasPrefix(id, base+"-")) }
	return strings.HasPrefix(id, "platform-") || match("config-manager-agent") ||
		slices.ContainsFunc(config.AgentKindDefinitions(), func(d config.AgentKindDefinition) bool { return match(d.SessionID) })
}

// RecentSessionSeed resolves the newest valid per-Agent selection or falls back to Settings default.
func RecentSessionSeed(store *session.Store, runtime *config.Config, agentKind, excludeID string) (conversationconfig.Config, error) {
	if store != nil {
		recent, ok, err := store.RecentRuntimeConfig(agentKind, excludeID)
		if err != nil {
			return conversationconfig.Config{}, err
		}
		if ok {
			defaults, err := conversationconfig.DefaultWithCustomAgent(runtime, agentKind, recent.CustomAgentID)
			if err == nil {
				recent.Runtime = defaults.Runtime
				if agentKind == config.AgentKindIDE {
					d := conversationconfig.LegacyDefault(runtime, agentKind)
					recent.ProfileID, recent.ThinkingLevel = d.ProfileID, d.ThinkingLevel
				}
				if err = conversationconfig.Validate(runtime, recent, agentKind); err == nil {
					return recent, nil
				}
			}
			slog.ErrorContext(context.Background(), fmt.Sprintf("[conversation-config] recent selection is unavailable agent_kind=%s profile_id=%s err=%v; using Settings default", agentKind, recent.ProfileID, err))
		}
	}
	seed, err := conversationconfig.DefaultWithCustomAgent(runtime, agentKind, "")
	if err != nil {
		return conversationconfig.Config{}, err
	}
	if err = conversationconfig.ValidateShape(seed, agentKind); err != nil {
		return conversationconfig.Config{}, fmt.Errorf("resolve default conversation config: %w", err)
	}
	return seed, nil
}

func EnsureSession(sess *session.Session, runtime *config.Config, agentKind string) (snap conversationconfig.Snapshot, err error) {
	if sess == nil {
		return snap, errors.New("conversation session is nil")
	}
	if cur, ok := sess.RuntimeConfig(); ok {
		if cur.AgentKind != agentKind {
			return snap, fmt.Errorf("conversation Agent kind is %q, expected %q", cur.AgentKind, agentKind)
		}
		return sess.EnsureRuntimeConfig(cur.Config)
	}
	seed := conversationconfig.LegacyDefault(runtime, agentKind)
	if err = conversationconfig.Validate(runtime, seed, agentKind); err != nil {
		return snap, err
	}
	return sess.EnsureRuntimeConfig(seed)
}

func GetOrCreateSession(store *session.Store, sessionID string, runtime *config.Config, agentKind string) (*session.Session, conversationconfig.Snapshot, error) {
	return resolveSession(store, sessionID, runtime, agentKind, true)
}

func PreviewSession(store *session.Store, sessionID string, runtime *config.Config, agentKind string) (conversationconfig.Snapshot, error) {
	_, snap, err := resolveSession(store, sessionID, runtime, agentKind, false)
	return snap, err
}

func resolveSession(store *session.Store, sessionID string, runtime *config.Config, agentKind string, create bool) (sess *session.Session, snap conversationconfig.Snapshot, err error) {
	if store == nil {
		return nil, snap, errors.New("conversation session store is unavailable")
	}
	if store.Exists(sessionID) {
		if sess, err = store.Get(sessionID); err == nil {
			snap, err = EnsureSession(sess, runtime, agentKind)
		}
		return sess, snap, err
	}
	seed, err := RecentSessionSeed(store, runtime, agentKind, sessionID)
	if err != nil || !create {
		return nil, conversationconfig.Snapshot{Config: seed}, err
	}
	if sess, err = store.GetOrCreateWithRuntimeConfig(sessionID, seed); err != nil {
		return nil, snap, err
	}
	if cur, ok := sess.RuntimeConfig(); ok {
		return sess, cur, nil
	}
	return nil, snap, conversationconfig.ErrNotInitialized
}

func ApplySession(sess *session.Session, runtime *config.Config, agentKind string) (snap conversationconfig.Snapshot, err error) {
	if snap, err = EnsureSession(sess, runtime, agentKind); err != nil {
		return conversationconfig.Snapshot{}, err
	}
	if err = conversationconfig.Apply(runtime, snap.Config); err != nil {
		return conversationconfig.Snapshot{}, fmt.Errorf("apply conversation runtime config: %w", err)
	}
	runtime.AgentPluginScope = config.AgentPluginScope{SessionID: sess.ID}
	return snap, nil
}

type HostAskAnswer struct {
	QuestionID        string   `json:"question_id"`
	SelectedOptionIDs []string `json:"selected_option_ids,omitempty"`
	CustomInput       string   `json:"custom_input,omitempty"`
}
type HostAskSelectedOption struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}
type HostAskAnswerResult struct {
	QuestionID      string                  `json:"question_id"`
	Question        string                  `json:"question"`
	SelectedOptions []HostAskSelectedOption `json:"selected_options,omitempty"`
	CustomInput     string                  `json:"custom_input,omitempty"`
}
type HostAskResolution struct {
	Schema       string                `json:"schema"`
	ID           string                `json:"id"`
	Status       string                `json:"status"`
	Answers      []HostAskAnswerResult `json:"answers,omitempty"`
	CancelReason string                `json:"cancel_reason,omitempty"`
}

func InteractionAnswers(answers []HostAskAnswer) []agentinteraction.InteractionAnswer {
	res := make([]agentinteraction.InteractionAnswer, len(answers))
	for i, ans := range answers {
		vals := make([]string, 0, len(ans.SelectedOptionIDs))
		for _, v := range ans.SelectedOptionIDs {
			if v = strings.TrimSpace(v); v != "" && v != "other" {
				vals = append(vals, v)
			}
		}
		res[i] = agentinteraction.InteractionAnswer{QuestionID: ans.QuestionID, Values: vals, Text: ans.CustomInput}
	}
	return res
}

func ProjectAskResolution(req agentinteraction.InteractionRequest, resolution agentinteraction.InteractionResolution, cancelReason string) HostAskResolution {
	if resolution.Cancelled {
		return HostAskResolution{Schema: "ask.result.v1", ID: req.ID, Status: session.AskCancelled, CancelReason: strings.TrimSpace(cancelReason)}
	}
	res := HostAskResolution{Schema: "ask.result.v1", ID: req.ID, Status: session.AskAnswered}
	for _, ans := range resolution.Answers {
		for _, q := range req.Questions {
			if q.ID == ans.QuestionID {
				val := HostAskAnswerResult{QuestionID: ans.QuestionID, Question: strings.TrimSpace(q.Prompt), CustomInput: ans.Text}
				for _, sel := range ans.Values {
					for _, opt := range q.Options {
						if opt.Value == sel {
							val.SelectedOptions = append(val.SelectedOptions, HostAskSelectedOption{ID: opt.Value, Label: strings.TrimSpace(opt.Label)})
						}
					}
				}
				res.Answers = append(res.Answers, val)
			}
		}
	}
	return res
}
