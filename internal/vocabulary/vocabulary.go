// Package vocabulary names the choices Anchor records with internal/decision: why
// a notification was late, was never sent or ended, and why a caller was refused.
// Every reason is explained in docs/guides/investigating.md, "Decisions"; a test
// holds the two together. It imports nothing else of Anchor's, so every layer can
// use it.
package vocabulary

import "github.com/YashedP/Anchor/internal/decision"

// Anchor's own kinds. Beside them it gives reasons of its own to four of the
// template's: FollowupSkipped, FallbackUsed, RequestRepeated and
// AnswerReclassified.
const (
	// NotificationSuppressed: the global pause; nothing will be sent.
	NotificationSuppressed decision.Kind = "notification_suppressed"
	// NotificationMissed: marked Missed, and why.
	NotificationMissed decision.Kind = "notification_missed"
	// PromptDeferred: a prompt was moved to a later time.
	PromptDeferred decision.Kind = "prompt_deferred"
	// PromptSkipped: a prompt, a step or a whole occurrence passed without a send.
	PromptSkipped decision.Kind = "prompt_skipped"
	// DeliveryHeld: something is due, is not sent, and stays waiting.
	DeliveryHeld decision.Kind = "delivery_held"
	// GaveUp: Anchor stopped for good.
	GaveUp decision.Kind = "gave_up"
	// DuplicateIgnored: a repeat or a lost race; nothing new was done.
	DuplicateIgnored decision.Kind = "duplicate_ignored"
	// RequestRefused: a caller was refused, by which rule.
	RequestRefused decision.Kind = "request_refused"
)

// Configure registers the vocabulary. Every binary calls it once at start-up.
func Configure() { decision.Configure(Config()) }

// Config is Anchor's vocabulary: its own kinds, and the template's without the
// reasons of the parts Anchor does not have.
func Config() decision.Config {
	return decision.Config{Kinds: kinds(), Without: removed()}
}

func kinds() []decision.Definition {
	return append(outcomes(),
		decision.Definition{
			Kind: decision.RequestRepeated,
			Notable: []decision.Reason{
				"backoff", "lease_recovered", "quota", "retry_after", "sent_not_recorded",
			},
		},
		decision.Definition{
			Kind: decision.AnswerReclassified,
			Notable: []decision.Reason{
				"cancel_not_found", "quota_exhausted", "read_as_bad_content", "read_as_bad_credentials", "receipt_missing",
				"receipt_not_found", "refused_without_reason", "short_limit", "shown_as_unavailable", "unreadable_answer",
			},
		},
		decision.Definition{
			Kind: decision.FollowupSkipped,
			Notable: []decision.Reason{
				"answered_during_send", "cancel_failed", "cancel_without_credentials", "closed_by_own_clock", "pass_ended_by_error",
				"pushover_unavailable", "receipt_credentials_missing", "receipt_credentials_unreadable", "receipt_left_active",
			},
			Routine: []decision.Reason{"pass_ended_after_answer"},
		},
		decision.Definition{
			Kind:    decision.FallbackUsed,
			Routine: []decision.Reason{"oldest_batch_too", "oldest_delivery_claimed"},
		},
		decision.Definition{
			Kind:    DuplicateIgnored,
			Meaning: "A repeat or a lost race: nothing new was done.",
			Notable: []decision.Reason{"already_accepted", "idempotency_key_seen", "reminder_key_seen"},
			Routine: []decision.Reason{"already_ended", "changed_meanwhile", "claim_lost", "rule_claimed_elsewhere"},
		},
		decision.Definition{
			Kind:    RequestRefused,
			Meaning: "A caller was refused: which rule, where the answer does not say it.",
			Notable: []decision.Reason{
				"bulk_item_refused", "callback_mismatch", "callback_not_checked", "callback_unknown", "callback_without_credential",
				"idempotency_key_reused", "link_expired", "link_missing", "link_not_checked", "link_notification_ended",
				"link_revoked", "link_unknown_notification", "link_unknown_token",
			},
		},
	)
}

// outcomes are the kinds that say why a notification was late, was not sent, or
// ended.
func outcomes() []decision.Definition {
	return []decision.Definition{
		{
			Kind:    NotificationSuppressed,
			Meaning: "Created, or turned, Suppressed because of the global pause: nothing will be sent.",
			Notable: []decision.Reason{"global_pause", "pause_started"},
		},
		{
			Kind:    NotificationMissed,
			Meaning: "Marked Missed.",
			Notable: []decision.Reason{
				"deadline_passed", "deadline_passed_in_queue", "no_allowed_time", "past_catch_up_grace", "superseded_by_next_run",
			},
		},
		{
			Kind:    PromptDeferred,
			Meaning: "A prompt, or a rule's next run, was moved to another time.",
			Notable: []decision.Reason{
				"birthday_policy_changed", "completion_grace", "delivery_window", "quiet_hours", "quiet_hours_and_delivery_window", "timezone_changed",
			},
		},
		{
			Kind:    PromptSkipped,
			Meaning: "A prompt, a step or a whole occurrence passed without a send.",
			Notable: []decision.Reason{
				"later_steps_folded", "nothing_to_send", "notification_ended", "occurrence_cutoff_passed", "step_has_no_allowed_time",
				"step_not_due", "steps_cutoff_passed",
			},
		},
		{
			Kind:    DeliveryHeld,
			Meaning: "Something is due, is not sent, and stays waiting.",
			Notable: []decision.Reason{
				"connection_unhealthy", "credentials_refused", "credentials_unreadable", "no_integration", "tick_ended_by_error",
			},
		},
		{
			Kind:    GaveUp,
			Meaning: "Anchor stopped for good, or an owner's change stopped it.",
			Notable: []decision.Reason{
				"account_deleted", "automation_deleted", "content_refused", "credentials_changed", "credentials_cleared", "last_receipt_expired",
				"maximum_prompts_used", "receipt_never_given", "recovery_window_over", "reminder_changed", "reminder_deleted", "schedule_ended",
			},
		},
	}
}

// removed are the template's reasons for billing, webhooks, stored objects, the
// newsletter and the blog, which Anchor does not have.
func removed() []decision.Reason {
	return []decision.Reason{
		"another_plan_pending", "avatar_not_there", "checkout_reused", "date_unreadable", "event_duplicate", "event_stale",
		"event_type_unknown", "expired_checkout_replaced", "expired_checkout_still_open", "newsletter_signup_failed", "not_about_a_subscription",
		"object_deletion_put_off", "object_left_behind", "paid_waiting_for_webhook", "payload_not_an_event", "post_unreadable",
		"reservation_already_settled", "signature_malformed", "signature_mismatch", "signature_missing", "signature_too_old",
		"subscription_matched_by_customer", "subscription_matched_by_metadata", "subscription_unknown",
	}
}
