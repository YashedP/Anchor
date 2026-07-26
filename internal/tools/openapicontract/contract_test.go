//nolint:testpackage,wsl_v5 // Contract tests intentionally exercise unexported parser and verifier helpers.
package openapicontract

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const schemaTypeObject = "object"

func TestNormalizeRewritesSwagGaps(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	jsonPath := filepath.Join(root, "swagger.json")
	yamlPath := filepath.Join(root, "swagger.yaml")
	handlerDir := filepath.Join(root, "handler")
	writeHandlerFixture(t, handlerDir)
	writeRawJSON(t, jsonPath, normalizeInputSpec())

	if err := Normalize(jsonPath, yamlPath, handlerDir); err != nil {
		t.Fatalf("Normalize() error = %v", err)
	}

	spec := readTestJSONSpec(t, jsonPath)
	profile := operation(t, spec, operationKey{Method: "PATCH", Path: "/v1/automations/{automation_id}"})
	profileContent := requestContent(t, profile)
	if len(profileContent) != 1 {
		t.Fatalf("profile patch content length = %d, want 1", len(profileContent))
	}
	profileMedia, ok := object(profileContent["application/merge-patch+json"])
	if !ok {
		t.Fatalf("profile patch missing application/merge-patch+json: %#v", profileContent)
	}
	profileSchema, _ := object(profileMedia["schema"])
	if got, want := profileSchema["$ref"], "#/components/schemas/handler.ProfilePatchRequest"; got != want {
		t.Fatalf("profile patch schema = %v, want %v", got, want)
	}

	upload := operation(t, spec, operationKey{Method: "POST", Path: "/v1/rule-import"})
	uploadMedia, ok := object(requestContent(t, upload)["multipart/form-data"])
	if !ok {
		t.Fatalf("file upload missing multipart/form-data")
	}
	uploadSchema, _ := object(uploadMedia["schema"])
	uploadProps, _ := object(uploadSchema["properties"])
	attachmentField, _ := object(uploadProps["attachment"])
	if uploadSchema["type"] != schemaTypeObject || attachmentField["type"] != "string" || attachmentField["format"] != "binary" {
		t.Fatalf("file upload schema was not normalized: %#v", uploadSchema)
	}
	required, ok := uploadSchema["required"].([]any)
	if !ok || len(required) != 1 || required[0] != "attachment" {
		t.Fatalf("file upload required = %#v, want [attachment]", uploadSchema["required"])
	}

	schemes := securitySchemes(t, spec)
	assertSchemeField(t, schemes, sessionCookieScheme, "type", "apiKey")
	assertSchemeField(t, schemes, sessionCookieScheme, "in", "cookie")
	assertSchemeField(t, schemes, sessionCookieScheme, "name", "session_id")
	assertSchemeField(t, schemes, csrfTokenScheme, "type", "apiKey")
	assertSchemeField(t, schemes, csrfTokenScheme, "in", "header")
	assertSchemeField(t, schemes, csrfTokenScheme, "name", "X-CSRF-Token")
	assertSchemeField(t, schemes, bearerAPIKeyScheme, "type", "http")
	assertSchemeField(t, schemes, bearerAPIKeyScheme, "scheme", "bearer")
	assertSchemeField(t, schemes, bearerAPIKeyScheme, "bearerFormat", "opaque")

	security, ok := profile["security"].([]any)
	if !ok || len(security) != 1 {
		t.Fatalf("profile security = %#v, want one requirement", profile["security"])
	}
	requirement, ok := object(security[0])
	if !ok {
		t.Fatalf("profile security requirement is invalid: %#v", security[0])
	}
	for _, name := range []string{sessionCookieScheme, csrfTokenScheme, bearerAPIKeyScheme} {
		if _, ok := requirement[name]; !ok {
			t.Fatalf("profile security missing %s after normalization: %#v", name, requirement)
		}
	}
}

func TestNormalizeEmptyObjectRequestBodyOneOfs(t *testing.T) {
	t.Parallel()

	schemaRef := "#/components/schemas/handler.EmailCodeRequest"
	spec := map[string]any{
		"paths": map[string]any{
			"/verify": map[string]any{
				"post": map[string]any{
					"requestBody": map[string]any{
						"content": map[string]any{
							"application/json": map[string]any{
								"schema": map[string]any{"oneOf": []any{
									map[string]any{"type": "object"},
									map[string]any{"$ref": schemaRef, "description": "Email code"},
								}},
							},
						},
					},
				},
			},
		},
	}
	if err := normalizeEmptyObjectRequestBodyOneOfs(spec); err != nil {
		t.Fatalf("normalizeEmptyObjectRequestBodyOneOfs() error = %v", err)
	}
	media, _ := object(requestContent(t, operation(t, spec, operationKey{Method: "POST", Path: "/verify"}))["application/json"])
	schema, _ := object(media["schema"])
	if schema["$ref"] != schemaRef || isEmptyObjectRefOneOf(schema) {
		t.Fatalf("normalized schema = %#v, want direct reference", schema)
	}
}

func TestNormalizeReportsContractErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		spec    map[string]any
		handler func(t *testing.T, dir string)
		want    string
	}{
		{
			name:    "missing components",
			spec:    normalizeInputSpecWithoutComponents(),
			handler: writeEmptyHandlerDir,
			want:    "OpenAPI components are missing",
		},
		{
			name:    "missing merge patch schema",
			spec:    normalizeInputSpecWithoutPatchSchema(),
			handler: writeHandlerFixture,
			want:    `missing schema "handler.ProfilePatchRequest"`,
		},
		{
			name:    "missing merge patch operation",
			spec:    specWithoutPath(normalizeInputSpec(), "/v1/automations/{automation_id}"),
			handler: writeHandlerFixture,
			want:    "missing path /v1/automations/{automation_id}",
		},
		{
			name:    "invalid security requirements",
			spec:    normalizeSpecWithInvalidSecurity(),
			handler: writeEmptyHandlerDir,
			want:    "has invalid security requirements",
		},
		{
			name:    "obsolete merge patch normalization",
			spec:    verifiedSessionSpec(),
			handler: writeHandlerFixture,
			want:    "no longer needs merge-patch normalization",
		},
		{
			name:    "obsolete multipart normalization",
			spec:    normalizeInputSpecWithNormalizedMultipart(),
			handler: writeHandlerFixture,
			want:    "POST /v1/rule-import no longer needs multipart normalization",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			root := t.TempDir()
			jsonPath := filepath.Join(root, "swagger.json")
			yamlPath := filepath.Join(root, "swagger.yaml")
			handlerDir := filepath.Join(root, "handler")
			tt.handler(t, handlerDir)
			writeRawJSON(t, jsonPath, tt.spec)

			err := Normalize(jsonPath, yamlPath, handlerDir)
			if err == nil {
				t.Fatal("Normalize() error = nil, want error")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Normalize() error = %q, want substring %q", err.Error(), tt.want)
			}
		})
	}
}

