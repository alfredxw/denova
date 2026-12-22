package handlers

import (
	"context"
	"errors"

	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/protocol/consts"

	"denova/config"
	"denova/internal/agents/decision"
)

// HandleDecisionPing validates an inline, potentially unsaved decision
// endpoint/profile with one minimal System One choice question.
func (h *Handlers) HandleDecisionPing(ctx context.Context, c *app.RequestContext) {
	var body struct {
		Endpoint config.DecisionEndpointSettings `json:"endpoint"`
		Profile  config.DecisionProfileSettings  `json:"profile"`
	}
	if err := decodeStrictJSONRequest(c.Request.Body(), &body); err != nil {
		writeErrorKey(c, consts.StatusBadRequest, "api.common.invalidRequestWithDetail", "detail", err.Error())
		return
	}
	result, err := decision.Ping(ctx, body.Endpoint, body.Profile)
	if err != nil {
		if errors.Is(err, decision.ErrPingConfiguration) {
			writeErrorKey(c, consts.StatusBadRequest, "api.common.invalidRequestWithDetail", "detail", err.Error())
			return
		}
		writeError(c, consts.StatusUnprocessableEntity, err.Error())
		return
	}
	writeJSON(c, consts.StatusOK, result)
}
