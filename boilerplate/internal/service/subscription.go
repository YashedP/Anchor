package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/repository"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

type SubscriptionService struct {
	repo repository.SubscriptionRepository
}

var _ subscriptionReader = (*SubscriptionService)(nil)

func NewSubscriptionService(repo repository.SubscriptionRepository) *SubscriptionService {
	return &SubscriptionService{repo: repo}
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

func (s *SubscriptionService) UpdateSubscription(ctx context.Context, sub *model.Subscription) error {
	sub.UpdatedAt = timestamp.Now()

	err := s.repo.Update(ctx, sub)
	if err != nil {
		return fmt.Errorf("failed to update subscription: %w", err)
	}

	return nil
}

// DowngradeToFree resets a subscription to the built-in free plan.
func (s *SubscriptionService) DowngradeToFree(ctx context.Context, sub *model.Subscription) error {
	//nolint:godox // Preserve the follow-up question until this downgrade path is revisited.
	// TODO: Do we truly remove this? Codex wanted to
	sub.PlanID = model.SubscriptionPlanFree
	sub.Status = model.SubscriptionStatusActive
	sub.Provider = model.ProviderNone
	sub.ProviderCustomerID = nil
	sub.ProviderSubscriptionID = nil
	sub.CurrentPeriodEnd = nil
	sub.CancelAtPeriodEnd = false
	sub.Amount = nil
	sub.Currency = ""
	sub.Interval = nil

	return s.UpdateSubscription(ctx, sub)
}

func (s *SubscriptionService) ReconcileProviderIdentifiers(
	ctx context.Context,
	event model.ProviderEvent,
	subscriptionID, providerCustomerID, providerSubscriptionID string,
) (bool, error) {
	applied, err := s.repo.ReconcileProviderIdentifiers(
		ctx,
		event,
		subscriptionID,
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
