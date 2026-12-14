package agentrun

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"maps"
	"strings"

	"denova/config"

	agentsession "github.com/alfredxw/denova/agent/session"
)

const (
	agentSessionNamespacePrefix = "denova."
	sessionKeyPrefix            = "denova-"
	imageAgentSessionID         = "image-agent"

	bindingKindWriting = "writing"
	bindingKindProject = "project"
	bindingKindGame    = "game"

	bindingProfileWriting   = "writing"
	bindingProfileAgentChat = "agent_chat"
	bindingProfileGame      = "game"
	bindingProfileImage     = "image"

	bindingLabelWorkspace = "workspace"
	bindingLabelProject   = "project_id"
	bindingLabelAgentKind = "agent_kind"
	bindingLabelSession   = "session_id"
	bindingLabelStory     = "story_id"
	bindingLabelBranch    = "branch_id"

	ModeAgentChat = bindingProfileAgentChat
)

type RuntimeBinding struct {
	AgentKind string
	ProjectID string
	Mode      string
	Workspace string
	SessionID string
	StoryID   string
	BranchID  string
}

type SessionStorageScope struct {
	ProjectID string
	SessionID string
	StoryID   string
	Journal   SessionJournalKind
}

type SessionJournalKind uint8

const (
	SessionJournalAny SessionJournalKind = iota
	SessionJournalProduct
	SessionJournalStory
)

func StorageScopeFromSessionSelector(selector agentsession.Selector) (SessionStorageScope, bool) {
	projectID := strings.TrimSpace(selector.Attributes[bindingLabelProject])
	if projectID == "" {
		return SessionStorageScope{}, false
	}
	scope := SessionStorageScope{
		ProjectID: projectID,
		SessionID: strings.TrimSpace(selector.Attributes[bindingLabelSession]),
		StoryID:   strings.TrimSpace(selector.Attributes[bindingLabelStory]),
	}
	switch {
	case scope.SessionID != "" && scope.StoryID == "":
		scope.Journal = SessionJournalProduct
	case scope.StoryID != "" && scope.SessionID == "":
		scope.Journal = SessionJournalStory
	default:
		switch selector.Namespace {
		case agentSessionNamespacePrefix + bindingKindWriting + "." + bindingProfileWriting,
			agentSessionNamespacePrefix + bindingKindWriting + "." + bindingProfileImage,
			agentSessionNamespacePrefix + bindingKindProject + "." + bindingProfileAgentChat:
			scope.Journal = SessionJournalProduct
		case agentSessionNamespacePrefix + bindingKindGame + "." + bindingProfileGame:
			scope.Journal = SessionJournalStory
		}
	}
	return scope, true
}

type bindingIdentity struct {
	kind       string
	profile    string
	id         string
	attributes map[string]string
}

func (identity bindingIdentity) namespace() string {
	return agentSessionNamespacePrefix + identity.kind + "." + identity.profile
}