func TestGenerateAPIDocsKeepsOnlyBearerOperations(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	sessionJSON := filepath.Join(root, "session.json")
	sessionYAML := filepath.Join(root, "session.yaml")
	apiJSON := filepath.Join(root, "api.json")
	apiYAML := filepath.Join(root, "api.yaml")
	writeSpecFiles(t, verifiedSessionSpec(), sessionJSON, sessionYAML)

	if err := GenerateAPIDocs(sessionJSON, sessionYAML, apiJSON, apiYAML); err != nil {
		t.Fatalf("GenerateAPIDocs() error = %v", err)
	}

	apiSpec := readTestJSONSpec(t, apiJSON)
	for _, key := range []operationKey{
		{Method: "GET", Path: "/v1/me"},
		{Method: "POST", Path: "/v1/automations/{automation_id}/duplicate"},
	} {
		if _, err := getOperation(apiSpec, key); err != nil {
			t.Fatalf("API docs missing bearer operation %s %s: %v", key.Method, key.Path, err)
		}
	}
	for _, key := range []operationKey{
		{Method: "PATCH", Path: "/v1/automations/{automation_id}"},
		{Method: "POST", Path: "/v1/anchor-settings/credentials"},
		{Method: "POST", Path: "/v1/automations/{automation_id}/trigger"},
		{Method: "POST", Path: "/v1/anchor-settings/pushover-test"},
		{Method: "POST", Path: "/webhooks/pushover/receipts/{delivery_public_id}"},
	} {
		if _, err := getOperation(apiSpec, key); err == nil {
			t.Fatalf("API docs included non-bearer operation %s %s", key.Method, key.Path)
		}
	}
	if err := verifyEquivalent(apiSpec, apiYAML); err != nil {
		t.Fatalf("API docs YAML mismatch: %v", err)
	}
}

func TestVerifyAcceptsValidFixture(t *testing.T) {
	t.Parallel()

	fixture := newContractFixture(t)
	fixture.write(t)

	if err := fixture.verify(); err != nil {
		t.Fatalf("Verify() error = %v", err)
	}
}

func TestVerifiedFixtureRequestBodiesDoNotUseEmptyObjectOneOf(t *testing.T) {
	t.Parallel()

	spec := verifiedSessionSpec()
	if err := verifyNoEmptyObjectRequestBodyOneOf(spec); err != nil {
		t.Fatalf("verifyNoEmptyObjectRequestBodyOneOf() error = %v", err)
	}
}

func TestVerifiedFixturePublishesSourceDerivedEnums(t *testing.T) {
	t.Parallel()

	spec := verifiedSessionSpec()
	components, _ := object(spec["components"])
	schemas, _ := object(components["schemas"])
	schema, _ := object(schemas["handler.enumBodyRequest"])
	properties, _ := object(schema["properties"])
	mode, _ := object(properties["mode"])
	modeEnum, ok := mode["enum"].([]any)
	if !ok || !enumEquals(modeEnum, []string{"read", "write"}) {
		t.Fatalf("mode enum = %v, want [read write]", mode["enum"])
	}
	actions, _ := object(properties["actions"])
	items, _ := object(actions["items"])
	actionEnum, ok := items["enum"].([]any)
	if !ok || !enumEquals(actionEnum, []string{"read:item", "write:item"}) {
		t.Fatalf("actions enum = %v, want [read:item write:item]", items["enum"])
	}
	enumOperation := operation(t, spec, operationKey{Method: "POST", Path: "/v1/rule-validation"})
	parameter, ok := operationParameter(enumOperation, "mode", "query")
	if !ok {
		t.Fatal("mode query parameter is missing")
	}
	parameterSchema, _ := object(parameter["schema"])
	parameterEnum, ok := parameterSchema["enum"].([]any)
	if !ok || !enumEquals(parameterEnum, []string{"read", "write"}) {
		t.Fatalf("mode parameter enum = %v, want [read write]", parameterSchema["enum"])
	}
}

