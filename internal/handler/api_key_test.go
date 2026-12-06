package handler_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/YashedP/go-boilerplate/internal/api"
	"github.com/YashedP/go-boilerplate/internal/config"
	"github.com/YashedP/go-boilerplate/internal/ctxkeys"
	"github.com/YashedP/go-boilerplate/internal/handler"
	"github.com/YashedP/go-boilerplate/internal/httpcookie"
	"github.com/YashedP/go-boilerplate/internal/identity"
	"github.com/YashedP/go-boilerplate/internal/middleware"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/service"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

//nolint:gosec // Test fixture IDs are not credentials.
const (
	apiKeyIDForHandlerTest = "4b7358f0-2b63-4b2c-9cf4-c108f3db69f5"
	handlerTestHash        = "hash-material"
	handlerTestSessionID   = "session-1"
	handlerTestUserID      = "user-1"
)

func TestAPIKeyManagementRequiresSessionAndRecentAuth(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name              string
		ctx               func() context.Context
		recentErr         error
		wantStatus        int
		wantRecentCalls   int
		wantListByUserID  string
		wantListStatus    string
		wantListLimit     int
		wantListCallCount int
	}{
		{
			name:       "anonymous rejected",
			ctx:        context.Background,
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "api key auth rejected",
			ctx:        func() context.Context { return withAPIKeyAuth(context.Background(), handlerTestUserID) },
			wantStatus: http.StatusUnauthorized,
		},
		{
			name: "stale session rejected",
			ctx: func() context.Context {
				return withSessionAuth(context.Background(), handlerTestSessionID, handlerTestUserID)
			},
			recentErr:       identity.ErrRecentAuthRequired,
			wantStatus:      http.StatusForbidden,
			wantRecentCalls: 1,
		},
		{
			name: "recent session accepted",
			ctx: func() context.Context {
				return withSessionAuth(context.Background(), handlerTestSessionID, handlerTestUserID)
			},
			wantStatus:        http.StatusOK,
			wantRecentCalls:   1,
			wantListByUserID:  handlerTestUserID,
			wantListStatus:    string(model.APIKeyStatusActive),
			wantListLimit:     api.DefaultLimit,
			wantListCallCount: 1,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			apiKeyService := &fakeAPIKeyHandlerService{listKeys: []*model.APIKey{apiKeyFixture()}}
			recentAuth := &fakeRecentAuthService{err: test.recentErr}
			apiKeyHandler := handler.NewAPIKeyHandler(apiKeyService)
			request := httptest.NewRequestWithContext(test.ctx(), http.MethodGet, "/v1/account/api-keys", nil)
			response := httptest.NewRecorder()

			api.Handle(middleware.RequireAPIRecentAuth(recentAuth, httpcookie.NewAuthCookies(&config.Config{}), apiKeyHandler.APIKeys)).ServeHTTP(response, request)

			if response.Code != test.wantStatus {
				t.Fatalf("status = %d, want %d", response.Code, test.wantStatus)
			}

			if recentAuth.calls != test.wantRecentCalls {
				t.Fatalf("RequireRecentAuth calls = %d, want %d", recentAuth.calls, test.wantRecentCalls)
			}

			if apiKeyService.listCalls != test.wantListCallCount {
				t.Fatalf("List calls = %d, want %d", apiKeyService.listCalls, test.wantListCallCount)
			}

			if apiKeyService.listUserID != test.wantListByUserID {
				t.Fatalf("List userID = %q, want %q", apiKeyService.listUserID, test.wantListByUserID)
			}

			if apiKeyService.listStatus != test.wantListStatus {
				t.Fatalf("List status = %q, want %q", apiKeyService.listStatus, test.wantListStatus)
			}

			if apiKeyService.listLimit != test.wantListLimit {
				t.Fatalf("List limit = %d, want %d", apiKeyService.listLimit, test.wantListLimit)
			}
		})
	}
}

