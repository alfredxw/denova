package app

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	agentchat "denova/internal/agents/chat"
	agentcontext "denova/internal/agents/context"
	agentexecution "denova/internal/agents/execution"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/session"
	"denova/internal/book"
	"denova/internal/interactive"

	agentschema "github.com/alfredxw/denova/agent/schema"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
)

func (a *App) sessionCanonicalInput(
	ctx context.Context,
	request agentexecution.CanonicalInputRequest,
) (agentcanonical.CanonicalAdapter, error) {
	resolved := request.Request
	if len(resolved.CommentIDs) > 0 {
		workspace := strings.TrimSpace(request.Binding.Workspace)
		stateRoot := ""
		var versionSvc *book.VersionService
		if projectID := strings.TrimSpace(request.Binding.ProjectID); projectID != "" {
			_, layout, err := a.resolveProject(projectID, true)
			if err != nil {
				return nil, err
			}
			workspace = layout.ContentRoot
			stateRoot = layout.StoreRoot
			if res, vErr := a.ProjectFiles().ProjectVersions(projectID); vErr == nil {
				versionSvc = res.VersionService
			}
		} else {
			a.mu.RLock()
			if a.cfg != nil {
				stateRoot = a.cfg.ProjectStoreDir
			}
			versionSvc = a.versionService
			a.mu.RUnlock()
		}
		runtime := ideChatRuntime{
			workspace:      workspace,
			projectStore:   stateRoot,
			bookService:    book.NewService(workspace),
			versionService: versionSvc,
			sess:           &session.Session{ID: request.Binding.SessionID},
		}
		if err := (&ChatAppService{app: a}).resolveReviewFeedback(ctx, runtime, &resolved); err != nil {
			return nil, err
		}
	}
	request.Request = resolved
	return agentcanonical.CanonicalAdapterFuncs{
		CapabilityIdentity: request.Identity,
		MaterializeInputFn: func(ctx context.Context, input agentcanonical.InputCommitRequest) (agentcanonical.CommitReceipt, error) {
			intent, err := sessionCanonicalInputIntent(request)
			if err != nil {
				return agentcanonical.CommitReceipt{}, err
			}
			intent.Checkpoint = input.Checkpoint
			receipt, err := a.commitSessionAcceptedInput(ctx, request.Binding, intent)
			if err != nil {
				return agentcanonical.CommitReceipt{}, err
			}
			if request.Options.InputCommitEffect != nil {
				if err := request.Options.InputCommitEffect.Apply(ctx, canonicalInputEffectRequest(input.Identity, input.Hash)); err != nil {
					return agentcanonical.CommitReceipt{}, fmt.Errorf("run Denova input-commit callback: %w", err)
				}
			}
			return agentcanonical.CommitReceipt{Revision: strconv.FormatUint(receipt.ContextRevision, 10)}, nil
		},
	}, nil
}

func canonicalInputEffectRequest(identity agentcanonical.CommitIdentity, hash string) agentrun.InputCommitEffectRequest {
	return agentrun.InputCommitEffectRequest{
		CommandID: identity.CommandID, OperationID: identity.RunID, Cycle: identity.Cycle, Hash: hash,
	}
}

func sessionCanonicalInputIntent(
	request agentexecution.CanonicalInputRequest,
) (session.DomainCommitIntent, error) {
	if request.Input.Text != agentchat.CallerView(request.Request).Message {
		return session.DomainCommitIntent{}, errors.New("accepted Session input changed after admission")
	}
	intent, err := session.NewDomainCommitIntent(session.DomainCommitIdentity{
		CommandID: string(request.CommandID), OperationID: string(request.RunID), Cycle: request.Cycle,
	}, agentschema.UserMessageWithAttachments(request.Input.Text, request.Input.Attachments), session.MessageMetadata{
		AgentKind:      request.Options.AgentKind,
		UserReferences: cloneCanonicalUserReferences(agentchat.UserMessageReferencesForRequest(request.Request)),
		DisplayContent: request.Request.DisplayMessage,
		ContextOnly:    request.Request.InputVisibility == agentrun.InputModelOnly,
	})
	if err != nil {
		return session.DomainCommitIntent{}, err
	}
	return intent, nil
}