func TestVerifyDetectsContractDrift(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		mutateSpec  func(t *testing.T, fixture *contractFixture)
		mutateFiles func(t *testing.T, fixture *contractFixture)
		want        string
	}{
		{
			name: "session openapi missing registered route",
			mutateSpec: func(_ *testing.T, fixture *contractFixture) {
				deleteOperation(fixture.sessionSpec, operationKey{Method: "GET", Path: "/v1/me"})
				deleteOperation(fixture.apiSpec, operationKey{Method: "GET", Path: "/v1/me"})
			},
			want: "GET /v1/me missing from session OpenAPI",
		},
		{
			name: "openapi exposes unregistered route",
			mutateSpec: func(_ *testing.T, fixture *contractFixture) {
				putOperation(fixture.sessionSpec, operationKey{Method: "GET", Path: "/v1/extra"}, basicOperation("200"))
			},
			want: "GET /v1/extra missing from routes",
		},
		{
			name: "session openapi uses removed internal tag",
			mutateSpec: func(t *testing.T, fixture *contractFixture) {
				t.Helper()

				operation(t, fixture.sessionSpec, operationKey{Method: "POST", Path: "/webhooks/pushover/receipts/{delivery_public_id}"})["tags"] = []any{"internal"}
			},
			want: "POST /webhooks/pushover/receipts/{delivery_public_id} uses removed internal Swagger tag",
		},
		{
			name: "session openapi uses empty object request body oneOf",
			mutateSpec: func(t *testing.T, fixture *contractFixture) {
				t.Helper()

				create := operation(t, fixture.sessionSpec, operationKey{Method: "POST", Path: "/v1/rule-validation"})
				requestContent(t, create)["application/json"] = map[string]any{
					"schema": emptyObjectRefOneOf("handler.enumBodyRequest"),
				}
			},
			want: "POST /v1/rule-validation application/json request body uses empty-object oneOf schema",
		},
		{
			name: "source scalar enum drift",
			mutateSpec: func(t *testing.T, fixture *contractFixture) {
				t.Helper()

				components, _ := object(fixture.sessionSpec["components"])
				schemas, _ := object(components["schemas"])
				schema, _ := object(schemas["handler.enumBodyRequest"])
				properties, _ := object(schema["properties"])
				mode, _ := object(properties["mode"])
				delete(mode, "enum")
			},
			want: "handler.enumBodyRequest.mode enum is missing",
		},
		{
			name: "source slice enum drift",
			mutateSpec: func(t *testing.T, fixture *contractFixture) {
				t.Helper()

				components, _ := object(fixture.sessionSpec["components"])
				schemas, _ := object(components["schemas"])
				schema, _ := object(schemas["handler.enumBodyRequest"])
				properties, _ := object(schema["properties"])
				actions, _ := object(properties["actions"])
				items, _ := object(actions["items"])
				delete(items, "enum")
			},
			want: "handler.enumBodyRequest.actions enum is missing",
		},
		{
			name: "source enums tag mismatches validate oneof",
			mutateFiles: func(t *testing.T, fixture *contractFixture) {
				t.Helper()

				path := filepath.Join(fixture.handlerDir, "profile.go")
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatalf("read handler fixture: %v", err)
				}
				updated := strings.Replace(string(data), `enums:"read:item,write:item"`, `enums:"read:item"`, 1)
				writeFile(t, path, updated)
			},
			want: "enumBodyRequest.Actions enums tag [read:item] does not match validate oneof [read:item write:item]",
		},
		{
			name: "source parameter enum drift",
			mutateSpec: func(t *testing.T, fixture *contractFixture) {
				t.Helper()

				enumOperation := operation(t, fixture.sessionSpec, operationKey{Method: "POST", Path: "/v1/rule-validation"})
				parameter, _ := operationParameter(enumOperation, "mode", "query")
				schema, _ := object(parameter["schema"])
				delete(schema, "enum")
			},
			want: "POST /v1/rule-validation query parameter mode enum is missing",
		},
		{
			name: "documented response drift",
			mutateSpec: func(t *testing.T, fixture *contractFixture) {
				t.Helper()

				enumOperation := operation(t, fixture.sessionSpec, operationKey{Method: "POST", Path: "/v1/rule-validation"})
				responses, _ := object(enumOperation["responses"])
				delete(responses, "422")
			},
			want: "POST /v1/rule-validation is missing documented response 422",
		},
		{
			name: "api openapi missing bearer operation",
			mutateSpec: func(_ *testing.T, fixture *contractFixture) {
				deleteOperation(fixture.apiSpec, operationKey{Method: "GET", Path: "/v1/me"})
			},
			want: "GET /v1/me missing from api OpenAPI",
		},
		{
			name: "api openapi exposes non bearer operation",
			mutateSpec: func(_ *testing.T, fixture *contractFixture) {
				putOperation(fixture.apiSpec, operationKey{Method: "POST", Path: "/v1/automations/{automation_id}/trigger"}, basicOperation("200"))
			},
			want: "POST /v1/automations/{automation_id}/trigger missing from session bearer OpenAPI",
		},
		{
			name: "api openapi operation missing bearer security",
			mutateSpec: func(t *testing.T, fixture *contractFixture) {
				t.Helper()

				me := operation(t, fixture.apiSpec, operationKey{Method: "GET", Path: "/v1/me"})
				me["security"] = []any{map[string]any{sessionCookieScheme: []any{}}}
			},
			want: "api OpenAPI operation GET /v1/me is missing BearerAPIKey security",
		},
		{
			name: "missing bearer security scheme",
			mutateSpec: func(t *testing.T, fixture *contractFixture) {
				t.Helper()

				delete(securitySchemes(t, fixture.apiSpec), bearerAPIKeyScheme)
			},
			want: "security scheme BearerAPIKey is missing",
		},
		{
			name: "merge patch media drift",
			mutateSpec: func(t *testing.T, fixture *contractFixture) {
				t.Helper()

				profile := operation(t, fixture.sessionSpec, operationKey{Method: "PATCH", Path: "/v1/automations/{automation_id}"})
				requestBody, _ := object(profile["requestBody"])
				requestBody["content"] = map[string]any{"application/json": mergePatchMedia()}
			},
			want: "PATCH /v1/automations/{automation_id} is missing merge-patch media type",
		},
		{
			name: "multipart schema drift",
			mutateSpec: func(t *testing.T, fixture *contractFixture) {
				t.Helper()

				upload := operation(t, fixture.sessionSpec, operationKey{Method: "POST", Path: "/v1/rule-import"})
				media, _ := object(requestContent(t, upload)["multipart/form-data"])
				schema, _ := object(media["schema"])
				delete(schema, "required")
			},
			want: "POST /v1/rule-import multipart upload schema does not match source file parameters",
		},
		{
			name: "204 response has body",
			mutateSpec: func(t *testing.T, fixture *contractFixture) {
				t.Helper()

				deletePassword := operation(t, fixture.sessionSpec, operationKey{Method: "DELETE", Path: "/v1/account/password"})
				responses, _ := object(deletePassword["responses"])
				noContent, _ := object(responses["204"])
				noContent["content"] = map[string]any{"application/json": map[string]any{}}
			},
			want: "DELETE /v1/account/password response 204 must not have a body",
		},
		{
			name: "structured error response does not use problem details",
			mutateSpec: func(t *testing.T, fixture *contractFixture) {
				t.Helper()

				enumOperation := operation(t, fixture.sessionSpec, operationKey{Method: "POST", Path: "/v1/rule-validation"})
				responses, _ := object(enumOperation["responses"])
				responses["422"] = jsonResponse("#/components/schemas/handler.enumBodyRequest")
			},
			want: "POST /v1/rule-validation response 422 must use api.Problem for structured JSON errors",
		},
		{
			name: "bruno missing expected route",
			mutateFiles: func(t *testing.T, fixture *contractFixture) {
				t.Helper()
				if err := os.Remove(filepath.Join(fixture.brunoDir, "account", "get-me.bru")); err != nil {
					t.Fatalf("remove Bruno request: %v", err)
				}
			},
			want: "GET /v1/me missing from Bruno",
		},
		{
			name: "bruno includes stale route",
			mutateFiles: func(t *testing.T, fixture *contractFixture) {
				t.Helper()
				writeBrunoRequest(t, fixture.brunoDir, "stale-route.bru", "get", "/v1/stale", "200")
			},
			want: "GET /v1/stale missing from expected Bruno",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			fixture := newContractFixture(t)
			if tt.mutateSpec != nil {
				tt.mutateSpec(t, fixture)
			}
			fixture.write(t)
			if tt.mutateFiles != nil {
				tt.mutateFiles(t, fixture)
			}

			err := fixture.verify()
			if err == nil {
				t.Fatal("Verify() error = nil, want error")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Verify() error = %q, want substring %q", err.Error(), tt.want)
			}
		})
	}
}

func TestVerifyDetectsAPIKeyRouteDrift(t *testing.T) {
	t.Parallel()

	t.Run("registered route is missing from public OpenAPI", func(t *testing.T) {
		t.Parallel()

		fixture := newContractFixture(t)
		fixture.write(t)
		replaceRouteRegistration(
			t,
			fixture.routesPath,
			`router.HandleAPI("PATCH /v1/automations/{automation_id}"`,
			`router.HandleAPIKey("PATCH /v1/automations/{automation_id}"`,
		)
		assertContractError(t, fixture, "PATCH /v1/automations/{automation_id} missing from api OpenAPI")
	})

	t.Run("public OpenAPI operation is not a registered route", func(t *testing.T) {
		t.Parallel()

		fixture := newContractFixture(t)
		fixture.write(t)
		replaceRouteRegistration(
			t,
			fixture.routesPath,
			`router.HandleAPIKey("GET /v1/me"`,
			`router.HandleAPI("GET /v1/me"`,
		)
		assertContractError(t, fixture, "GET /v1/me missing from API-key routes")
	})
}

