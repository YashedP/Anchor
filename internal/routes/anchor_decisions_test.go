//nolint:paralleltest // These tests replace the process-wide tracer provider and logger.
package routes_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/YashedP/Anchor/internal/decision/decisiontest"
	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/service"
	"github.com/YashedP/Anchor/internal/vocabulary"
)

// Hypothesis: why a response link or a receipt callback was refused is on no line,
// or recording it differs between causes the caller must not tell apart.
func TestRefusedCapabilitiesAreOneChoiceEach(t *testing.T) {
	const (
		token, expired, revoked = "MARK-LIVE", "MARK-EXPIRED", "MARK-REVOKED"
		noCredential, mismatch  = "MARK-CALLBACK-NONE", "MARK-CALLBACK-OTHER"
		public                  = "/v1/notification-responses/"
		callback                = "/webhooks/pushover/receipts/"
	)

	vocabulary.Configure()

	tracer := newRequestTracer(t)
	tracer.connectPushover(t)

	create := func(key string) *model.Notification {
		notification, _, err := tracer.anchor.CreateDirectNotification(context.Background(), tracer.userID, service.DirectNotificationInput{
			IdempotencyKey: key, Title: "title", Message: "message",
		})
		if err != nil {
			t.Fatal(err)
		}

		return notification
	}
	open, ended := create("open"), create("ended")

	addToken := func(id, raw, notificationID, expiresAt string, revokedAt any) {
		hash := sha256.Sum256([]byte(raw))
		tracer.exec(`INSERT INTO notification_response_tokens (id,notification_id,user_id,token_hash,created_at,expires_at,revoked_at)
			VALUES ($1,$2,$3,$4,'2020-01-01T00:00:00Z',$5,$6)`, id, notificationID, tracer.userID, hex.EncodeToString(hash[:]), expiresAt, revokedAt)
	}
	addToken("expired", expired, open.ID, "2020-01-02T00:00:00Z", nil)
	addToken("revoked", revoked, open.ID, "2999-01-01T00:00:00Z", "2020-01-02T00:00:00Z")
	addToken("live", token, ended.ID, "2999-01-01T00:00:00Z", nil)
	tracer.exec("UPDATE notifications SET state='completed' WHERE id=$1", ended.ID)

	tracer.addDelivery("delivery-1", noCredential)
	tracer.addDelivery("delivery-2", mismatch)
	tracer.exec("UPDATE notification_deliveries SET callback_credential_hash=NULL WHERE id='delivery-1'")
	tracer.exec("UPDATE notification_deliveries SET callback_credential_hash='other' WHERE id='delivery-2'")

	for _, test := range []struct {
		method, path, token string
		status              int
		reason              string
		// line says that the choice has a line of its own; mismatch has another.
		line bool
	}{
		{http.MethodGet, public + open.PublicID, "", http.StatusNotFound, "link_missing", true},
		{http.MethodGet, public + "nobody", token, http.StatusNotFound, "link_unknown_notification", true},
		{http.MethodGet, public + open.PublicID, "guess", http.StatusNotFound, "link_unknown_token", true},
		{http.MethodGet, public + open.PublicID, expired, http.StatusGone, "link_expired", true},
		{http.MethodGet, public + open.PublicID, revoked, http.StatusGone, "link_revoked", true},
		{http.MethodGet, public + ended.PublicID, token, http.StatusGone, "link_notification_ended", true},
		{http.MethodPost, callback + "nobody", "", http.StatusNotFound, "callback_unknown", true},
		{http.MethodPost, callback + noCredential, "", http.StatusNotFound, "callback_without_credential", true},
		{http.MethodPost, callback + mismatch, "", http.StatusNotFound, "callback_mismatch", false},
	} {
		before := len(tracer.lines.With("decision"))
		request := httptest.NewRequestWithContext(context.Background(), test.method, test.path, nil)

		if test.token != "" {
			request.Header.Set("X-Anchor-Response-Token", test.token)
		}

		response, notes := decisionsOf(tracer.handler, request)
		if response.Code != test.status {
			t.Errorf("%s: status = %d, want %d", test.reason, response.Code, test.status)
		}

		decisiontest.Want(t, notes, "request_refused "+test.reason)

		if len(notes[0].Facts) != 0 {
			t.Errorf("%s has the facts %v, unlike the others", test.reason, notes[0].Facts)
		}

		if wrote := len(tracer.lines.With("decision")) > before; wrote != test.line {
			t.Errorf("%s: a decision line was written: %v, want %v", test.reason, wrote, test.line)
		}
	}

	if len(tracer.lines.With("Anchor callback verification failed")) != 1 {
		t.Error("the mismatch lost its own line")
	}

	tracer.exec("DROP TABLE notification_deliveries")

	_, notes := decisionsOf(tracer.handler, httptest.NewRequestWithContext(context.Background(), http.MethodPost, callback+mismatch, nil))
	decisiontest.Want(t, notes, "request_refused callback_not_checked")
}

// Hypothesis: a request that Anchor's own limiters refuse is not counted among
// those the other limiters refuse.
func TestAnchorLimitersAreCounted(t *testing.T) {
	const allowed = 20

	fixture := newAuthenticatedSecurityRouteFixture(t)
	ask := func() *http.Request {
		return httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/notification-responses/nobody", nil)
	}

	for range allowed {
		_, notes := decisionsOf(fixture.handler, ask())
		decisiontest.Want(t, notes, "request_refused link_missing")
	}

	response, notes := decisionsOf(fixture.handler, ask())
	if response.Code != http.StatusTooManyRequests || response.Header().Get("Retry-After") != "" {
		t.Errorf("status = %d, headers = %v: the answer changed", response.Code, response.Header())
	}

	decisiontest.Want(t, notes, "blocked rate_limited limiter=response_link")
}
