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

type NotificationResponseHandler struct {
	service notificationResponseService
}

type PushoverCallbackHandler struct {
	reconciler interface {
		ReconcileCallback(ctx context.Context, publicID string) error
	}
}

type notificationResponseService interface {
	View(ctx context.Context, publicID, rawToken string) (*model.Notification, error)
	Respond(ctx context.Context, publicID, rawToken, action string, snoozedUntil *timestamp.Time, note *string) (*model.Notification, error)
}

var _ notificationResponseService = (*service.ResponseTokenService)(nil)

func NewNotificationResponseHandler(responseService notificationResponseService) *NotificationResponseHandler {
	return &NotificationResponseHandler{service: responseService}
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
//	@Param		notification_public_id	path		string	true	"Public notification ID"
//	@Param		X-Anchor-Response-Token	header		string	true	"Opaque response token"
//	@Success	200						{object}	model.Notification
//	@Failure	404						{object}	api.Problem
//	@Failure	410						{object}	api.Problem
//	@Router		/v1/notification-responses/{notification_public_id} [get]
func (h *NotificationResponseHandler) APIView(w http.ResponseWriter, r *http.Request) error {
	notification, err := h.service.View(r.Context(), r.PathValue("notification_public_id"), r.Header.Get(responseTokenHeader))
	if err != nil {
		return mapResponseTokenError(err)
	}
	api.WriteJSON(r.Context(), w, http.StatusOK, notification)

	return nil
}

// APIRespond applies a capability-scoped response action.
//
//	@Summary	Respond through a notification capability
//	@Tags		notification-responses
//	@Accept		json
//	@Produce	json
//	@Param		notification_public_id	path		string			true	"Public notification ID"
//	@Param		X-Anchor-Response-Token	header		string			true	"Opaque response token"
//	@Param		request					body		responseRequest	false	"Action parameters"
//	@Success	200						{object}	model.Notification
//	@Failure	409						{object}	api.Problem
//	@Failure	404						{object}	api.Problem
//	@Failure	410						{object}	api.Problem
//	@Failure	422						{object}	api.Problem
//	@Router		/v1/notification-responses/{notification_public_id}/acknowledge [post]
//	@Router		/v1/notification-responses/{notification_public_id}/complete [post]
//	@Router		/v1/notification-responses/{notification_public_id}/skip [post]
func (h *NotificationResponseHandler) APIRespond(w http.ResponseWriter, r *http.Request) error {
	var body responseRequest
	if r.Body != nil && r.ContentLength != 0 {
		if err := api.DecodeJSON(r, &body); err != nil {
			return err
		}
	}

	notification, err := h.service.Respond(
		r.Context(),
		r.PathValue("notification_public_id"),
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
	api.WriteJSON(r.Context(), w, http.StatusOK, notification)

	return nil
}

func (h *NotificationResponseHandler) APIAcknowledge(w http.ResponseWriter, r *http.Request) error {
	r.SetPathValue("action", "acknowledge")

	return h.APIRespond(w, r)
}

func (h *NotificationResponseHandler) APIComplete(w http.ResponseWriter, r *http.Request) error {
	r.SetPathValue("action", "complete")

	return h.APIRespond(w, r)
}

// APISnooze postpones the current escalation step through a response capability.
//
//	@Summary		Snooze through a notification capability
//	@Description	Postpones a notification through its response capability and replays the same escalation step and urgency at the requested time. Explicit snooze times bypass quiet hours and delivery windows but must be in the future and strictly before the fixed deadline.
//	@Tags			notification-responses
//	@Accept			json
//	@Produce		json
//	@Param			notification_public_id	path		string			true	"Public notification ID"
//	@Param			X-Anchor-Response-Token	header		string			true	"Opaque response token"
//	@Param			request					body		responseRequest	true	"Snooze parameters"
//	@Success		200						{object}	model.Notification
//	@Failure		409						{object}	api.Problem
//	@Failure		404						{object}	api.Problem
//	@Failure		410						{object}	api.Problem
//	@Failure		422						{object}	api.Problem
//	@Router			/v1/notification-responses/{notification_public_id}/snooze [post]
func (h *NotificationResponseHandler) APISnooze(w http.ResponseWriter, r *http.Request) error {
	r.SetPathValue("action", "snooze")

	return h.APIRespond(w, r)
}

func (h *NotificationResponseHandler) APISkip(w http.ResponseWriter, r *http.Request) error {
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
		if service.FailureLogged(err) && !errors.Is(err, context.Canceled) {
			// The pass wrote its line with the receipt's ids, so this answers as for
			// any unexpected error without writing a second one.
			return api.Error(http.StatusInternalServerError, "internal_error", "Internal server error", "An unexpected error occurred.")
		}
		return err
	}
	api.WriteNoContent(w)

	return nil
}
