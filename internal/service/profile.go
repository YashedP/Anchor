package service

import (
	"context"
	"fmt"

	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/repository"
)

type ProfileService struct {
	profileRepo repository.ProfileRepository
}

func NewProfileService(profileRepo repository.ProfileRepository) *ProfileService {
	return &ProfileService{
		profileRepo: profileRepo,
	}
}

func (s *ProfileService) ByUserID(ctx context.Context, userID string) (*model.Profile, error) {
	profile, err := s.profileRepo.ByUserID(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("get profile by user id: %w", err)
	}

	return profile, nil
}

func (s *ProfileService) Create(ctx context.Context, profile *model.Profile) error {
	if err := s.profileRepo.Create(ctx, profile); err != nil {
		return fmt.Errorf("create profile: %w", err)
	}

	return nil
}

func (s *ProfileService) UpdateName(ctx context.Context, userID, name string) (*model.Profile, error) {
	profile, err := s.profileRepo.UpdateName(ctx, userID, name)
	if err != nil {
		return nil, fmt.Errorf("update profile name: %w", err)
	}

	return profile, nil
}