func (binding RuntimeBinding) identity() (bindingIdentity, error) {
	attributes := make(map[string]string, 6)
	for name, raw := range map[string]string{
		bindingLabelProject: binding.ProjectID,
		bindingLabelSession: binding.SessionID,
		bindingLabelStory:   binding.StoryID,
		bindingLabelBranch:  binding.BranchID,
	} {
		if value := strings.TrimSpace(raw); value != "" {
			attributes[name] = value
		}
	}
	projectID := attributes[bindingLabelProject]
	sessionID := attributes[bindingLabelSession]
	agentKind := strings.TrimSpace(binding.AgentKind)
	mode := strings.TrimSpace(binding.Mode)

	switch agentKind {
	case AgentKindIDE:
		if projectID == "" || sessionID == "" || binding.StoryID != "" || binding.BranchID != "" {
			return bindingIdentity{}, ErrInvalidBinding
		}
		if mode == bindingProfileAgentChat {
			attributes[bindingLabelAgentKind] = AgentKindIDE
			return bindingIdentity{kind: bindingKindProject, profile: bindingProfileAgentChat, id: projectID + ":" + sessionID, attributes: attributes}, nil
		}
		return bindingIdentity{kind: bindingKindWriting, profile: bindingProfileWriting, id: projectID + ":" + sessionID, attributes: attributes}, nil
	case AgentKindGeneral:
		if mode != bindingProfileAgentChat || projectID == "" || sessionID == "" || binding.StoryID != "" || binding.BranchID != "" {
			return bindingIdentity{}, ErrInvalidBinding
		}
		attributes[bindingLabelAgentKind] = agentKind
		return bindingIdentity{kind: bindingKindProject, profile: bindingProfileAgentChat, id: projectID + ":" + sessionID, attributes: attributes}, nil
	case AgentKindInteractiveStory:
		if projectID == "" || attributes[bindingLabelStory] == "" || attributes[bindingLabelBranch] == "" {
			return bindingIdentity{}, ErrInvalidBinding
		}
		return bindingIdentity{
			kind: bindingKindGame, profile: bindingProfileGame,
			id: projectID + ":" + attributes[bindingLabelStory] + ":" + attributes[bindingLabelBranch], attributes: attributes,
		}, nil
	case AgentKindImage:
		if projectID == "" || sessionID == "" || binding.StoryID != "" || binding.BranchID != "" {
			return bindingIdentity{}, ErrInvalidBinding
		}
		return bindingIdentity{kind: bindingKindWriting, profile: bindingProfileImage, id: projectID + ":" + sessionID, attributes: attributes}, nil
	default:
		return bindingIdentity{}, fmt.Errorf("%w: unsupported agent profile %q", ErrInvalidBinding, binding.AgentKind)
	}
}

func (binding RuntimeBinding) ProfileID() (string, error) {
	identity, err := binding.identity()
	if err != nil {
		return "", err
	}
	return identity.profile, nil
}

func (binding RuntimeBinding) AgentSessionKey() (agentsession.Key, error) {
	identity, err := binding.identity()
	if err != nil {
		return agentsession.Key{}, err
	}
	key, err := agentsession.NormalizeKey(agentsession.Key{
		Namespace: identity.namespace(), ID: identity.id, Attributes: maps.Clone(identity.attributes),
	})
	if err != nil {
		return agentsession.Key{}, fmt.Errorf("%w: %v", ErrInvalidBinding, err)
	}
	return key, nil
}

func RuntimeBindingFromAgentSessionKey(key agentsession.Key) (RuntimeBinding, error) {
	normalized, err := agentsession.NormalizeKey(key)
	if err != nil {
		return RuntimeBinding{}, fmt.Errorf("%w: %v", ErrInvalidBinding, err)
	}
	remainder, ok := strings.CutPrefix(normalized.Namespace, agentSessionNamespacePrefix)
	separator := strings.LastIndexByte(remainder, '.')
	if !ok || separator <= 0 || separator == len(remainder)-1 {
		return RuntimeBinding{}, fmt.Errorf("%w: invalid Denova Agent Session namespace %q", ErrInvalidBinding, normalized.Namespace)
	}
	kind, profile := remainder[:separator], remainder[separator+1:]
	binding := RuntimeBinding{
		ProjectID: normalized.Attributes[bindingLabelProject],
		Workspace: normalized.Attributes[bindingLabelWorkspace],
		SessionID: normalized.Attributes[bindingLabelSession],
		StoryID:   normalized.Attributes[bindingLabelStory],
		BranchID:  normalized.Attributes[bindingLabelBranch],
	}
	switch {
	case kind == bindingKindWriting && profile == bindingProfileWriting:
		binding.AgentKind = AgentKindIDE
	case kind == bindingKindWriting && profile == bindingProfileAgentChat:
		binding.AgentKind, binding.Mode = AgentKindIDE, bindingProfileAgentChat
	case kind == bindingKindProject && profile == bindingProfileAgentChat:
		binding.AgentKind = normalized.Attributes[bindingLabelAgentKind]
		if binding.AgentKind != AgentKindIDE && binding.AgentKind != AgentKindGeneral {
			return RuntimeBinding{}, fmt.Errorf("%w: unsupported project Agent kind %q", ErrInvalidBinding, binding.AgentKind)
		}
		binding.Mode = bindingProfileAgentChat
	case kind == bindingKindGame && profile == bindingProfileGame:
		binding.AgentKind = AgentKindInteractiveStory
	case kind == bindingKindWriting && profile == bindingProfileImage:
		binding.AgentKind = AgentKindImage
	default:
		return RuntimeBinding{}, fmt.Errorf("%w: unsupported Denova Session namespace %q", ErrInvalidBinding, normalized.Namespace)
	}
	encoded, err := binding.AgentSessionKey()
	if err != nil {
		return RuntimeBinding{}, err
	}
	want, wantErr := agentsession.CanonicalKey(normalized)
	got, gotErr := agentsession.CanonicalKey(encoded)
	if wantErr != nil || gotErr != nil || want != got {
		return RuntimeBinding{}, fmt.Errorf("%w: Agent Session ID or attributes do not match Denova identity", ErrInvalidBinding)
	}
	return binding, nil
}

