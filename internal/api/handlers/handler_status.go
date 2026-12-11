package handlers

import (
	"context"

	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/protocol/consts"
)

type statusResponse struct {
	HasState bool   `json:"has_state"`
	Context  string `json:"context"`
}

func (h *Handlers) HandleStatus(ctx context.Context, c *app.RequestContext) {
	hasState, stateCtx := h.app.Status()
	writeJSON(c, consts.StatusOK, statusResponse{
		HasState: hasState,
		Context:  stateCtx,
	})
}