func TestAPIKeyManagementMutationsRequireCSRF(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		method  string
		path    string
		body    string
		handler func(*handler.APIKeyHandler) api.HandlerFunc
	}{
		{
			name:    "create",
			method:  http.MethodPost,
			path:    "/v1/account/api-keys",
			body:    `{"name":"Worker","actions":["goals:read"]}`,
			handler: func(h *handler.APIKeyHandler) api.HandlerFunc { return h.APICreate },
		},
		{
			name:    "patch",
			method:  http.MethodPatch,
			path:    "/v1/account/api-keys/" + apiKeyIDForHandlerTest,
			body:    `{"name":"Updated"}`,
			handler: func(h *handler.APIKeyHandler) api.HandlerFunc { return h.APIUpdate },
		},
		{
			name:    "delete",
			method:  http.MethodDelete,
			path:    "/v1/account/api-keys/" + apiKeyIDForHandlerTest,
			handler: func(h *handler.APIKeyHandler) api.HandlerFunc { return h.APIRevoke },
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			apiKeyService := &fakeAPIKeyHandlerService{apiKey: apiKeyFixture()}
			recentAuth := &fakeRecentAuthService{}
			apiKeyHandler := handler.NewAPIKeyHandler(apiKeyService)
			next := api.Handle(middleware.RequireAPIRecentAuth(recentAuth, httpcookie.NewAuthCookies(&config.Config{}), test.handler(apiKeyHandler)))
			handlerWithCSRF := middleware.CSRFProtection(fakeHandlerClientIPResolver{}, httpcookie.NewAuthCookies(&config.Config{}))(next)
			request := httptest.NewRequestWithContext(
				withSessionAuth(context.Background(), handlerTestSessionID, handlerTestUserID),
				test.method,
				test.path,
				strings.NewReader(test.body),
			)
			request.SetPathValue("id", apiKeyIDForHandlerTest)
			setContentTypeForAPIKeyManagementTest(request, test.method)

			response := httptest.NewRecorder()

			handlerWithCSRF.ServeHTTP(response, request)

			if response.Code != http.StatusForbidden {
				t.Fatalf("status = %d, want %d", response.Code, http.StatusForbidden)
			}

			if recentAuth.calls != 0 {
				t.Fatalf("RequireRecentAuth calls = %d, want 0 because CSRF should reject first", recentAuth.calls)
			}

			if apiKeyService.anyMutationCalled() {
				t.Fatalf("mutation reached API key service despite missing CSRF: %#v", apiKeyService)
			}
		})
	}
}

func TestAPIKeyManagementRejectsAPIKeyAuthForAllHandlers(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		method  string
		path    string
		body    string
		handler func(*handler.APIKeyHandler) api.HandlerFunc
	}{
		{name: "list", method: http.MethodGet, path: "/v1/account/api-keys", handler: func(h *handler.APIKeyHandler) api.HandlerFunc { return h.APIKeys }},
		{name: "create", method: http.MethodPost, path: "/v1/account/api-keys", body: `{"name":"Worker","actions":["goals:read"]}`, handler: func(h *handler.APIKeyHandler) api.HandlerFunc { return h.APICreate }},
		{name: "patch", method: http.MethodPatch, path: "/v1/account/api-keys/" + apiKeyIDForHandlerTest, body: `{"name":"Updated"}`, handler: func(h *handler.APIKeyHandler) api.HandlerFunc { return h.APIUpdate }},
		{name: "delete", method: http.MethodDelete, path: "/v1/account/api-keys/" + apiKeyIDForHandlerTest, handler: func(h *handler.APIKeyHandler) api.HandlerFunc { return h.APIRevoke }},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			apiKeyService := &fakeAPIKeyHandlerService{apiKey: apiKeyFixture(), listKeys: []*model.APIKey{apiKeyFixture()}}
			apiKeyHandler := handler.NewAPIKeyHandler(apiKeyService)
			request := httptest.NewRequestWithContext(
				withAPIKeyAuth(context.Background(), handlerTestUserID),
				test.method,
				test.path,
				strings.NewReader(test.body),
			)
			request.SetPathValue("id", apiKeyIDForHandlerTest)
			setContentTypeForAPIKeyManagementTest(request, test.method)

			response := httptest.NewRecorder()

			api.Handle(middleware.RequireAPIRecentAuth(&fakeRecentAuthService{}, httpcookie.NewAuthCookies(&config.Config{}), test.handler(apiKeyHandler))).ServeHTTP(response, request)

			if response.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want %d", response.Code, http.StatusUnauthorized)
			}

			if apiKeyService.anyHandlerCalled() {
				t.Fatalf("API-key-authenticated management request reached handler service: %#v", apiKeyService)
			}
		})
	}
}