func assertContractError(t *testing.T, fixture *contractFixture, want string) {
	t.Helper()

	err := fixture.verify()
	if err == nil {
		t.Fatal("Verify() error = nil, want error")
	}
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("Verify() error = %q, want substring %q", err.Error(), want)
	}
}

func TestVerifyDetectsBrunoResponseAssertionDrift(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		mutateFiles func(t *testing.T, fixture *contractFixture)
		want        string
	}{
		{
			name: "missing response assertion",
			mutateFiles: func(t *testing.T, fixture *contractFixture) {
				t.Helper()
				writeBrunoRequest(t, fixture.brunoDir, "account/get-me.bru", "get", "/v1/me", "")
			},
			want: "bruno request account/get-me.bru for GET /v1/me must assert exactly one response status",
		},
		{
			name: "response status drift",
			mutateFiles: func(t *testing.T, fixture *contractFixture) {
				t.Helper()
				writeBrunoRequest(t, fixture.brunoDir, "account/get-me.bru", "get", "/v1/me", "204")
			},
			want: "bruno request account/get-me.bru asserts undocumented response 204 for GET /v1/me",
		},
		{
			name: "body assertion for bodyless response",
			mutateFiles: func(t *testing.T, fixture *contractFixture) {
				t.Helper()
				path := filepath.Join(fixture.brunoDir, "account/delete-password.bru")
				content := brunoRequest("delete", "/v1/account/password", "204")
				content = strings.Replace(content, "  res.status: eq 204\n", "  res.status: eq 204\n  res.body.deleted: eq true\n", 1)
				writeFile(t, path, content)
			},
			want: "bruno request account/delete-password.bru asserts a response body for bodyless response 204",
		},
		{
			name: "duplicate request has stale response assertion",
			mutateFiles: func(t *testing.T, fixture *contractFixture) {
				t.Helper()
				writeBrunoRequest(t, fixture.brunoDir, "account/get-me-stale.bru", "get", "/v1/me", "204")
			},
			want: "bruno request account/get-me-stale.bru asserts undocumented response 204 for GET /v1/me",
		},
		{
			name: "bruno-only documentation response drift",
			mutateFiles: func(t *testing.T, fixture *contractFixture) {
				t.Helper()
				writeBrunoRequest(t, fixture.brunoDir, "docs/api-swagger-ui.bru", "get", "/docs/api", "204")
			},
			want: "bruno request docs/api-swagger-ui.bru asserts response 204 for GET /docs/api/, want 200",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			fixture := newContractFixture(t)
			fixture.write(t)
			tt.mutateFiles(t, fixture)

			err := fixture.verify()
			if err == nil {
				t.Fatal("Verify() error = nil, want error")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Verify() error = %q, want substring %q", err.Error(), tt.want)
			}
		})
	}
}

func TestParseBrunoRequests(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		method     string
		path       string
		wantMethod string
		wantPath   string
	}{
		{
			name:       "automation id alias and query stripping",
			method:     "post",
			path:       "/v1/automations/{{automation_id}}/duplicate?include=debug",
			wantMethod: "POST",
			wantPath:   "/v1/automations/{automation_id}/duplicate",
		},
		{
			name:       "api key id alias",
			method:     "patch",
			path:       "/v1/account/api-keys/{{api_key_id}}",
			wantMethod: "PATCH",
			wantPath:   "/v1/account/api-keys/{id}",
		},
		{
			name:       "account session id alias",
			method:     "delete",
			path:       "/v1/account/sessions/{{account_session_id}}",
			wantMethod: "DELETE",
			wantPath:   "/v1/account/sessions/{id}",
		},
		{
			name:       "Pushover delivery alias",
			method:     "post",
			path:       "/webhooks/pushover/receipts/{{delivery_public_id}}",
			wantMethod: "POST",
			wantPath:   "/webhooks/pushover/receipts/{delivery_public_id}",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			method, path, ok := parseBrunoRequest([]byte(brunoRequest(tt.method, tt.path, "200")))
			if !ok {
				t.Fatal("parseBrunoRequest() ok = false, want true")
			}
			if method != tt.wantMethod || path != tt.wantPath {
				t.Fatalf("parseBrunoRequest() = %s %s, want %s %s", method, path, tt.wantMethod, tt.wantPath)
			}
		})
	}
}

func TestParseBrunoResponseAssertions(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		content    string
		wantStatus string
		wantBody   bool
		wantErr    string
	}{
		{
			name:       "declarative status and body",
			content:    "assert {\n  res.status: eq 200\n  res.body.id: isString\n}\n",
			wantStatus: "200",
			wantBody:   true,
		},
		{
			name:       "javascript status and body",
			content:    "tests {\n  test(\"returns no content\", function() {\n    expect(res.status).to.equal(204);\n    expect(res.body).to.equal(null);\n  });\n}\n",
			wantStatus: "204",
			wantBody:   true,
		},
		{
			name:    "missing status",
			content: "docs {\n  # Documentation only\n}\n",
		},
		{
			name:    "multiple statuses",
			content: "assert {\n  res.status: eq 200\n}\ntests {\n  expect(res.status).to.equal(200);\n}\n",
			wantErr: "found 2 response status assertions",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			status, hasBody, err := parseBrunoResponseAssertions([]byte(tt.content))
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("parseBrunoResponseAssertions() error = %v, want %q", err, tt.wantErr)
				}

				return
			}
			if err != nil {
				t.Fatalf("parseBrunoResponseAssertions() error = %v", err)
			}
			if status != tt.wantStatus || hasBody != tt.wantBody {
				t.Fatalf("parseBrunoResponseAssertions() = %q/%t, want %q/%t", status, hasBody, tt.wantStatus, tt.wantBody)
			}
		})
	}
}

