package conversation

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"denova/config"
	"denova/internal/agents/conversationconfig"
	"denova/internal/agents/session"

	agentinteraction "github.com/alfredxw/denova/agent/lifecycle/interaction"
)

// ErrSessionStoreUnavailable reports that a conversation has no durable store.
var ErrSessionStoreUnavailable = errors.New("conversation session store is unavailable")

// IsReservedSessionID reports whether an ID belongs to a fixed Agent surface.
func IsReservedSessionID(id string) bool {
	id = strings.TrimSpace(id)
	if id == "" {
		return false
	}
	if strings.HasPrefix(id, "platform-") || id == "config-manager-agent" || strings.HasPrefix(id, "config-manager-agent-") {
		return true
	}
	for _, def := range config.AgentKindDefinitions() {
		if def.SessionID == id || (def.SessionID != "" && strings.HasPrefix(id, def.SessionID+"-")) {
			return true
		}
	}
	return false
}

// RecentSessionSeed resolves the newest valid per-Agent selection or falls back to Settings default.
func RecentSessionSeed(store *session.Store, runtime *config.Config, agentKind, excludeID string) (conversationconfig.Config, error) {
	if store != nil {
		recent, ok, err := store.RecentRuntimeConfig(agentKind, excludeID)
		if err != nil {
			return conversationconfig.Config{}, err
		}
		if ok {
			if defaults, err := conversationconfig.DefaultWithCustomAgent(runtime, agentKind, recent.CustomAgentID); err == nil {
				recent.Runtime = defaults.Runtime
				if agentKind == config.AgentKindIDE {
					nativeDefaults := conversationconfig.LegacyDefault(runtime, agentKind)
					recent.ProfileID, recent.ThinkingLevel = nativeDefaults.ProfileID, nativeDefaults.ThinkingLevel
				}
				if err = conversationconfig.Validate(runtime, recent, agentKind); err == nil {
					return recent, nil
				}
				slog.ErrorContext(context.Background(), fmt.Sprintf("[conversation-config] recent selection is unavailable agent_kind=%s profile_id=%s err=%v; using Settings default", agentKind, recent.ProfileID, err))
			} else {
				slog.ErrorContext(context.Background(), fmt.Sprintf("[conversation-config] recent selection is unavailable agent_kind=%s profile_id=%s err=%v; using Settings default", agentKind, recent.ProfileID, err))
			}
		}
	}
	seed, err := conversationconfig.DefaultWithCustomAgent(runtime, agentKind, "")
	if err != nil {
		return conversationconfig.Config{}, err
	}
	if err := conversationconfig.ValidateShape(seed, agentKind); err != nil {
		return conversationconfig.Config{}, fmt.Errorf("resolve default conversation config: %w", err)
	}
	return seed, nil
}

func EnsureSession(sess *session.Session, runtime *config.Config, agentKind string) (conversationconfig.Snapshot, error) {
	if sess == nil {
		return conversationconfig.Snapshot{}, errors.New("conversation session is nil")
	}
	if snap, ok := sess.RuntimeConfig(); ok {
		if snap.AgentKind != agentKind {
			return conversationconfig.Snapshot{}, fmt.Errorf("conversation Agent kind is %q, expected %q", snap.AgentKind, agentKind)
		}
		return sess.EnsureRuntimeConfig(snap.Config)
	}
	seed := conversationconfig.LegacyDefault(runtime, agentKind)
	if err := conversationconfig.Validate(runtime, seed, agentKind); err != nil {
		return conversationconfig.Snapshot{}, err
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

func resolveSession(store *session.Store, sessionID string, runtime *config.Config, agentKind string, create bool) (*session.Session, conversationconfig.Snapshot, error) {
	if store == nil {
		return nil, conversationconfig.Snapshot{}, ErrSessionStoreUnavailable
	}
	if store.Exists(sessionID) {
		sess, err := store.Get(sessionID)
		if err != nil {
			return nil, conversationconfig.Snapshot{}, err
		}
		snap, err := EnsureSession(sess, runtime, agentKind)
		return sess, snap, err
	}
	seed, err := RecentSessionSeed(store, runtime, agentKind, sessionID)
	if err != nil {
		return nil, conversationconfig.Snapshot{}, err
	}
	if !create {
		return nil, conversationconfig.Snapshot{Config: seed}, nil
	}
	sess, err := store.GetOrCreateWithRuntimeConfig(sessionID, seed)
	if err != nil {
		return nil, conversationconfig.Snapshot{}, err
	}
	snap, ok := sess.RuntimeConfig()
	if !ok {
		return nil, conversationconfig.Snapshot{}, conversationconfig.ErrNotInitialized
	}
	return sess, snap, nil
}

func ApplySession(sess *session.Session, runtime *config.Config, agentKind string) (conversationconfig.Snapshot, error) {
	snap, err := EnsureSession(sess, runtime, agentKind)
	if err != nil {
		return conversationconfig.Snapshot{}, err
	}
	if err := conversationconfig.Apply(runtime, snap.Config); err != nil {
		return conversationconfig.Snapshot{}, fmt.Errorf("apply conversation runtime config: %w", err)
	}
	runtime.AgentPluginScope = config.AgentPluginScope{SessionID: sess.ID}
	return snap, nil
}

// Host ask DTOs and projection helpers.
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
	res := HostAskResolution{Schema: "ask.result.v1", ID: req.ID, Status: session.AskAnswered}
	if resolution.Cancelled {
		res.Status, res.CancelReason = session.AskCancelled, strings.TrimSpace(cancelReason)
		return res
	}
	for _, ans := range resolution.Answers {
		for _, q := range req.Questions {
			if q.ID != ans.QuestionID {
				continue
			}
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
	return res
}