func TestAPIKeyHandlerResponsesDoNotLeakSecretsOrHashes(t *testing.T) {
	t.Parallel()

	apiKey := apiKeyFixture()
	apiKey.KeyHash = handlerTestHash
	apiKeyService := &fakeAPIKeyHandlerService{
		apiKey:       apiKey,
		listKeys:     []*model.APIKey{apiKey},
		createSecret: "gbp_ak000000000000000001_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA_5ef53fa9",
	}
	apiKeyHandler := handler.NewAPIKeyHandler(apiKeyService)
	ctx := withUserID(context.Background(), handlerTestUserID)

	createRequest := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/account/api-keys", strings.NewReader(`{"name":"Worker","actions":["goals:read","account:read"]}`))
	createRequest.Header.Set("Content-Type", api.JSONContentType)

	createResponse := httptest.NewRecorder()

	if err := apiKeyHandler.APICreate(createResponse, createRequest); err != nil {
		t.Fatalf("APICreate() error = %v", err)
	}

	createBody := createResponse.Body.String()
	if strings.Count(createBody, `"secret"`) != 1 {
		t.Fatalf("create response secret field count = %d, want 1; body = %s", strings.Count(createBody, `"secret"`), createBody)
	}

	if strings.Contains(createBody, "key_hash") || strings.Contains(createBody, handlerTestHash) {
		t.Fatalf("create response leaked hash material: %s", createBody)
	}

	if apiKeyService.createInput.UserID != handlerTestUserID {
		t.Fatalf("create input user ID = %q, want authenticated user", apiKeyService.createInput.UserID)
	}

	listRequest := httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/account/api-keys", nil)
	listResponse := httptest.NewRecorder()

	if err := apiKeyHandler.APIKeys(listResponse, listRequest); err != nil {
		t.Fatalf("APIKeys() error = %v", err)
	}

	assertNoSecretOrHash(t, "list", listResponse.Body.String())

	patchRequest := apiKeyPatchRequest(ctx, `{"name":"Updated"}`)
	patchResponse := httptest.NewRecorder()

	if err := apiKeyHandler.APIUpdate(patchResponse, patchRequest); err != nil {
		t.Fatalf("APIUpdate() error = %v", err)
	}

	assertNoSecretOrHash(t, "patch", patchResponse.Body.String())

	deleteRequest := httptest.NewRequestWithContext(ctx, http.MethodDelete, "/v1/account/api-keys/"+apiKeyIDForHandlerTest, nil)
	deleteRequest.SetPathValue("id", apiKeyIDForHandlerTest)

	deleteResponse := httptest.NewRecorder()

	if err := apiKeyHandler.APIRevoke(deleteResponse, deleteRequest); err != nil {
		t.Fatalf("APIRevoke() error = %v", err)
	}

	if deleteResponse.Code != http.StatusNoContent || deleteResponse.Body.Len() != 0 {
		t.Fatalf("delete response status/body = %d/%q, want 204 with empty body", deleteResponse.Code, deleteResponse.Body.String())
	}

	if apiKeyService.listUserID != handlerTestUserID || apiKeyService.updateInput.UserID != handlerTestUserID || apiKeyService.revokeUserID != handlerTestUserID {
		t.Fatalf("handler did not use authenticated user ID: list=%q update=%q revoke=%q", apiKeyService.listUserID, apiKeyService.updateInput.UserID, apiKeyService.revokeUserID)
	}
}

