//nolint:testpackage // This file tests private Google OAuth helpers without exporting them.
package handler

import (
	"context"
	"errors"
	"testing"

	"golang.org/x/oauth2"
	"google.golang.org/api/idtoken"

	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/service"
)

func TestFetchGoogleIdentityRejectsMissingIDToken(t *testing.T) {
	t.Parallel()

	handler := &authHandler{
		googleOAuthConfig: &oauth2.Config{ClientID: "google-client-id"},
	}

	_, err := handler.fetchGoogleIdentity(context.Background(), &oauth2.Token{}, nil, "nonce")
	if !errors.Is(err, ErrProviderIdentityUnavailable) {
		t.Fatalf("fetchGoogleIdentity() error = %v, want ErrProviderIdentityUnavailable", err)
	}
}

func TestGoogleIdentityFromIDTokenPayload(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		payload *idtoken.Payload
		want    service.OAuthIdentityInput
		wantErr bool
	}{
		{
			name: "verified email",
			payload: &idtoken.Payload{
				Subject: "subject",
				Claims: map[string]any{
					"email":          "User@Gmail.COM",
					"email_verified": true,
				},
			},
			want: service.OAuthIdentityInput{
				Provider:              model.OAuthProviderGoogle,
				ProviderSubject:       "subject",
				ProviderEmail:         "user@gmail.com",
				ProviderEmailVerified: true,
			},
		},
		{
			name: "unverified email returns subject only for service policy",
			payload: &idtoken.Payload{
				Subject: "subject",
				Claims: map[string]any{
					"email":          "user@gmail.com",
					"email_verified": false,
				},
			},
			want: service.OAuthIdentityInput{
				Provider:        model.OAuthProviderGoogle,
				ProviderSubject: "subject",
			},
		},
		{
			name: "missing subject",
			payload: &idtoken.Payload{
				Claims: map[string]any{
					"email":          "user@gmail.com",
					"email_verified": true,
				},
			},
			wantErr: true,
		},
		{
			name: "invalid email",
			payload: &idtoken.Payload{
				Subject: "subject",
				Claims: map[string]any{
					"email":          "not an email",
					"email_verified": true,
				},
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := googleIdentityFromIDTokenPayload(tt.payload)
			if tt.wantErr {
				if err == nil {
					t.Fatal("googleIdentityFromIDTokenPayload() error = nil, want error")
				}

				return
			}

			if err != nil {
				t.Fatalf("googleIdentityFromIDTokenPayload() error = %v", err)
			}

			if got != tt.want {
				t.Fatalf("googleIdentityFromIDTokenPayload() = %#v, want %#v", got, tt.want)
			}
		})
	}
}
