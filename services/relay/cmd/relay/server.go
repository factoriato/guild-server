package main

import (
	"context"

	"github.com/factoriato/guild-server/internal/apitypes"
	"github.com/factoriato/guild-server/internal/health"
	"github.com/factoriato/guild-server/services/relay/internal/api"
	"github.com/factoriato/guild-server/services/relay/internal/relay"
)

type handlers struct {
	srv    *relay.Server
	checks []health.Check
}

var _ api.StrictServerInterface = (*handlers)(nil)

func (h *handlers) GetHealth(ctx context.Context, _ api.GetHealthRequestObject) (api.GetHealthResponseObject, error) {
	return api.GetHealth200JSONResponse{HealthJSONResponse: apitypes.HealthJSONResponse{Status: apitypes.Ok}}, nil
}

func (h *handlers) GetReady(ctx context.Context, _ api.GetReadyRequestObject) (api.GetReadyResponseObject, error) {
	r, ok := health.Ready(ctx, h.checks)
	if !ok {
		return api.GetReady503JSONResponse{NotReadyJSONResponse: apitypes.NotReadyJSONResponse(r)}, nil
	}
	return api.GetReady200JSONResponse{ReadyJSONResponse: apitypes.ReadyJSONResponse(r)}, nil
}

func (h *handlers) GetVersion(ctx context.Context, _ api.GetVersionRequestObject) (api.GetVersionResponseObject, error) {
	return api.GetVersion200JSONResponse{VersionJSONResponse: apitypes.VersionJSONResponse(health.VersionInfo("relay"))}, nil
}

func (h *handlers) KickSlot(ctx context.Context, req api.KickSlotRequestObject) (api.KickSlotResponseObject, error) {
	if !h.srv.Kick(ctx, req.Lobby, req.Body.Slot) {
		return api.KickSlot404Response{}, nil
	}
	return api.KickSlot204Response{}, nil
}

func (h *handlers) EndSession(ctx context.Context, req api.EndSessionRequestObject) (api.EndSessionResponseObject, error) {
	if !h.srv.End(req.Lobby) {
		return api.EndSession404Response{}, nil
	}
	return api.EndSession204Response{}, nil
}
