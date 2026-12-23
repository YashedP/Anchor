package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/YashedP/go-boilerplate/internal/decision"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/repository"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

type SubscriptionService struct {
	repo                repository.SubscriptionRepository
	checkoutReservation repository.CheckoutReservationRepository
}

var (
	ErrCheckoutPending            = errors.New("checkout pending")
	ErrInvalidCheckoutReservation = errors.New("invalid checkout reservation")
)

var _ subscriptionReader = (*SubscriptionService)(nil)

type CheckoutCompletion struct {
	ReservationID          string
	UserID                 string
	SubscriptionID         string
	PlanID                 model.SubscriptionPlanID
	Rank                   int
	ProviderSessionID      string
	ProviderCustomerID     string
	ProviderSubscriptionID string
}

type CheckoutExpiration struct {
	ReservationID     string
	UserID            string
	SubscriptionID    string
	PlanID            model.SubscriptionPlanID
	ProviderSessionID string
}

type CheckoutReservationRequest struct {
	Provider        model.SubscriptionProvider
	PlanID          model.SubscriptionPlanID
	Interval        model.SubscriptionInterval
	ProviderPriceID string
	CustomerEmail   string
	SuccessURL      string
	CancelURL       string
	ExpiresAt       timestamp.Time
}

func NewSubscriptionService(
	repo repository.SubscriptionRepository,
	checkoutReservation repository.CheckoutReservationRepository,
) *SubscriptionService {
	return &SubscriptionService{repo: repo, checkoutReservation: checkoutReservation}
}

func (s *SubscriptionService) IsNotFound(err error) bool {
	return errors.Is(err, repository.ErrSubscriptionNotFound)
}

func (s *SubscriptionService) Subscription(ctx context.Context, userID string) (*model.Subscription, error) {
	sub, err := s.repo.ByUserID(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("failed to get subscription: %w", err)
	}

	return sub, nil
}

func (s *SubscriptionService) HasBillingState(ctx context.Context) (bool, error) {
	hasBillingState, err := s.repo.HasBillingState(ctx)
	if err != nil {
		return false, fmt.Errorf("check subscription billing state: %w", err)
	}

	return hasBillingState, nil
}

func (s *SubscriptionService) ByID(ctx context.Context, userID, subscriptionID string) (*model.Subscription, error) {
	sub, err := s.repo.ByID(ctx, userID, subscriptionID)
	if err != nil {
		return nil, fmt.Errorf("failed to get subscription by id: %w", err)
	}

	return sub, nil
}

func (s *SubscriptionService) ByProviderSubscriptionID(ctx context.Context, provider model.SubscriptionProvider, providerSubID string) (*model.Subscription, error) {
	sub, err := s.repo.ByProviderSubscriptionID(ctx, provider, providerSubID)
	if err != nil {
		return nil, fmt.Errorf("failed to get subscription by provider ID: %w", err)
	}

	return sub, nil
}

func (s *SubscriptionService) ByProviderCustomerID(ctx context.Context, provider model.SubscriptionProvider, providerCustomerID string) (*model.Subscription, error) {
	sub, err := s.repo.ByProviderCustomerID(ctx, provider, providerCustomerID)
	if err != nil {
		return nil, fmt.Errorf("failed to get subscription by provider customer ID: %w", err)
	}

	return sub, nil
}

func (s *SubscriptionService) ReconcileProviderIdentifiers(
	ctx context.Context,
	event model.ProviderEvent,
	subscriptionID string,
	rank int,
	providerCustomerID, providerSubscriptionID string,
) (bool, error) {
	applied, err := s.repo.ReconcileProviderIdentifiers(
		ctx,
		event,
		subscriptionID,
		rank,
		providerCustomerID,
		providerSubscriptionID,
	)
	if err != nil {
		return false, fmt.Errorf("reconcile provider identifiers: %w", err)
	}

	return applied, nil
}

func (s *SubscriptionService) RecordProviderEvent(
	ctx context.Context,
	event model.ProviderEvent,
	subscriptionID string,
) (bool, error) {
	recorded, err := s.repo.RecordProviderEvent(ctx, event, subscriptionID)
	if err != nil {
		return false, fmt.Errorf("record provider event: %w", err)
	}

	return recorded, nil
}

func (s *SubscriptionService) ApplyProviderEvent(
	ctx context.Context,
	event model.ProviderEvent,
	subscriptionID string,
	rank int,
	update model.ProviderSubscriptionUpdate,
) (bool, error) {
	applied, err := s.repo.ApplyProviderEvent(ctx, event, subscriptionID, rank, update)
	if err != nil {
		return false, fmt.Errorf("apply provider event: %w", err)
	}

	return applied, nil
}