func RuntimeBindingForOptions(options Options) (RuntimeBinding, error) {
	options = options.Normalize(options.Workspace)
	var binding RuntimeBinding
	switch options.AgentKind {
	case AgentKindIDE, AgentKindGeneral:
		binding = RuntimeBinding{
			AgentKind: options.AgentKind, ProjectID: options.ProjectID, Mode: options.Mode,
			Workspace: options.Workspace, SessionID: options.SessionID,
		}
	case AgentKindInteractiveStory:
		binding = RuntimeBinding{
			AgentKind: options.AgentKind, ProjectID: options.ProjectID, Workspace: options.Workspace,
			StoryID: options.StoryID, BranchID: options.BranchID,
		}
	case AgentKindImage:
		sessionID := options.SessionID
		if sessionID == "" {
			sessionID = imageAgentSessionID
		}
		binding = RuntimeBinding{AgentKind: options.AgentKind, ProjectID: options.ProjectID, Workspace: options.Workspace, SessionID: sessionID}
	default:
		return RuntimeBinding{}, fmt.Errorf("%w: unsupported agent profile %q", ErrInvalidBinding, options.AgentKind)
	}
	key, err := binding.AgentSessionKey()
	if err != nil {
		return RuntimeBinding{}, err
	}
	return RuntimeBindingFromAgentSessionKey(key)
}

func AgentSessionKeyForOptions(options Options) (agentsession.Key, error) {
	binding, err := RuntimeBindingForOptions(options)
	if err != nil {
		return agentsession.Key{}, err
	}
	return binding.AgentSessionKey()
}

func BindingSelector(agentKind, projectID string) (agentsession.Selector, error) {
	selector := agentsession.Selector{}
	if projectID = strings.TrimSpace(projectID); projectID != "" {
		selector.Attributes = map[string]string{bindingLabelProject: projectID}
	}
	namespaces := map[string]string{
		"":                        "",
		AgentKindGeneral:          agentSessionNamespacePrefix + bindingKindProject + "." + bindingProfileAgentChat,
		AgentKindIDE:              agentSessionNamespacePrefix + bindingKindWriting + "." + bindingProfileWriting,
		AgentKindInteractiveStory: agentSessionNamespacePrefix + bindingKindGame + "." + bindingProfileGame,
		AgentKindImage:            agentSessionNamespacePrefix + bindingKindWriting + "." + bindingProfileImage,
	}
	ns, ok := namespaces[strings.TrimSpace(agentKind)]
	if !ok {
		return agentsession.Selector{}, fmt.Errorf("%w: unsupported agent profile %q", ErrInvalidBinding, agentKind)
	}
	selector.Namespace = ns
	return validatedBindingSelector(selector)
}

func SessionBindingSelector(agentKind, projectID, sessionID string) (agentsession.Selector, error) {
	projectID, sessionID = strings.TrimSpace(projectID), strings.TrimSpace(sessionID)
	if projectID == "" || sessionID == "" {
		return agentsession.Selector{}, ErrInvalidBinding
	}
	selector, err := BindingSelector(agentKind, projectID)
	if err != nil {
		return agentsession.Selector{}, err
	}
	selector.ID = projectID + ":" + sessionID
	if selector.Attributes == nil {
		selector.Attributes = make(map[string]string)
	}
	selector.Attributes[bindingLabelSession] = sessionID
	return validatedBindingSelector(selector)
}

