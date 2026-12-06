package external

import (
	"context"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/session"
)

// SettleAborted closes abandoned runs, cancels pending questions, and settles
// any remaining interrupted host tools after an explicit task abort. Committed
// write/edit receipts are preserved via Reconcile before recording unknown outcomes.
func (service *Service) SettleAborted(ctx context.Context, projectID string, sess *session.Session, workspace, stateRoot string) error {
	if err := service.Recover(ctx, projectID, sess); err != nil {
		return err
	}
	questions, err := sess.PendingExternalAsks(ctx)
	if err != nil {
		return err
	}
	for _, question := range questions {
		if _, _, err := service.ResolveAsk(ctx, projectID, sess, question.ID, session.AskCancelled, nil, agentrun.AbortReasonUserRequested); err != nil {
			return err
		}
	}
	return Reconcile(ctx, sess, workspace, stateRoot)
}