func TestBrunoAssertionOptionalOperations(t *testing.T) {
	t.Parallel()

	expected := []operationKey{
		{Method: "GET", Path: "/auth/google"},
		{Method: "GET", Path: "/auth/google/callback"},
		{Method: "GET", Path: "/auth/github"},
		{Method: "GET", Path: "/auth/github/callback"},
		{Method: "POST", Path: "/webhooks/pushover/receipts/{delivery_public_id}"},
	}
	if got := len(brunoAssertionOptionalOperations); got != len(expected) {
		t.Fatalf("brunoAssertionOptionalOperations length = %d, want %d narrow exemptions", got, len(expected))
	}

	requests := make([]brunoRequestContract, 0, len(expected))
	for _, operation := range expected {
		if _, ok := brunoAssertionOptionalOperations[operation]; !ok {
			t.Fatalf("brunoAssertionOptionalOperations missing %s %s", operation.Method, operation.Path)
		}
		requests = append(requests, brunoRequestContract{
			Operation: operation,
			File:      strings.ToLower(operation.Method) + ".bru",
		})
	}
	if err := verifyBrunoResponseAssertions(map[string]any{}, requests); err != nil {
		t.Fatalf("verifyBrunoResponseAssertions() error = %v", err)
	}
}

func TestParseBrunoCollection(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeBrunoRequest(t, root, "docs.bru", "get", "/docs/api", "200")
	writeBrunoRequest(t, root, "automations.bru", "get", "/v1/automations?limit=10", "200")
	writeBrunoRequest(t, root, "automations-api-key.bru", "get", "/v1/automations?limit=10", "200")
	writeFile(t, filepath.Join(root, "environments", "local.bru"), brunoRequest("get", "/v1/should-not-parse", "200"))

	collection, err := parseBruno(root)
	if err != nil {
		t.Fatalf("parseBruno() error = %v", err)
	}

	for _, key := range []operationKey{
		{Method: "GET", Path: "/docs/api/"},
		{Method: "GET", Path: "/v1/automations"},
	} {
		if _, ok := collection.Operations[key]; !ok {
			t.Fatalf("parseBruno() missing %s %s in %#v", key.Method, key.Path, collection.Operations)
		}
	}
	if _, ok := collection.Operations[operationKey{Method: "GET", Path: "/v1/should-not-parse"}]; ok {
		t.Fatalf("parseBruno() parsed environment request: %#v", collection.Operations)
	}
	if got := len(collection.Operations); got != 2 {
		t.Fatalf("parseBruno() operation count = %d, want 2", got)
	}
	if got := len(collection.Requests); got != 3 {
		t.Fatalf("parseBruno() request count = %d, want duplicate operation preserved across 3 requests", got)
	}
}

func TestVerifyBrunoEnvironments(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		content string
		want    string
	}{
		{
			name:    "valid comma suffixed secrets",
			content: brunoEnvironment(""),
		},
		{
			name:    "missing required secret",
			content: strings.Replace(brunoEnvironment(""), "api_key,\n", "", 1),
			want:    "must mark api_key secret",
		},
		{
			name:    "runtime value",
			content: brunoEnvironment("automation_id: automation-1"),
			want:    "contains runtime value automation_id",
		},
		{
			name:    "duplicate secret variable",
			content: brunoEnvironment("email_code: ABCD-EFGH"),
			want:    "must not declare email_code in both vars and vars:secret",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			root := filepath.Join(t.TempDir(), "environments")
			writeFile(t, filepath.Join(root, "local.bru"), tt.content)

			err := verifyBrunoEnvironments(root)
			if tt.want == "" {
				if err != nil {
					t.Fatalf("verifyBrunoEnvironments() error = %v", err)
				}

				return
			}
			if err == nil {
				t.Fatal("verifyBrunoEnvironments() error = nil, want error")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("verifyBrunoEnvironments() error = %q, want substring %q", err.Error(), tt.want)
			}
		})
	}
}

type contractFixture struct {
	root        string
	handlerDir  string
	routesPath  string
	brunoDir    string
	sessionJSON string
	sessionYAML string
	apiJSON     string
	apiYAML     string
	sessionSpec map[string]any
	apiSpec     map[string]any
	routes      []operationKey
}

func newContractFixture(t *testing.T) *contractFixture {
	t.Helper()

	root := t.TempDir()
	routes := []operationKey{
		{Method: "PATCH", Path: "/v1/automations/{automation_id}"},
		{Method: "PATCH", Path: "/v1/anchor-settings"},
		{Method: "GET", Path: "/v1/account/sessions"},
		{Method: "DELETE", Path: "/v1/account/sessions/{id}"},
		{Method: "POST", Path: "/v1/anchor-settings/credentials"},
		{Method: "POST", Path: "/v1/account/api-keys"},
		{Method: "DELETE", Path: "/v1/anchor-settings/credentials"},
		{Method: "DELETE", Path: "/v1/account/password"},
		{Method: "GET", Path: "/v1/anchor-settings"},
		{Method: "GET", Path: "/v1/me"},
		{Method: "POST", Path: "/v1/anchor-settings/pushover-test"},
		{Method: "POST", Path: "/v1/automations/{automation_id}/trigger"},
		{Method: "POST", Path: "/v1/rule-validation"},
		{Method: "POST", Path: "/v1/rule-import"},
		{Method: "POST", Path: "/v1/automations/{automation_id}/duplicate"},
		{Method: "POST", Path: "/webhooks/pushover/receipts/{delivery_public_id}"},
	}

	return &contractFixture{
		root:        root,
		handlerDir:  filepath.Join(root, "handler"),
		routesPath:  filepath.Join(root, "routes.go"),
		brunoDir:    filepath.Join(root, "bruno"),
		sessionJSON: filepath.Join(root, "session.json"),
		sessionYAML: filepath.Join(root, "session.yaml"),
		apiJSON:     filepath.Join(root, "api.json"),
		apiYAML:     filepath.Join(root, "api.yaml"),
		sessionSpec: verifiedSessionSpec(),
		apiSpec:     verifiedAPISpec(t),
		routes:      routes,
	}
}

func (fixture *contractFixture) write(t *testing.T) {
	t.Helper()

	writeHandlerFixture(t, fixture.handlerDir)
	writeRoutes(t, fixture.routesPath, fixture.routes)
	writeSpecFiles(t, fixture.sessionSpec, fixture.sessionJSON, fixture.sessionYAML)
	writeSpecFiles(t, fixture.apiSpec, fixture.apiJSON, fixture.apiYAML)
	writeBrunoFixture(t, fixture.brunoDir)
}

func (fixture *contractFixture) verify() error {
	return Verify(
		fixture.sessionJSON,
		fixture.sessionYAML,
		fixture.apiJSON,
		fixture.apiYAML,
		fixture.handlerDir,
		fixture.routesPath,
		fixture.brunoDir,
	)
}