func TestAPIKeyHandlerListPaginationAndStatusFilters(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name             string
		path             string
		listPage         *service.APIKeyListPage
		listErr          error
		wantStatusCode   int
		wantStatus       string
		wantAvailability string
		wantSearch       string
		wantSort         string
		wantDirection    string
		wantCursor       string
		wantLimit        int
		wantItems        int
		wantTotal        int
		wantPageStart    int
		wantNextCursor   string
		wantPrevious     string
		wantListCalls    int
	}{
		{
			name: "defaults to active first page",
			path: "/v1/account/api-keys",
			listPage: &service.APIKeyListPage{
				Items:      []*model.APIKey{apiKeyFixture()},
				Limit:      api.DefaultLimit,
				TotalCount: 1,
			},
			wantStatusCode:   http.StatusOK,
			wantStatus:       string(model.APIKeyStatusActive),
			wantAvailability: service.APIKeyListStatusAll,
			wantSort:         "created_at",
			wantDirection:    "desc",
			wantLimit:        api.DefaultLimit,
			wantItems:        1,
			wantTotal:        1,
			wantListCalls:    1,
		},
		{
			name: "availability search sort and cursor",
			path: "/v1/account/api-keys?availability=expired&search=%20Worker%20&sort=name&direction=asc&limit=2&cursor=opaque",
			listPage: &service.APIKeyListPage{
				Items:          []*model.APIKey{apiKeyFixture(), apiKeyFixture()},
				Limit:          2,
				TotalCount:     8,
				PageStart:      2,
				NextCursor:     "next",
				PreviousCursor: "previous",
			},
			wantStatusCode:   http.StatusOK,
			wantStatus:       service.APIKeyListStatusAll,
			wantAvailability: string(model.APIKeyAvailabilityExpired),
			wantSearch:       "Worker",
			wantSort:         "name",
			wantDirection:    "asc",
			wantCursor:       "opaque",
			wantLimit:        2,
			wantItems:        2,
			wantTotal:        8,
			wantPageStart:    2,
			wantNextCursor:   "next",
			wantPrevious:     "previous",
			wantListCalls:    1,
		},
		{
			name:             "revoked stored status",
			path:             "/v1/account/api-keys?status=revoked",
			listPage:         &service.APIKeyListPage{Items: []*model.APIKey{apiKeyFixture()}, Limit: api.DefaultLimit, TotalCount: 1},
			wantStatusCode:   http.StatusOK,
			wantStatus:       string(model.APIKeyStatusRevoked),
			wantAvailability: service.APIKeyListStatusAll,
			wantSort:         "created_at",
			wantDirection:    "desc",
			wantLimit:        api.DefaultLimit,
			wantItems:        1,
			wantTotal:        1,
			wantListCalls:    1,
		},
		{
			name:           "invalid status",
			path:           "/v1/account/api-keys?status=suspended",
			wantStatusCode: http.StatusUnprocessableEntity,
		},
		{
			name:           "invalid limit",
			path:           "/v1/account/api-keys?limit=0",
			wantStatusCode: http.StatusUnprocessableEntity,
		},
		{
			name:           "invalid availability",
			path:           "/v1/account/api-keys?availability=unknown",
			wantStatusCode: http.StatusUnprocessableEntity,
		},
		{
			name:           "search too long",
			path:           "/v1/account/api-keys?search=" + strings.Repeat("a", 121),
			wantStatusCode: http.StatusUnprocessableEntity,
		},
		{
			name:           "filter-mismatched cursor",
			path:           "/v1/account/api-keys?cursor=opaque",
			listErr:        service.ErrInvalidAPIKeyCursor,
			wantStatusCode: http.StatusUnprocessableEntity,
			wantListCalls:  2,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			apiKeyService := &fakeAPIKeyHandlerService{listPage: test.listPage, listErr: test.listErr}
			apiKeyHandler := handler.NewAPIKeyHandler(apiKeyService)
			request := httptest.NewRequestWithContext(withUserID(context.Background(), handlerTestUserID), http.MethodGet, test.path, nil)
			response := httptest.NewRecorder()

			err := apiKeyHandler.APIKeys(response, request)
			if err != nil {
				api.Handle(apiKeyHandler.APIKeys).ServeHTTP(response, request)
			}

			if response.Code != test.wantStatusCode {
				t.Fatalf("status = %d, want %d; body = %s", response.Code, test.wantStatusCode, response.Body.String())
			}

			if apiKeyService.listCalls != test.wantListCalls {
				t.Fatalf("List calls = %d, want %d", apiKeyService.listCalls, test.wantListCalls)
			}

			if test.wantStatusCode != http.StatusOK {
				return
			}

			if apiKeyService.listStatus != test.wantStatus ||
				apiKeyService.listAvailability != test.wantAvailability ||
				apiKeyService.listSearch != test.wantSearch ||
				apiKeyService.listSort != test.wantSort ||
				apiKeyService.listDirection != test.wantDirection ||
				apiKeyService.listCursor != test.wantCursor ||
				apiKeyService.listLimit != test.wantLimit {
				t.Fatalf("List input = %#v, want status=%q availability=%q search=%q sort=%q direction=%q cursor=%q limit=%d",
					apiKeyService,
					test.wantStatus,
					test.wantAvailability,
					test.wantSearch,
					test.wantSort,
					test.wantDirection,
					test.wantCursor,
					test.wantLimit,
				)
			}

			var body model.APIKeyListResponse
			if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode response: %v", err)
			}

			if len(body.Items) != test.wantItems ||
				body.Limit != test.wantLimit ||
				body.TotalCount != test.wantTotal ||
				body.PageStart != test.wantPageStart ||
				body.NextCursor != test.wantNextCursor ||
				body.PreviousCursor != test.wantPrevious {
				t.Fatalf("response = %#v, want items=%d limit=%d total=%d page_start=%d next=%q previous=%q",
					body,
					test.wantItems,
					test.wantLimit,
					test.wantTotal,
					test.wantPageStart,
					test.wantNextCursor,
					test.wantPrevious,
				)
			}
		})
	}
}

