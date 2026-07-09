package authredirect

import (
	"net/url"

	"github.com/YashedP/go-boilerplate/internal/config"
)

const (
	authCompletePath       = "/auth/complete"
	recentAuthCompletePath = "/auth/recent/complete"

	authCompleteQuery       = "auth"
	authErrorQuery          = "auth_error"
	recentAuthCompleteQuery = "recent_auth"
	recentAuthErrorQuery    = "recent_auth_error"
)

type AuthResult string

const (
	ResultMagicLinkApproved AuthResult = "magic_link_approved"
	ResultMagicLink         AuthResult = "magic_link"
	ResultOAuth             AuthResult = "oauth"
	ResultOAuthConnect      AuthResult = "oauth_connect"
	ResultEmailChange       AuthResult = "email_change"
)

type ErrorCode string

const (
	ErrorInvalidMagicLink           ErrorCode = "invalid_magic_link"
	ErrorInvalidResetToken          ErrorCode = "invalid_reset_token"
	ErrorInvalidEmailChange         ErrorCode = "invalid_email_change"
	ErrorEmailChangeSessionRequired ErrorCode = "email_change_session_required"
	ErrorSessionFailed              ErrorCode = "session_failed"
	ErrorEmailNotVerified           ErrorCode = "email_not_verified"
	ErrorOAuthStartFailed           ErrorCode = "oauth_start_failed"
	ErrorOAuthStateInvalid          ErrorCode = "oauth_state_invalid"
	ErrorOAuthExchangeFailed        ErrorCode = "oauth_exchange_failed"
	ErrorOAuthIdentityUnavailable   ErrorCode = "oauth_identity_unavailable"
	ErrorOAuthIdentityNotLinked     ErrorCode = "oauth_identity_not_linked"
	ErrorOAuthIdentityAlreadyLinked ErrorCode = "oauth_identity_already_linked"
	ErrorOAuthProviderConnected     ErrorCode = "oauth_provider_already_connected"
	ErrorRecentAuthRequired         ErrorCode = "recent_auth_required"
	ErrorOAuthSessionFailed         ErrorCode = "oauth_session_failed"
	ErrorOAuthFailed                ErrorCode = "oauth_failed"
)

func Success(cfg *config.Config, value AuthResult) string {
	return withQuery(cfg.FrontendURLFor(authCompletePath), authCompleteQuery, value)
}

func Error(cfg *config.Config, code ErrorCode) string {
	return withQuery(cfg.FrontendURLFor(authCompletePath), authErrorQuery, code)
}

func RecentSuccess(cfg *config.Config, value AuthResult) string {
	return withQuery(cfg.FrontendURLFor(recentAuthCompletePath), recentAuthCompleteQuery, value)
}

func RecentError(cfg *config.Config, code ErrorCode) string {
	return withQuery(cfg.FrontendURLFor(recentAuthCompletePath), recentAuthErrorQuery, code)
}

func withQuery[T ~string](path, key string, value T) string {
	values := url.Values{}
	values.Set(key, string(value))

	return path + "?" + values.Encode()
}