func normalizeInputSpec() map[string]any {
	spec := baseSpec()
	putOperation(spec, operationKey{Method: "PATCH", Path: "/v1/automations/{automation_id}"}, map[string]any{
		"security": []any{map[string]any{
			"SessionCookie && CSRFToken": []any{},
			"BearerAPIKey":               []any{},
		}},
		"requestBody": map[string]any{
			"content": map[string]any{
				"application/json": map[string]any{
					"schema": map[string]any{"$ref": "#/components/schemas/handler.ProfilePatchRequest"},
				},
			},
		},
		"responses": map[string]any{"200": response("OK")},
	})
	putOperation(spec, operationKey{Method: "POST", Path: "/v1/rule-import"}, map[string]any{
		"requestBody": map[string]any{
			"content": map[string]any{
				"application/octet-stream": map[string]any{"schema": map[string]any{"type": "string"}},
			},
		},
		"responses": map[string]any{"200": response("OK")},
	})

	return spec
}

func normalizeInputSpecWithoutPatchSchema() map[string]any {
	spec := normalizeInputSpec()
	components, _ := object(spec["components"])
	schemas, _ := object(components["schemas"])
	delete(schemas, "handler.ProfilePatchRequest")

	return spec
}

func normalizeInputSpecWithNormalizedMultipart() map[string]any {
	spec := normalizeInputSpec()
	upload := operationForFixture(spec, operationKey{Method: "POST", Path: "/v1/rule-import"})
	requestBody, _ := object(upload["requestBody"])
	requestBody["content"] = map[string]any{"multipart/form-data": fileUploadMedia("attachment")}

	return spec
}

func normalizeInputSpecWithoutComponents() map[string]any {
	spec := normalizeInputSpec()
	deleteOperation(spec, operationKey{Method: "PATCH", Path: "/v1/automations/{automation_id}"})
	delete(spec, "components")

	return spec
}

func normalizeSpecWithInvalidSecurity() map[string]any {
	spec := normalizeInputSpec()
	deleteOperation(spec, operationKey{Method: "PATCH", Path: "/v1/automations/{automation_id}"})
	profile := basicOperation("200")
	profile["security"] = []any{"not-an-object"}
	putOperation(spec, operationKey{Method: "GET", Path: "/v1/me"}, profile)

	return spec
}

func verifiedSessionSpec() map[string]any {
	spec := baseSpec()
	addSharedVerifiedOperations(spec)
	putOperation(spec, operationKey{Method: "GET", Path: "/v1/me"}, map[string]any{
		"security": []any{
			map[string]any{sessionCookieScheme: []any{}},
			map[string]any{bearerAPIKeyScheme: []any{}},
		},
		"responses": map[string]any{"200": response("OK")},
	})
	putOperation(spec, operationKey{Method: "GET", Path: "/v1/anchor-settings"}, basicOperation("200"))
	putOperation(spec, operationKey{Method: "POST", Path: "/webhooks/pushover/receipts/{delivery_public_id}"}, webhookOperation())

	return spec
}

func verifiedAPISpec(t *testing.T) map[string]any {
	t.Helper()

	spec, err := cloneSpec(verifiedSessionSpec())
	if err != nil {
		t.Fatalf("clone API spec: %v", err)
	}
	filterToBearerOperations(spec)
	pruneUnreferencedSchemas(spec)

	return spec
}

func addSharedVerifiedOperations(spec map[string]any) {
	putOperation(spec, operationKey{Method: "PATCH", Path: "/v1/automations/{automation_id}"}, map[string]any{
		"requestBody": map[string]any{"content": map[string]any{"application/merge-patch+json": mergePatchMedia()}},
		"responses":   map[string]any{"200": response("OK")},
	})
	putOperation(spec, operationKey{Method: "PATCH", Path: "/v1/anchor-settings"}, map[string]any{
		"requestBody": jsonRequestBody("Settings request", "handler.apiChangeEmailRequest"),
		"responses":   map[string]any{"200": response("OK")},
	})
	putOperation(spec, operationKey{Method: "GET", Path: "/v1/account/sessions"}, map[string]any{
		"responses": map[string]any{"200": response("OK")},
	})
	putOperation(spec, operationKey{Method: "DELETE", Path: "/v1/account/sessions/{id}"}, basicOperation("204"))
	putOperation(spec, operationKey{Method: "POST", Path: "/v1/anchor-settings/credentials"}, map[string]any{
		"requestBody": map[string]any{"content": map[string]any{"multipart/form-data": fileUploadMedia("credential_file")}},
		"responses":   map[string]any{"200": response("OK")},
	})
	putOperation(spec, operationKey{Method: "POST", Path: "/v1/account/api-keys"}, map[string]any{
		"requestBody": jsonRequestBody("API key request", "handler.apiKeyCreateRequest"),
		"responses":   map[string]any{"201": response("Created")},
	})
	putOperation(spec, operationKey{Method: "POST", Path: "/v1/rule-validation"}, map[string]any{
		"parameters": []any{
			map[string]any{
				"name":     "mode",
				"in":       "query",
				"required": false,
				"schema": map[string]any{
					"type": "string",
					"enum": []any{"read", "write"},
				},
			},
		},
		"requestBody": jsonRequestBody("Enum request", "handler.enumBodyRequest"),
		"responses": map[string]any{
			"200": response("OK"),
			"422": jsonResponse("#/components/schemas/api.Problem"),
		},
	})
	putOperation(spec, operationKey{Method: "POST", Path: "/v1/rule-import"}, map[string]any{
		"requestBody": map[string]any{"content": map[string]any{"multipart/form-data": fileUploadMedia("attachment")}},
		"responses":   map[string]any{"200": response("OK")},
	})
	putOperation(spec, operationKey{Method: "DELETE", Path: "/v1/anchor-settings/credentials"}, basicOperation("204"))
	putOperation(spec, operationKey{Method: "DELETE", Path: "/v1/account/password"}, basicOperation("204"))
	putOperation(spec, operationKey{Method: "POST", Path: "/v1/anchor-settings/pushover-test"}, basicOperation("200", "422"))
	putOperation(spec, operationKey{Method: "POST", Path: "/v1/automations/{automation_id}/trigger"}, basicOperation("200"))
	putOperation(spec, operationKey{Method: "POST", Path: "/v1/automations/{automation_id}/duplicate"}, operationWithPathParameters(
		bearerOperation("200"),
		"id",
	))
}

func bearerOperation(statuses ...string) map[string]any {
	operation := basicOperation(statuses...)
	operation["security"] = []any{
		map[string]any{sessionCookieScheme: []any{}},
		map[string]any{bearerAPIKeyScheme: []any{}},
	}

	return operation
}