func TestAPIKeyHandlerPatchAllowedFields(t *testing.T) {
	t.Parallel()

	notBefore := "2027-01-02T03:04:05Z"
	expiresAt := "2027-02-03T04:05:06Z"
	apiKeyService := &fakeAPIKeyHandlerService{apiKey: apiKeyFixture()}
	apiKeyHandler := handler.NewAPIKeyHandler(apiKeyService)
	request := apiKeyPatchRequest(
		withUserID(context.Background(), handlerTestUserID),
		`{"name":"Updated","not_before":"`+notBefore+`","expires_at":"`+expiresAt+`","ip_allowlist":["203.0.113.0/24"]}`,
	)
	response := httptest.NewRecorder()

	if err := apiKeyHandler.APIUpdate(response, request); err != nil {
		t.Fatalf("APIUpdate() error = %v", err)
	}

	if apiKeyService.updateInput.Name != "Updated" {
		t.Fatalf("update name = %q, want Updated", apiKeyService.updateInput.Name)
	}

	if apiKeyService.updateInput.NotBefore == nil || apiKeyService.updateInput.NotBefore.Format(time.RFC3339) != notBefore {
		t.Fatalf("update not_before = %v, want %s", apiKeyService.updateInput.NotBefore, notBefore)
	}

	if apiKeyService.updateInput.ExpiresAt == nil || apiKeyService.updateInput.ExpiresAt.Format(time.RFC3339) != expiresAt {
		t.Fatalf("update expires_at = %v, want %s", apiKeyService.updateInput.ExpiresAt, expiresAt)
	}

	if got := strings.Join(apiKeyService.updateInput.IPAllowlist, ","); got != "203.0.113.0/24" {
		t.Fatalf("update ip_allowlist = %q, want 203.0.113.0/24", got)
	}
}

func TestAPIKeyHandlerPatchRejectsRevokedKey(t *testing.T) {
	t.Parallel()

	revokedKey := apiKeyFixture()
	revokedKey.Status = model.APIKeyStatusRevoked
	apiKeyService := &fakeAPIKeyHandlerService{apiKey: revokedKey}
	apiKeyHandler := handler.NewAPIKeyHandler(apiKeyService)
	request := apiKeyPatchRequest(withUserID(context.Background(), handlerTestUserID), `{"name":"Updated"}`)
	response := httptest.NewRecorder()

	err := apiKeyHandler.APIUpdate(response, request)
	if err == nil {
		t.Fatal("APIUpdate() error = nil, want revoked key conflict")
	}

	var problem *api.ProblemError
	if !errors.As(err, &problem) {
		t.Fatalf("APIUpdate() error = %T, want *api.ProblemError", err)
	}

	if got := problem.Problem().Status; got != http.StatusConflict {
		t.Fatalf("APIUpdate() status = %d, want %d", got, http.StatusConflict)
	}

	if got := problem.Problem().Code; got != "api_key_revoked" {
		t.Fatalf("APIUpdate() code = %q, want api_key_revoked", got)
	}

	if apiKeyService.updateCalls != 0 {
		t.Fatalf("Update calls = %d, want 0 for revoked key", apiKeyService.updateCalls)
	}
}

