package decision

// The template's own kinds. An app that merges the template uses these where they
// fit and declares its own beside them, in a file of its own.
const (
	// CredentialRejected: a token, cookie, code or key was not accepted.
	CredentialRejected Kind = "credential_rejected" //nolint:gosec // A word, not a credential.
	// SessionEnded: the app ended a session, or found it already ended.
	SessionEnded Kind = "session_ended"
	// Blocked: a limit or a rule refused the work.
	Blocked Kind = "blocked"
	// EventIgnored: an event from a provider was received and not applied.
	EventIgnored Kind = "event_ignored"
	// FollowupSkipped: a follow-up, such as a notice or a clean-up step, was not
	// needed, not done or put off.
	FollowupSkipped Kind = "followup_skipped"
	// FollowupDone: a follow-up was done. Recorded only where the answer must not
	// show whether it was, so that both cases record the same amount.
	FollowupDone Kind = "followup_done"
	// FallbackUsed: the first method or value could not be used and another was.
	FallbackUsed Kind = "fallback_used"
	// RequestRepeated: the same work was asked for or done again.
	RequestRepeated Kind = "request_repeated"
	// TreatedAsEmpty: nothing was there, and that counted as success.
	TreatedAsEmpty Kind = "treated_as_empty"
	// RecordSetAside: something that could not be read was left out.
	RecordSetAside Kind = "record_set_aside"
	// AnswerReclassified: one outcome was answered as another.
	AnswerReclassified Kind = "answer_reclassified"
)

// TemplateKinds is what the template's own code records. Each reason is
// explained in docs/guides/investigating.md, "Decisions".
func TemplateKinds() []Definition {
	return []Definition{
		{
			Kind:    CredentialRejected,
			Meaning: "A token, cookie, code or key was not accepted.",
			Notable: []Reason{
				"access_token_invalid", "access_token_unknown_key",
				"api_key_address_not_allowed", "api_key_expired", "api_key_not_recognised", "api_key_not_yet_valid", "api_key_revoked", "api_key_suspended",
				"email_challenge_not_live", "email_code_last_attempt", "email_code_wrong", "pending_email_changed",
			},
			Routine: []Reason{
				"access_token_expired", "api_key_malformed", "bearer_malformed", "challenge_cookie_missing", "oauth_code_missing",
				"refresh_cookie_missing", "refresh_token_malformed", "refresh_token_unknown", "reset_grant_missing", "reset_grant_not_live",
			},
		},
		{
			Kind:    SessionEnded,
			Meaning: "The app ended a session, or found it already ended.",
			Notable: []Reason{
				"password_changed", "password_reset", "refresh_limit_reached", "refresh_token_reused", "session_row_gone", "user_gone",
			},
		},
		{
			Kind:    Blocked,
			Meaning: "A limit or a rule refused the work.",
			Notable: []Reason{
				"another_plan_pending", "csrf_cookie_missing", "csrf_token_mismatch", "csrf_token_missing", "paid_waiting_for_webhook", "rate_limited",
			},
			Routine: []Reason{"origin_not_allowed"},
		},
		{
			Kind:    EventIgnored,
			Meaning: "A provider's event was received and not applied.",
			Notable: []Reason{
				"event_stale", "event_type_unknown", "not_about_a_subscription", "payload_not_an_event", "reservation_already_settled",
				"signature_malformed", "signature_mismatch", "signature_missing", "signature_too_old", "subscription_unknown",
			},
			Routine: []Reason{"event_duplicate"},
		},
		{
			Kind:    FollowupSkipped,
			Meaning: "A follow-up, such as a notice or a clean-up step, was not needed, not done or put off.",
			Notable: []Reason{
				"cleanup_limit_reached", "newsletter_signup_failed", "notice_not_sent", "object_deletion_put_off", "object_left_behind",
				"reset_code_not_delivered", "reset_code_not_needed",
			},
		},
		{
			Kind:    FollowupDone,
			Meaning: "A follow-up was done, where the answer must not show whether it was.",
			// As long as followup_skipped with the names of their groups, so the request
			// line has the same length for both.
			Routine: []Reason{"reset_code_emailed"},
		},
		{
			Kind:    FallbackUsed,
			Meaning: "The first method or value could not be used and another was.",
			Notable: []Reason{"refresh_token_recovered"},
			Routine: []Reason{
				"provider_email_unverified", "refresh_token_in_grace", "subscription_matched_by_customer", "subscription_matched_by_metadata",
			},
		},
		{
			Kind:    RequestRepeated,
			Meaning: "The same work was asked for or done again.",
			Notable: []Reason{"expired_checkout_replaced", "expired_checkout_still_open"},
			Routine: []Reason{"address_changed_owner", "checkout_reused", "refresh_state_changed"},
		},
		{
			Kind:    TreatedAsEmpty,
			Meaning: "Nothing was there, and that counted as success.",
			Routine: []Reason{"avatar_not_there", "logout_matched_no_session", "provider_not_connected"},
		},
		{
			Kind:    RecordSetAside,
			Meaning: "Something that could not be read was left out.",
			Routine: []Reason{"date_unreadable", "front_matter_unreadable", "post_unreadable"},
		},
		{
			Kind:    AnswerReclassified,
			Meaning: "One outcome was answered as another.",
			Notable: []Reason{"failed_after_session_ended", "issuer_unreachable"},
		},
	}
}