func baseSpec() map[string]any {
	return map[string]any{
		"openapi": "3.1.0",
		"info":    infoObject(),
		"paths":   map[string]any{},
		"components": map[string]any{
			"schemas": map[string]any{
				"handler.apiChangeEmailRequest": map[string]any{
					"type":       schemaTypeObject,
					"properties": map[string]any{"email": map[string]any{"type": "string"}},
				},
				"handler.apiKeyCreateRequest": map[string]any{
					"type": schemaTypeObject,
					"properties": map[string]any{
						"actions": map[string]any{
							"type": "array",
							"items": map[string]any{
								"type": "string",
								"enum": []any{
									"account:read",
									"account:read",
									"account:read",
									"notifications:create",
								},
							},
						},
						"name": map[string]any{"type": "string"},
					},
				},
				"handler.ProfilePatchRequest": map[string]any{
					"type":       schemaTypeObject,
					"properties": map[string]any{"name": map[string]any{"type": "string"}},
				},
				"handler.enumBodyRequest": map[string]any{
					"type": schemaTypeObject,
					"properties": map[string]any{
						"actions": map[string]any{
							"type": "array",
							"items": map[string]any{
								"type": "string",
								"enum": []any{"read:item", "write:item"},
							},
						},
						"mode": map[string]any{
							"type": "string",
							"enum": []any{"read", "write"},
						},
					},
				},
				"api.Problem": map[string]any{
					"type":       schemaTypeObject,
					"properties": map[string]any{"title": map[string]any{"type": "string"}},
				},
			},
			"securitySchemes": expectedSecuritySchemes(),
		},
	}
}

func infoObject() map[string]any {
	return map[string]any{"title": "Contract Fixture", "version": "1.0.0"}
}

func expectedSecuritySchemes() map[string]any {
	return map[string]any{
		sessionCookieScheme: map[string]any{
			"type": "apiKey",
			"in":   "cookie",
			"name": "session_id",
		},
		csrfTokenScheme: map[string]any{
			"type": "apiKey",
			"in":   "header",
			"name": "X-CSRF-Token",
		},
		bearerAPIKeyScheme: map[string]any{
			"type":         "http",
			"scheme":       "bearer",
			"bearerFormat": "opaque",
		},
	}
}

func mergePatchMedia() map[string]any {
	return map[string]any{"schema": map[string]any{"$ref": "#/components/schemas/handler.ProfilePatchRequest"}}
}

func fileUploadMedia(field string) map[string]any {
	return map[string]any{
		"schema": map[string]any{
			"type":     schemaTypeObject,
			"required": []any{field},
			"properties": map[string]any{
				field: map[string]any{"type": "string", "format": "binary"},
			},
		},
	}
}

func jsonRequestBody(description, schema string) map[string]any {
	return map[string]any{
		"content": map[string]any{
			"application/json": map[string]any{
				"schema": map[string]any{
					"$ref":        "#/components/schemas/" + schema,
					"description": description,
					"summary":     "request",
				},
			},
		},
		"description": description,
		"required":    true,
	}
}

func emptyObjectRefOneOf(schema string) map[string]any {
	return map[string]any{
		"oneOf": []any{
			map[string]any{"type": schemaTypeObject},
			map[string]any{
				"$ref":        "#/components/schemas/" + schema,
				"description": "Request",
				"summary":     "request",
			},
		},
	}
}

func basicOperation(statuses ...string) map[string]any {
	responses := make(map[string]any, len(statuses))
	for _, status := range statuses {
		responses[status] = response("Response " + status)
	}

	return map[string]any{"responses": responses}
}

func webhookOperation() map[string]any {
	operation := operationWithPathParameters(basicOperation("200", "413"), "provider")
	operation["tags"] = []any{"webhooks"}

	return operation
}

func operationWithPathParameters(operation map[string]any, names ...string) map[string]any {
	parameters := make([]any, 0, len(names))
	for _, name := range names {
		parameters = append(parameters, map[string]any{
			"name":     name,
			"in":       "path",
			"required": true,
			"schema":   map[string]any{"type": "string"},
		})
	}
	operation["parameters"] = parameters

	return operation
}

func response(description string) map[string]any {
	return map[string]any{"description": description}
}

func jsonResponse(ref string) map[string]any {
	return map[string]any{
		"description": "JSON response",
		"content": map[string]any{
			"application/json": map[string]any{
				"schema": map[string]any{"$ref": ref},
			},
		},
	}
}

func putOperation(spec map[string]any, key operationKey, operation map[string]any) {
	paths, _ := object(spec["paths"])
	pathItem, ok := object(paths[key.Path])
	if !ok {
		pathItem = map[string]any{}
		paths[key.Path] = pathItem
	}
	pathItem[strings.ToLower(key.Method)] = operation
}

func deleteOperation(spec map[string]any, key operationKey) {
	paths, _ := object(spec["paths"])
	pathItem, ok := object(paths[key.Path])
	if !ok {
		return
	}
	delete(pathItem, strings.ToLower(key.Method))
	if len(pathItem) == 0 {
		delete(paths, key.Path)
	}
}

func specWithoutPath(spec map[string]any, path string) map[string]any {
	paths, _ := object(spec["paths"])
	delete(paths, path)

	return spec
}

func operation(t *testing.T, spec map[string]any, key operationKey) map[string]any {
	t.Helper()

	operation, err := getOperation(spec, key)
	if err != nil {
		t.Fatalf("get operation %s %s: %v", key.Method, key.Path, err)
	}

	return operation
}

func operationForFixture(spec map[string]any, key operationKey) map[string]any {
	operation, err := getOperation(spec, key)
	if err != nil {
		panic(err)
	}

	return operation
}

func requestContent(t *testing.T, operation map[string]any) map[string]any {
	t.Helper()

	requestBody, ok := object(operation["requestBody"])
	if !ok {
		t.Fatalf("operation requestBody is invalid: %#v", operation["requestBody"])
	}
	content, ok := object(requestBody["content"])
	if !ok {
		t.Fatalf("operation request content is invalid: %#v", requestBody["content"])
	}

	return content
}

func securitySchemes(t *testing.T, spec map[string]any) map[string]any {
	t.Helper()

	components, ok := object(spec["components"])
	if !ok {
		t.Fatalf("components are invalid: %#v", spec["components"])
	}
	schemes, ok := object(components["securitySchemes"])
	if !ok {
		t.Fatalf("security schemes are invalid: %#v", components["securitySchemes"])
	}

	return schemes
}

func assertSchemeField(t *testing.T, schemes map[string]any, name, field, want string) {
	t.Helper()

	scheme, ok := object(schemes[name])
	if !ok {
		t.Fatalf("security scheme %s is invalid: %#v", name, schemes[name])
	}
	if got := scheme[field]; got != want {
		t.Fatalf("security scheme %s %s = %v, want %v", name, field, got, want)
	}
}