func TestAPIKeyHandlerRevokeIsIdempotent(t *testing.T) {
	t.Parallel()

	apiKeyService := &fakeAPIKeyHandlerService{apiKey: apiKeyFixture()}
	apiKeyHandler := handler.NewAPIKeyHandler(apiKeyService)

	for range 2 {
		request := httptest.NewRequestWithContext(
			withUserID(context.Background(), handlerTestUserID),
			http.MethodDelete,
			"/v1/account/api-keys/"+apiKeyIDForHandlerTest,
			nil,
		)
		request.SetPathValue("id", apiKeyIDForHandlerTest)

		response := httptest.NewRecorder()

		if err := apiKeyHandler.APIRevoke(response, request); err != nil {
			t.Fatalf("APIRevoke() error = %v", err)
		}

		if response.Code != http.StatusNoContent {
			t.Fatalf("APIRevoke() status = %d, want %d", response.Code, http.StatusNoContent)
		}
	}

	if apiKeyService.revokeCalls != 2 {
		t.Fatalf("Revoke calls = %d, want 2", apiKeyService.revokeCalls)
	}

	if apiKeyService.revokeUserID != handlerTestUserID || apiKeyService.revokeID != apiKeyIDForHandlerTest {
		t.Fatalf("revoke ownership = user %q id %q", apiKeyService.revokeUserID, apiKeyService.revokeID)
	}
}

func TestAPIKeyHandlerPatchRejectsImmutableAndServerManagedFields(t *testing.T) {
	t.Parallel()

	rejectedFields := []string{
		"actions",
		"key_id",
		"key_prefix",
		"key_hash",
		"hash_version",
		"status",
		"last_used_at",
		"last_used_ip",
		"last_used_user_agent",
		"created_at",
		"updated_at",
		"revoked_at",
		"revoked_reason",
	}

	for _, field := range rejectedFields {
		t.Run(field, func(t *testing.T) {
			t.Parallel()

			apiKeyService := &fakeAPIKeyHandlerService{apiKey: apiKeyFixture()}
			apiKeyHandler := handler.NewAPIKeyHandler(apiKeyService)
			request := apiKeyPatchRequest(withUserID(context.Background(), handlerTestUserID), `{"`+field+`":"blocked"}`)
			response := httptest.NewRecorder()

			err := apiKeyHandler.APIUpdate(response, request)
			if err == nil {
				t.Fatal("APIUpdate() error = nil, want bad request")
			}

			var problem *api.ProblemError
			if !errors.As(err, &problem) {
				t.Fatalf("APIUpdate() error = %T, want *api.ProblemError", err)
			}

			if got := problem.Problem().Status; got != http.StatusBadRequest {
				t.Fatalf("APIUpdate() status = %d, want %d", got, http.StatusBadRequest)
			}

			if apiKeyService.updateCalls != 0 {
				t.Fatalf("Update calls = %d, want 0 for rejected field", apiKeyService.updateCalls)
			}
		})
	}
}

