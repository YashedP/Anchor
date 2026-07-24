package handler

import (
	"context"
	"errors"
	"net/http"

	"github.com/YashedP/Anchor/internal/api"
	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/service"
	"github.com/YashedP/Anchor/internal/timestamp"
)

const responseTokenHeader = "X-Anchor-Response-Token" //nolint:gosec // This is a header name, not a credential.

type OccurrenceResponseHandler struct {
	service occurrenceResponseService
}

type PushoverCallbackHandler struct {
	reconciler interface {
		ReconcileCallback(ctx context.Context, publicID string) error
	}
}

type occurrenceResponseService interface {
	View(ctx context.Context, publicID, rawToken string) (*model.NotificationOccurrence, error)
	Respond(ctx context.Context, publicID, rawToken, action string, snoozedUntil *timestamp.Time, note *string) (*model.NotificationOccurrence, error)
}

var _ occurrenceResponseService = (*service.ResponseTokenService)(nil)

func NewOccurrenceResponseHandler(responseService occurrenceResponseService) *OccurrenceResponseHandler {
	return &OccurrenceResponseHandler{service: responseService}
}

func NewPushoverCallbackHandler(reconciler interface {
	ReconcileCallback(ctx context.Context, publicID string) error
},
) *PushoverCallbackHandler {
	return &PushoverCallbackHandler{reconciler: reconciler}
}

// APIView returns the narrow notification-response capability.
//
//	@Summary	View response-capable notification
//	@Tags		notification-responses
//	@Produce	json
//	@Param		occurrence_public_id	path		string	true	"Public occurrence ID"
//	@Param		X-Anchor-Response-Token	header		string	true	"Opaque response token"
//	@Success	200						{object}	model.NotificationOccurrence
//	@Failure	404						{object}	api.Problem
//	@Failure	410						{object}	api.Problem
//	@Router		/v1/occurrence-responses/{occurrence_public_id} [get]
func (h *OccurrenceResponseHandler) APIView(w http.ResponseWriter, r *http.Request) error {
	occurrence, err := h.service.View(r.Context(), r.PathValue("occurrence_public_id"), r.Header.Get(responseTokenHeader))
	if err != nil {
		return mapResponseTokenError(err)
	}
	api.WriteJSON(r.Context(), w, http.StatusOK, occurrence)

	return nil
}

// APIRespond applies a capability-scoped response action.
//
//	@Summary	Respond through a notification capability
//	@Tags		notification-responses
//	@Accept		json
//	@Produce	json
//	@Param		occurrence_public_id	path		string			true	"Public occurrence ID"
//	@Param		X-Anchor-Response-Token	header		string			true	"Opaque response token"
//	@Param		request					body		responseRequest	false	"Action parameters"
//	@Success	200						{object}	model.NotificationOccurrence
//	@Failure	409						{object}	api.Problem
//	@Failure	404						{object}	api.Problem
//	@Failure	410						{object}	api.Problem
//	@Failure	422						{object}	api.Problem
//	@Router		/v1/occurrence-responses/{occurrence_public_id}/acknowledge [post]
//	@Router		/v1/occurrence-responses/{occurrence_public_id}/complete [post]
//	@Router		/v1/occurrence-responses/{occurrence_public_id}/snooze [post]
//	@Router		/v1/occurrence-responses/{occurrence_public_id}/skip [post]
func (h *OccurrenceResponseHandler) APIRespond(w http.ResponseWriter, r *http.Request) error {
	var body responseRequest
	if r.Body != nil && r.ContentLength != 0 {
		if err := api.DecodeJSON(r, &body); err != nil {
			return err
		}
	}

	occurrence, err := h.service.Respond(
		r.Context(),
		r.PathValue("occurrence_public_id"),
		r.Header.Get(responseTokenHeader),
		r.PathValue("action"),
		body.SnoozedUntil,
		body.Note,
	)
	if err != nil {
		if errors.Is(err, service.ErrResponseTokenInvalid) || errors.Is(err, service.ErrResponseTokenExpired) {
			return mapResponseTokenError(err)
		}

		return mapAnchorAPIError(err)
	}
	api.WriteJSON(r.Context(), w, http.StatusOK, occurrence)

	return nil
}

func (h *OccurrenceResponseHandler) APIAcknowledge(w http.ResponseWriter, r *http.Request) error {
	r.SetPathValue("action", "acknowledge")

	return h.APIRespond(w, r)
}

func (h *OccurrenceResponseHandler) APIComplete(w http.ResponseWriter, r *http.Request) error {
	r.SetPathValue("action", "complete")

	return h.APIRespond(w, r)
}

func (h *OccurrenceResponseHandler) APISnooze(w http.ResponseWriter, r *http.Request) error {
	r.SetPathValue("action", "snooze")

	return h.APIRespond(w, r)
}

func (h *OccurrenceResponseHandler) APISkip(w http.ResponseWriter, r *http.Request) error {
	r.SetPathValue("action", "skip")

	return h.APIRespond(w, r)
}

func mapResponseTokenError(err error) error {
	if errors.Is(err, service.ErrResponseTokenExpired) {
		return api.Error(http.StatusGone, "response_link_expired", "Response link expired", "This response link is no longer available.")
	}

	return api.Error(http.StatusNotFound, "response_link_invalid", "Response link unavailable", "This response link is invalid or unavailable.")
}

// APIReceipt treats an unsigned Pushover callback only as a reconciliation hint.
//
//	@Summary	Reconcile a Pushover emergency receipt
//	@Tags		webhooks
//	@Param		delivery_public_id	path	string	true	"Unguessable delivery callback ID"
//	@Success	204
//	@Router		/webhooks/pushover/receipts/{delivery_public_id} [post]
func (h *PushoverCallbackHandler) APIReceipt(w http.ResponseWriter, r *http.Request) error {
	if err := h.reconciler.ReconcileCallback(r.Context(), r.PathValue("delivery_public_id")); err != nil {
		if errors.Is(err, service.ErrCallbackInvalid) {
			return api.Error(http.StatusNotFound, "callback_not_found", "Callback unavailable", "This callback is invalid or unavailable.")
		}
		return err
	}
	api.WriteNoContent(w)

	return nil
}