func writeHandlerFixture(t *testing.T, dir string) {
	t.Helper()

	writeFile(t, filepath.Join(dir, "profile.go"), `package handler

import (
	"net/http"

	"github.com/YashedP/Anchor/internal/api"
)

type ProfileResource struct{}
type ProfilePatchRequest struct{}
type enumBodyRequest struct {
	Mode string `+"`json:\"mode\" validate:\"required,oneof=read write\"`"+`
	Actions []string `+"`enums:\"read:item,write:item\" json:\"actions\" validate:\"required,dive,oneof=read:item write:item\"`"+`
}

// UpdateProfile godoc
// @Router /v1/automations/{automation_id} [patch]
func UpdateProfile(w http.ResponseWriter, r *http.Request) {
	var current ProfileResource
	_, _ = api.MergePatch[ProfileResource, ProfilePatchRequest](r, current)
}

// CreateEnumExample godoc
// @Param mode query string false "Mode" Enums(read, write)
// @Param request body enumBodyRequest true "Enum request"
// @Success 200 {object} api.StatusResponse
// @Failure 422 {object} api.Problem
// @Router /v1/rule-validation [post]
func CreateEnumExample(w http.ResponseWriter, r *http.Request) {}

// UploadExample godoc
// @Accept multipart/form-data
// @Param attachment formData file true "Attachment"
// @Success 200 {object} api.StatusResponse
// @Router /v1/rule-import [post]
func UploadExample(w http.ResponseWriter, r *http.Request) {}
`)
}

func writeEmptyHandlerDir(t *testing.T, dir string) {
	t.Helper()

	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("create handler dir: %v", err)
	}
}

func writeRoutes(t *testing.T, path string, routes []operationKey) {
	t.Helper()

	var builder strings.Builder
	builder.WriteString("package routes\n\nfunc setup() {\n")
	for _, route := range routes {
		if fixtureAPIKeyRoute(route) {
			builder.WriteString("\trouter.HandleAPIKey(\"")
		} else {
			builder.WriteString("\trouter.HandleAPI(\"")
		}
		builder.WriteString(route.Method)
		builder.WriteByte(' ')
		builder.WriteString(route.Path)
		builder.WriteString("\", nil)\n")
	}
	builder.WriteString("}\n")
	writeFile(t, path, builder.String())
}

func fixtureAPIKeyRoute(route operationKey) bool {
	switch route {
	case operationKey{Method: "GET", Path: "/v1/me"},
		operationKey{Method: "POST", Path: "/v1/automations/{automation_id}/duplicate"}:
		return true
	default:
		return false
	}
}

func replaceRouteRegistration(t *testing.T, path, old, replacement string) {
	t.Helper()

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read route fixture: %v", err)
	}
	updated := strings.Replace(string(data), old, replacement, 1)
	if updated == string(data) {
		t.Fatalf("route fixture does not contain %q", old)
	}
	writeFile(t, path, updated)
}

func writeBrunoFixture(t *testing.T, root string) {
	t.Helper()

	requests := map[string]struct {
		method string
		path   string
		status string
	}{
		"anchor/update-automation.bru":            {"patch", "/v1/automations/{automation_id}", "200"},
		"anchor/update-settings.bru":              {"patch", "/v1/anchor-settings", "200"},
		"anchor/import-credentials.bru":           {"post", "/v1/anchor-settings/credentials", "200"},
		"account/create-api-key.bru":              {"post", "/v1/account/api-keys", "201"},
		"account/list-sessions.bru":               {"get", "/v1/account/sessions", "200"},
		"account/delete-session.bru":              {"delete", "/v1/account/sessions/{{account_session_id}}", "204"},
		"anchor/delete-credentials.bru":           {"delete", "/v1/anchor-settings/credentials", "204"},
		"account/delete-password.bru":             {"delete", "/v1/account/password", "204"},
		"account/get-me.bru":                      {"get", "/v1/me", "200"},
		"anchor/get-settings.bru":                 {"get", "/v1/anchor-settings", "200"},
		"anchor/test-pushover.bru":                {"post", "/v1/anchor-settings/pushover-test", "200"},
		"anchor/trigger-automation.bru":           {"post", "/v1/automations/{automation_id}/trigger", "200"},
		"anchor/pushover-callback.bru":            {"post", "/webhooks/pushover/receipts/{{delivery_public_id}}", ""},
		"anchor/rule-validation.bru":              {"post", "/v1/rule-validation", "200"},
		"anchor/rule-import.bru":                  {"post", "/v1/rule-import", "200"},
		"docs/api-swagger-ui.bru":                 {"get", "/docs/api", "200"},
		"docs/api-openapi-json.bru":               {"get", "/docs/api/doc.json", "200"},
		"docs/session-swagger-ui.bru":             {"get", "/docs/session", "200"},
		"docs/session-openapi-json.bru":           {"get", "/docs/session/doc.json", "200"},
		"anchor/duplicate-automation.bru":         {"post", "/v1/automations/{{automation_id}}/duplicate", "200"},
		"anchor/duplicate-automation-api-key.bru": {"post", "/v1/automations/{{automation_id}}/duplicate", "200"},
	}
	for name, request := range requests {
		writeBrunoRequest(t, root, name, request.method, request.path, request.status)
	}
	writeFile(t, filepath.Join(root, "environments", "local.bru"), brunoEnvironment(""))
}

func writeBrunoRequest(t *testing.T, root, name, method, path, status string) {
	t.Helper()

	writeFile(t, filepath.Join(root, name), brunoRequest(method, path, status))
}

func brunoRequest(method, path, status string) string {
	request := `meta {
  name: Test
  type: http
}

` + method + ` {
  url: {{base_url}}` + path + `
  body: none
  auth: none
}
`
	if status != "" {
		request += `
assert {
  res.status: eq ` + status + `
}
`
	}

	return request
}

func brunoEnvironment(extraVars string) string {
	return `vars {
  email_challenge_id:
  recent_email_challenge_id:
  password_reset_challenge_id:
  email_change_challenge_id:
  api_key_id:
  account_session_id:
  automation_id:
` + extraVars + `
}

vars:secret [
  password,
  new_password,
  csrf_token,
  email_code,
  recent_auth_email_code,
  password_reset_code,
  email_change_code,
  recent_email_challenge_id,
  password_reset_challenge_id,
  email_change_challenge_id,
  api_key,
]
`
}

func writeSpecFiles(t *testing.T, spec map[string]any, jsonPath, yamlPath string) {
	t.Helper()

	if err := writeSpecs(spec, jsonPath, yamlPath); err != nil {
		t.Fatalf("write specs: %v", err)
	}
}

func writeRawJSON(t *testing.T, path string, value any) {
	t.Helper()

	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatalf("marshal JSON: %v", err)
	}
	data = append(data, '\n')
	writeFile(t, path, string(data))
}

func readTestJSONSpec(t *testing.T, path string) map[string]any {
	t.Helper()

	spec, err := readJSONSpec(path)
	if err != nil {
		t.Fatalf("read JSON spec: %v", err)
	}

	return spec
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("create parent dir for %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil { //nolint:gosec // Test fixtures write only to t.TempDir-controlled paths.
		t.Fatalf("write %s: %v", path, err)
	}
}