func TestAPIKeyHandlerPatchPreservesOmittedNameAndRejectsEmptyFinalName(t *testing.T) {
	t.Parallel()

	t.Run("omitted name preserves current", func(t *testing.T) {
		t.Parallel()

		apiKeyService := &fakeAPIKeyHandlerService{apiKey: apiKeyFixture()}
		apiKeyHandler := handler.NewAPIKeyHandler(apiKeyService)
		request := apiKeyPatchRequest(withUserID(context.Background(), handlerTestUserID), `{"ip_allowlist":[]}`)
		response := httptest.NewRecorder()

		if err := apiKeyHandler.APIUpdate(response, request); err != nil {
			t.Fatalf("APIUpdate() error = %v", err)
		}

		if apiKeyService.updateInput.Name != "Worker" {
			t.Fatalf("update name = %q, want existing name", apiKeyService.updateInput.Name)
		}
	})

	t.Run("empty final name rejected", func(t *testing.T) {
		t.Parallel()

		apiKeyService := &fakeAPIKeyHandlerService{
			apiKey:    apiKeyFixture(),
			updateErr: service.ErrAPIKeyNameRequired,
		}
		apiKeyHandler := handler.NewAPIKeyHandler(apiKeyService)
		request := apiKeyPatchRequest(withUserID(context.Background(), handlerTestUserID), `{"name":""}`)
		response := httptest.NewRecorder()

		err := apiKeyHandler.APIUpdate(response, request)
		if err == nil {
			t.Fatal("APIUpdate() error = nil, want validation error")
		}

		var problem *api.ProblemError
		if !errors.As(err, &problem) {
			t.Fatalf("APIUpdate() error = %T, want *api.ProblemError", err)
		}

		if got := problem.Problem().Status; got != http.StatusUnprocessableEntity {
			t.Fatalf("APIUpdate() status = %d, want %d", got, http.StatusUnprocessableEntity)
		}
	})
}

type fakeAPIKeyHandlerService struct {
	apiKey       *model.APIKey
	listKeys     []*model.APIKey
	listPage     *service.APIKeyListPage
	listErr      error
	createSecret string
	createErr    error
	updateErr    error
	revokeErr    error

	createInput      service.APIKeyCreateInput
	updateInput      service.APIKeyUpdateInput
	listUserID       string
	listStatus       string
	listAvailability string
	listSearch       string
	listSort         string
	listDirection    string
	listCursor       string
	listLimit        int
	revokeUserID     string
	revokeID         string

	createCalls int
	listCalls   int
	byIDCalls   int
	updateCalls int
	revokeCalls int
}

func (s *fakeAPIKeyHandlerService) Create(_ context.Context, input service.APIKeyCreateInput) (*service.APIKeyCreateResult, error) {
	s.createCalls++
	s.createInput = input

	if s.createErr != nil {
		return nil, s.createErr
	}

	key := s.apiKey
	if key == nil {
		key = apiKeyFixture()
	}

	secret := s.createSecret
	if secret == "" {
		secret = "secret"
	}

	return &service.APIKeyCreateResult{APIKey: key, Secret: secret}, nil
}

func (s *fakeAPIKeyHandlerService) List(_ context.Context, userID string, input service.APIKeyListInput) (*service.APIKeyListPage, error) {
	s.listCalls++
	s.listUserID = userID
	s.listStatus = input.Status
	s.listAvailability = input.Availability
	s.listSearch = input.Search
	s.listSort = input.Sort
	s.listDirection = input.Direction
	s.listCursor = input.Cursor
	s.listLimit = input.Limit

	if s.listErr != nil {
		return nil, s.listErr
	}

	if s.listPage != nil {
		return s.listPage, nil
	}

	return &service.APIKeyListPage{
		Items:      s.listKeys,
		Limit:      input.Limit,
		TotalCount: len(s.listKeys),
	}, nil
}

func (s *fakeAPIKeyHandlerService) ByID(_ context.Context, userID, id string) (*model.APIKey, error) {
	s.byIDCalls++
	s.listUserID = userID

	key := s.apiKey
	if key == nil {
		key = apiKeyFixture()
	}

	if key.ID != id {
		return nil, service.ErrAPIKeyInvalid
	}

	keyCopy := *key

	return &keyCopy, nil
}

func (s *fakeAPIKeyHandlerService) Update(_ context.Context, input service.APIKeyUpdateInput) (*model.APIKey, error) {
	s.updateCalls++
	s.updateInput = input

	if s.updateErr != nil {
		return nil, s.updateErr
	}

	key := s.apiKey
	if key == nil {
		key = apiKeyFixture()
	}

	keyCopy := *key
	keyCopy.Name = input.Name
	keyCopy.NotBefore = input.NotBefore
	keyCopy.ExpiresAt = input.ExpiresAt
	keyCopy.IPAllowlist = model.APIKeyIPAllowlist(input.IPAllowlist)

	return &keyCopy, nil
}

