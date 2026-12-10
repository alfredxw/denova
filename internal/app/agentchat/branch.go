package agentchat

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"

	"denova/internal/agents/session"
	"denova/internal/i18n"
)

var (
	branchSuffixZHPattern = regexp.MustCompile(`（分支(?:\s+\d+)?）$`)
	branchSuffixENPattern = regexp.MustCompile(`\s+\(Branch(?:\s+\d+)?\)$`)
)

// BranchSessionRequest identifies one completed canonical assistant reply in a
// project conversation from which to fork a new independent conversation.
type BranchSessionRequest struct {
	ProjectID string
	SessionID string
	MessageID string
	Title     string
	Locale    string
}

// BranchSession creates a new independent conversation in the same project
// inheriting history and model context up to and including req.MessageID.
func (service *Service) BranchSession(ctx context.Context, req BranchSessionRequest) (Session, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	binding, err := service.ResolveBinding(Binding{ProjectID: req.ProjectID, SessionID: req.SessionID})
	if err != nil {
		return Session{}, err
	}
	messageID := strings.TrimSpace(req.MessageID)
	if messageID == "" {
		return Session{}, session.ErrBranchTargetNotFound
	}
	if service == nil || service.registry == nil {
		return Session{}, fmt.Errorf("project registry is unavailable")
	}
	_, layout, err := service.registry.Resolve(binding.ProjectID, true)
	if err != nil {
		return Session{}, err
	}
	store, err := service.projectSessionStore(binding.ProjectID, layout.SessionsDir(), false)
	if err != nil {
		return Session{}, err
	}

	title := strings.TrimSpace(req.Title)
	if title == "" {
		source, getErr := store.Get(binding.SessionID)
		if getErr != nil {
			if !store.Exists(binding.SessionID) {
				return Session{}, fmt.Errorf("%w: %s", session.ErrSessionNotFound, binding.SessionID)
			}
			return Session{}, getErr
		}
		metas, listErr := store.List("")
		if listErr != nil {
			return Session{}, listErr
		}
		existingTitles := make(map[string]struct{}, len(metas))
		for _, meta := range metas {
			existingTitles[strings.TrimSpace(meta.Title)] = struct{}{}
		}
		title = deriveBranchSessionTitle(source.Title(), req.Locale, existingTitles)
	}

	branched, err := store.Branch(ctx, session.BranchRequest{
		SourceSessionID: binding.SessionID,
		TargetMessageID: messageID,
		Title:           title,
	})
	if err != nil {
		if !errors.Is(err, session.ErrSessionNotFound) && !errors.Is(err, session.ErrBranchTargetNotFound) {
			slog.ErrorContext(ctx, "[app/agentchat] branch session failed",
				"project_id", binding.ProjectID, "session_id", binding.SessionID, "message_id", messageID, "error", err)
		}
		return Session{}, err
	}

	customAgentID := ""
	if cfg, ok := branched.RuntimeConfig(); ok {
		customAgentID = cfg.CustomAgentID
	}
	slog.InfoContext(ctx, "[app/agentchat] branched project session",
		"project_id", binding.ProjectID, "source_session_id", binding.SessionID,
		"branch_session_id", branched.ID, "target_message_id", messageID)

	return Session{
		ID:            branched.ID,
		CustomAgentID: customAgentID,
		Title:         branched.Title(),
		CreatedAt:     branched.CreatedAt,
		UpdatedAt:     branched.UpdatedAt,
		MessageCount:  branched.MessageCount(),
	}, nil
}

func deriveBranchSessionTitle(sourceTitle, locale string, existing map[string]struct{}) string {
	loc := i18n.New(locale)
	base := stripBranchTitleSuffix(strings.TrimSpace(sourceTitle))
	if base == "" {
		base = loc.T("api.agentChat.untitled")
	}
	candidate := loc.T("api.agentChat.branchTitle", "title", base)
	if _, exists := existing[candidate]; !exists {
		return candidate
	}
	for index := 2; ; index++ {
		numbered := loc.T("api.agentChat.branchTitleNumbered", "title", base, "index", index)
		if _, exists := existing[numbered]; !exists {
			return numbered
		}
	}
}

func stripBranchTitleSuffix(title string) string {
	for {
		next := strings.TrimSpace(branchSuffixZHPattern.ReplaceAllString(title, ""))
		next = strings.TrimSpace(branchSuffixENPattern.ReplaceAllString(next, ""))
		if next == title {
			return title
		}
		title = next
	}
}