func StoryBindingSelector(projectID, storyID, branchID string) (agentsession.Selector, error) {
	projectID, storyID, branchID = strings.TrimSpace(projectID), strings.TrimSpace(storyID), strings.TrimSpace(branchID)
	if projectID == "" || storyID == "" {
		return agentsession.Selector{}, ErrInvalidBinding
	}
	attributes := map[string]string{bindingLabelProject: projectID, bindingLabelStory: storyID}
	if branchID != "" {
		attributes[bindingLabelBranch] = branchID
	}
	return validatedBindingSelector(agentsession.Selector{Attributes: attributes})
}

func ForegroundProjectBindingSelectors(projectID string) ([]agentsession.Selector, error) {
	projectID = strings.TrimSpace(projectID)
	if projectID == "" {
		return nil, ErrInvalidBinding
	}
	namespaces := []string{
		agentSessionNamespacePrefix + bindingKindWriting + "." + bindingProfileWriting,
		agentSessionNamespacePrefix + bindingKindWriting + "." + bindingProfileImage,
		agentSessionNamespacePrefix + bindingKindGame + "." + bindingProfileGame,
	}
	selectors := make([]agentsession.Selector, 0, len(namespaces))
	for _, ns := range namespaces {
		selector, err := validatedBindingSelector(agentsession.Selector{
			Namespace:  ns,
			Attributes: map[string]string{bindingLabelProject: projectID},
		})
		if err != nil {
			return nil, err
		}
		selectors = append(selectors, selector)
	}
	return selectors, nil
}

func ProjectSessionBindingSelector(projectID, sessionID string) (agentsession.Selector, error) {
	projectID, sessionID = strings.TrimSpace(projectID), strings.TrimSpace(sessionID)
	if projectID == "" || sessionID == "" {
		return agentsession.Selector{}, ErrInvalidBinding
	}
	return validatedBindingSelector(agentsession.Selector{
		Namespace:  agentSessionNamespacePrefix + bindingKindProject + "." + bindingProfileAgentChat,
		ID:         projectID + ":" + sessionID,
		Attributes: map[string]string{bindingLabelProject: projectID, bindingLabelSession: sessionID},
	})
}

func ProjectBindingSelector(projectID string) (agentsession.Selector, error) {
	projectID = strings.TrimSpace(projectID)
	if projectID == "" {
		return agentsession.Selector{}, ErrInvalidBinding
	}
	return validatedBindingSelector(agentsession.Selector{Attributes: map[string]string{bindingLabelProject: projectID}})
}

func validatedBindingSelector(selector agentsession.Selector) (agentsession.Selector, error) {
	if err := selector.Validate(); err != nil {
		return agentsession.Selector{}, fmt.Errorf("%w: %v", ErrInvalidBinding, err)
	}
	return selector, nil
}

func SessionKeyForAgentSession(key agentsession.Key) (string, error) {
	canonical, err := agentsession.CanonicalKey(key)
	if err != nil {
		return "", fmt.Errorf("derive provider cache key: %w", err)
	}
	return deriveSessionKey("agent-session", canonical), nil
}

func StandaloneSessionKey(cfg *config.Config, agentKind, source string) string {
	projectScope := ""
	if cfg != nil {
		if projectScope = strings.TrimSpace(cfg.ProjectID); projectScope == "" {
			projectScope = strings.TrimSpace(cfg.Workspace)
		}
	}
	return deriveSessionKey("standalone", projectScope, strings.TrimSpace(agentKind), strings.TrimSpace(source))
}

func deriveSessionKey(parts ...string) string {
	payload := make([]byte, 0, 256)
	for _, part := range parts {
		payload = binary.BigEndian.AppendUint32(payload, uint32(len(part)))
		payload = append(payload, part...)
	}
	digest := sha256.Sum256(payload)
	return sessionKeyPrefix + hex.EncodeToString(digest[:16])
}
