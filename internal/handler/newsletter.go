package handler

import (
	"context"
	"log/slog"
	"net/http"
	"strings"

	"github.com/YashedP/go-boilerplate/internal/api"
	"github.com/YashedP/go-boilerplate/internal/decision"
	"github.com/YashedP/go-boilerplate/internal/logger/logtext"
	"github.com/YashedP/go-boilerplate/internal/service/email"
)

type newsletterHandler struct {
	emailService newsletterService
}

type newsletterService interface {
	SubscribeNewsletter(ctx context.Context, email string) error
}

var _ newsletterService = email.EmailService(nil)

func NewNewsletterHandler(emailService newsletterService) *newsletterHandler {
	return &newsletterHandler{
		emailService: emailService,
	}
}

type apiNewsletterSubscribeRequest struct {
	Email string `json:"email" validate:"required,email,max=254"`
}

// APISubscribe subscribes an email address to the newsletter.
//
//	@Summary		Subscribe to newsletter
//	@Description	Accepts a newsletter signup request. Valid requests always return accepted to avoid email enumeration.
//	@Tags			newsletter
//	@Produce		json
//	@Param			request	body	apiNewsletterSubscribeRequest	true	"Newsletter subscription request"
//	@Security		CSRFToken
//	@Success		202	{object}	api.StatusResponse
//	@Failure		400	{object}	api.Problem
//	@Failure		422	{object}	api.Problem
//	@Router			/v1/newsletter/subscribe [post]
func (h *newsletterHandler) APISubscribe(w http.ResponseWriter, r *http.Request) error {
	var body apiNewsletterSubscribeRequest
	if err := api.DecodeJSON(r, &body); err != nil {
		return err //nolint:wrapcheck
	}

	body.Email = strings.TrimSpace(strings.ToLower(body.Email))
	if err := api.Validate(body); err != nil {
		return err //nolint:wrapcheck
	}

	if err := h.emailService.SubscribeNewsletter(r.Context(), body.Email); err != nil {
		slog.WarnContext(r.Context(), "api newsletter subscription error", "error", logtext.Error(err), "email", body.Email)
		decision.Record(r.Context(), decision.New(decision.FollowupSkipped, "newsletter_signup_failed").LoggedElsewhere())
		writeNewsletterAccepted(r.Context(), w)

		return nil
	}

	writeNewsletterAccepted(r.Context(), w)

	return nil
}

func writeNewsletterAccepted(ctx context.Context, w http.ResponseWriter) {
	api.WriteJSON(ctx, w, http.StatusAccepted, api.StatusResponse{Status: "accepted"})
}