func cloneCanonicalUserReferences(references []agentcontext.UserReference) []agentcontext.UserReference {
	return append([]agentcontext.UserReference(nil), references...)
}

func (a *App) commitSessionAcceptedInput(
	ctx context.Context,
	binding agentrun.RuntimeBinding,
	intent session.DomainCommitIntent,
) (session.DomainCommitReceipt, error) {
	if a != nil {
		a.mu.RLock()
		projectID := ""
		if a.cfg != nil {
			projectID = strings.TrimSpace(a.cfg.ProjectID)
		}
		store := a.sessionStore
		a.mu.RUnlock()
		if store != nil && projectID != "" && projectID == strings.TrimSpace(binding.ProjectID) {
			sess, err := store.Get(binding.SessionID)
			if err != nil {
				return session.DomainCommitReceipt{}, err
			}
			return sess.CommitDomainMessageContext(ctx, intent)
		}
	}
	dir, err := a.sessionDirectoryForBinding(binding)
	if err != nil {
		return session.DomainCommitReceipt{}, err
	}
	return session.CommitStoredDomainMessage(ctx, dir, binding.SessionID, intent)
}

func (a *App) gameCanonicalInput(
	_ context.Context,
	request agentexecution.CanonicalInputRequest,
) (agentcanonical.CanonicalAdapter, error) {
	_, layout, err := a.resolveProject(request.Binding.ProjectID, true)
	if err != nil {
		return nil, err
	}
	return agentcanonical.CanonicalAdapterFuncs{
		CapabilityIdentity: request.Identity,
		MaterializeInputFn: func(_ context.Context, input agentcanonical.InputCommitRequest) (agentcanonical.CommitReceipt, error) {
			intent, err := interactive.NewPlayerInputIntent(interactive.DomainCommitIdentity{
				CommandID: string(request.CommandID), OperationID: string(request.RunID), Cycle: request.Cycle,
			}, request.Binding.BranchID, request.Input.Text)
			if err != nil {
				return agentcanonical.CommitReceipt{}, err
			}
			intent, err = intent.WithAttachments(request.Input.Attachments)
			if err != nil {
				return agentcanonical.CommitReceipt{}, err
			}
			if request.Request.InputVisibility == agentrun.InputModelOnly {
				intent, err = intent.WithContextOnly()
				if err != nil {
					return agentcanonical.CommitReceipt{}, err
				}
			}
			intent.Checkpoint = input.Checkpoint
			receipt, err := interactive.NewStore(layout.ContentRoot).CommitPlayerInput(request.Binding.StoryID, intent)
			if err != nil {
				return agentcanonical.CommitReceipt{}, err
			}
			return agentcanonical.CommitReceipt{Revision: receipt.Revision}, nil
		},
	}, nil
}

func (a *App) sessionDirectoryForBinding(binding agentrun.RuntimeBinding) (string, error) {
	if strings.TrimSpace(binding.SessionID) == "" {
		return "", errors.New("Session canonical input binding has no session id")
	}
	if a != nil && a.projectRegistry != nil {
		if projectID := strings.TrimSpace(binding.ProjectID); projectID != "" {
			record, err := a.projectRegistry.Get(projectID)
			if err != nil {
				return "", err
			}
			layout, err := a.projectRegistry.EnsureStore(record)
			if err != nil {
				return "", err
			}
			return layout.SessionsDir(), nil
		}
		if workspace := strings.TrimSpace(binding.Workspace); workspace != "" {
			record, found, err := a.projectRegistry.FindByPath(workspace, true)
			if err != nil {
				return "", err
			}
			if found {
				layout, err := a.projectRegistry.EnsureStore(record)
				if err != nil {
					return "", err
				}
				return layout.SessionsDir(), nil
			}
		}
	}
	workspace := strings.TrimSpace(binding.Workspace)
	if workspace == "" {
		return "", errors.New("Session canonical input binding has no workspace")
	}
	return book.NewState(workspace).SessionDir(), nil
}