func (s *SubscriptionService) ReserveCheckout(
	ctx context.Context,
	userID string,
	request CheckoutReservationRequest,
) (*model.CheckoutReservation, error) {
	now := timestamp.Now()
	candidate := &model.CheckoutReservation{
		ID:              uuid.New().String(),
		Provider:        request.Provider,
		PlanID:          request.PlanID,
		Interval:        request.Interval,
		ProviderPriceID: request.ProviderPriceID,
		CustomerEmail:   request.CustomerEmail,
		SuccessURL:      request.SuccessURL,
		CancelURL:       request.CancelURL,
		Status:          model.CheckoutReservationPending,
		ExpiresAt:       request.ExpiresAt,
		CreatedAt:       now,
		UpdatedAt:       now,
	}

	reservation, err := s.checkoutReservation.Acquire(ctx, userID, candidate)
	switch {
	case errors.Is(err, repository.ErrSubscriptionBillingActive):
		return nil, ErrActiveSubscription
	case errors.Is(err, repository.ErrCheckoutPending):
		// The answer is checkout_pending for both. The first ends when that checkout
		// is finished or expires, the second only when the webhook arrives.
		if errors.Is(err, repository.ErrCheckoutAwaitingWebhook) {
			decision.Record(ctx, decision.New(decision.Blocked, "paid_waiting_for_webhook"))
		} else {
			decision.Record(ctx, decision.New(decision.Blocked, "another_plan_pending", decision.Name("plan_id", string(request.PlanID))))
		}

		return nil, ErrCheckoutPending
	case err != nil:
		return nil, fmt.Errorf("reserve checkout: %w", err)
	default:
		return reservation, nil
	}
}

func (s *SubscriptionService) FinalizeCheckout(
	ctx context.Context,
	reservationID, providerSessionID, checkoutURL string,
) (*model.CheckoutReservation, error) {
	reservation, err := s.checkoutReservation.Finalize(
		ctx,
		reservationID,
		providerSessionID,
		checkoutURL,
		timestamp.Now(),
	)
	if err != nil {
		return nil, fmt.Errorf("finalize checkout: %w", err)
	}

	return reservation, nil
}

func (s *SubscriptionService) ConfirmCheckoutExpired(
	ctx context.Context,
	reservationID, providerSessionID string,
) (bool, error) {
	expired, err := s.checkoutReservation.ConfirmExpired(
		ctx,
		reservationID,
		providerSessionID,
		timestamp.Now(),
	)
	if err != nil {
		return false, fmt.Errorf("confirm checkout expired: %w", err)
	}

	return expired, nil
}

func (s *SubscriptionService) CompleteCheckout(
	ctx context.Context,
	event model.ProviderEvent,
	completion CheckoutCompletion,
) (bool, error) {
	applied, err := s.checkoutReservation.Complete(ctx, event, repository.CheckoutCompletion{
		ReservationID:          completion.ReservationID,
		UserID:                 completion.UserID,
		SubscriptionID:         completion.SubscriptionID,
		PlanID:                 completion.PlanID,
		Rank:                   completion.Rank,
		ProviderSessionID:      completion.ProviderSessionID,
		ProviderCustomerID:     completion.ProviderCustomerID,
		ProviderSubscriptionID: completion.ProviderSubscriptionID,
	})
	if err != nil {
		if errors.Is(err, repository.ErrCheckoutReservationInvalid) ||
			errors.Is(err, repository.ErrCheckoutReservationMissing) {
			return false, ErrInvalidCheckoutReservation
		}

		return false, fmt.Errorf("complete checkout: %w", err)
	}

	return applied, nil
}

func (s *SubscriptionService) ExpireCheckout(
	ctx context.Context,
	event model.ProviderEvent,
	expiration CheckoutExpiration,
) (bool, error) {
	applied, err := s.checkoutReservation.Expire(
		ctx,
		event,
		repository.CheckoutExpiration{
			ReservationID:     expiration.ReservationID,
			UserID:            expiration.UserID,
			SubscriptionID:    expiration.SubscriptionID,
			PlanID:            expiration.PlanID,
			ProviderSessionID: expiration.ProviderSessionID,
		},
	)
	if err != nil {
		if errors.Is(err, repository.ErrCheckoutReservationInvalid) ||
			errors.Is(err, repository.ErrCheckoutReservationMissing) {
			return false, ErrInvalidCheckoutReservation
		}

		return false, fmt.Errorf("expire checkout: %w", err)
	}

	return applied, nil
}

func newFreeSubscription(userID string, now timestamp.Time) *model.Subscription {
	return &model.Subscription{
		ID:        uuid.New().String(),
		UserID:    userID,
		PlanID:    model.SubscriptionPlanFree,
		Status:    model.SubscriptionStatusActive,
		Provider:  model.ProviderNone,
		CreatedAt: now,
		UpdatedAt: now,
	}
}