func (s *fakeAPIKeyHandlerService) Revoke(_ context.Context, userID, id, _ string) error {
	s.revokeCalls++
	s.revokeUserID = userID
	s.revokeID = id

	return s.revokeErr
}

func (s *fakeAPIKeyHandlerService) anyMutationCalled() bool {
	return s.createCalls > 0 || s.updateCalls > 0 || s.revokeCalls > 0
}

func (s *fakeAPIKeyHandlerService) anyHandlerCalled() bool {
	return s.createCalls > 0 || s.listCalls > 0 || s.byIDCalls > 0 || s.updateCalls > 0 || s.revokeCalls > 0
}

type fakeRecentAuthService struct {
	err   error
	calls int
}

func (s *fakeRecentAuthService) RequireRecentAuth(context.Context, string, string) error {
	s.calls++

	return s.err
}

type fakeHandlerClientIPResolver struct{}

func (fakeHandlerClientIPResolver) Resolve(*http.Request) string {
	return "127.0.0.1"
}

func apiKeyFixture() *model.APIKey {
	now := time.Date(2026, 7, 4, 12, 0, 0, 0, time.UTC)
	createdAt := timestamp.From(now)

	return &model.APIKey{
		ID:                apiKeyIDForHandlerTest,
		KeyID:             "ak000000000000000001",
		UserID:            handlerTestUserID,
		Name:              "Worker",
		KeyPrefix:         "gbp_ak000000000000000001",
		KeyHash:           handlerTestHash,
		HashVersion:       model.APIKeyHashVersionHMACSHA256,
		Actions:           model.APIKeyActions{model.APIActionGoalsRead},
		Status:            model.APIKeyStatusActive,
		LastUsedIP:        "127.0.0.1",
		LastUsedUserAgent: "agent",
		CreatedAt:         createdAt,
		UpdatedAt:         createdAt,
	}
}

func withUserID(ctx context.Context, userID string) context.Context {
	return ctxkeys.Set(ctx, ctxkeys.Principal, model.Principal{Subject: userID})
}

func withSessionAuth(ctx context.Context, sessionID, userID string) context.Context {
	ctx = withUserID(ctx, userID)
	principal := ctxkeys.Get(ctx, ctxkeys.Principal)
	principal.Kind = model.CredentialKindSession
	principal.SessionID = sessionID

	return ctxkeys.Set(ctx, ctxkeys.Principal, principal)
}

func withAPIKeyAuth(ctx context.Context, userID string) context.Context {
	ctx = withUserID(ctx, userID)
	principal := ctxkeys.Get(ctx, ctxkeys.Principal)
	principal.Kind = model.CredentialKindAPIKey
	principal.CredentialID = apiKeyIDForHandlerTest
	principal.Scopes = model.APIKeyActions{model.APIActionGoalsRead}

	return ctxkeys.Set(ctx, ctxkeys.Principal, principal)
}

func apiKeyPatchRequest(ctx context.Context, body string) *http.Request {
	request := httptest.NewRequestWithContext(ctx, http.MethodPatch, "/v1/account/api-keys/"+apiKeyIDForHandlerTest, strings.NewReader(body))
	request.Header.Set("Content-Type", api.MergePatchContentType)
	request.SetPathValue("id", apiKeyIDForHandlerTest)

	return request
}

func setContentTypeForAPIKeyManagementTest(request *http.Request, method string) {
	switch method {
	case http.MethodPost:
		request.Header.Set("Content-Type", api.JSONContentType)
	case http.MethodPatch:
		request.Header.Set("Content-Type", api.MergePatchContentType)
	}
}

func assertNoSecretOrHash(t *testing.T, label, body string) {
	t.Helper()

	if strings.Contains(body, "secret") || strings.Contains(body, "key_hash") || strings.Contains(body, handlerTestHash) {
		t.Fatalf("%s response leaked secret or hash material: %s", label, body)
	}
}
