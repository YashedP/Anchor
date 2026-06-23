//nolint:testpackage,wsl_v5,nlreturn // Tests intentionally exercise unexported parser and contract helpers.
package openapicontract

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseBrunoRequest(t *testing.T) {
	t.Parallel()

	method, path, ok := parseBrunoRequest([]byte(`patch {
  url: {{base_url}}/api/v1/goals/{{goal_id}}/entries/{{goal_step}}?ignored=true
}`))
	if !ok {
		t.Fatal("request was not parsed")
	}
	if method != "PATCH" {
		t.Fatalf("method = %q, want PATCH", method)
	}
	if path != "/api/v1/goals/{id}/entries/{step}" {
		t.Fatalf("path = %q", path)
	}
}

func TestNormalizeKnownGeneratorGaps(t *testing.T) {
	t.Parallel()

	spec := minimalSpec()
	jsonPath, yamlPath := writeTestSpec(t, spec)
	if err := Normalize(jsonPath, yamlPath); err != nil {
		t.Fatalf("Normalize() error = %v", err)
	}

	normalized, err := readJSONSpec(jsonPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyContracts(normalized); err != nil {
		t.Fatalf("verifyContracts() error = %v", err)
	}
}

func TestNormalizeRejectsObsoleteTransform(t *testing.T) {
	t.Parallel()

	spec := minimalSpec()
	jsonPath, yamlPath := writeTestSpec(t, spec)
	if err := Normalize(jsonPath, yamlPath); err != nil {
		t.Fatal(err)
	}
	err := Normalize(jsonPath, yamlPath)
	if err == nil || !strings.Contains(err.Error(), "obsolete transformation") {
		t.Fatalf("Normalize() error = %v, want obsolete transformation", err)
	}
}

func TestNormalizeRejectsMissingPatchSchema(t *testing.T) {
	t.Parallel()

	spec := minimalSpec()
	components, _ := object(spec["components"])
	schemas, _ := object(components["schemas"])
	delete(schemas, "handler.apiGoalRequest")

	jsonPath, yamlPath := writeTestSpec(t, spec)
	err := Normalize(jsonPath, yamlPath)
	if err == nil || !strings.Contains(err.Error(), `missing schema "handler.apiGoalRequest"`) {
		t.Fatalf("Normalize() error = %v", err)
	}
}

func TestVerifySecurityRequirementsRejectsDrift(t *testing.T) {
	t.Parallel()

	spec := minimalSpec()
	jsonPath, yamlPath := writeTestSpec(t, spec)
	if err := Normalize(jsonPath, yamlPath); err != nil {
		t.Fatal(err)
	}
	normalized, err := readJSONSpec(jsonPath)
	if err != nil {
		t.Fatal(err)
	}
	operation, err := getOperation(normalized, operationKey{"POST", "/api/v1/auth/logout"})
	if err != nil {
		t.Fatal(err)
	}
	operation["security"] = []any{map[string]any{sessionCookieScheme: []any{}}}

	err = verifySecurityRequirements(normalized)
	if err == nil || !strings.Contains(err.Error(), "incorrect security requirements") {
		t.Fatalf("verifySecurityRequirements() error = %v", err)
	}
}

func TestCompareOperationSetsReportsDrift(t *testing.T) {
	t.Parallel()

	left := map[operationKey]struct{}{{"GET", "/one"}: {}}
	right := map[operationKey]struct{}{{"GET", "/two"}: {}}
	err := compareOperationSets("left", left, "right", right)
	if err == nil || !strings.Contains(err.Error(), "GET /one missing from right") || !strings.Contains(err.Error(), "GET /two missing from left") {
		t.Fatalf("compareOperationSets() error = %v", err)
	}
}

func TestCompareOperationSetsRejectsStaleBrunoRoute(t *testing.T) {
	t.Parallel()

	expected := map[operationKey]struct{}{{"GET", "/api/v1/session"}: {}}
	bruno := map[operationKey]struct{}{
		{"GET", "/api/v1/session"}: {},
		{"GET", "/api/v1/stale"}:   {},
	}

	err := compareOperationSets("expected Bruno", expected, "Bruno", bruno)
	if err == nil || !strings.Contains(err.Error(), "GET /api/v1/stale missing from expected Bruno") {
		t.Fatalf("compareOperationSets() error = %v, want stale Bruno route", err)
	}
}

func TestCompareOperationSetsRejectsRouteMissingFromSwagger(t *testing.T) {
	t.Parallel()

	routes := map[operationKey]struct{}{
		{"GET", "/api/v1/session"}: {},
		{"GET", "/api/v1/hidden"}:  {},
	}
	openAPI := map[operationKey]struct{}{{"GET", "/api/v1/session"}: {}}

	err := compareOperationSets("routes", routes, "internal OpenAPI", openAPI)
	if err == nil || !strings.Contains(err.Error(), "GET /api/v1/hidden missing from internal OpenAPI") {
		t.Fatalf("compareOperationSets() error = %v, want missing internal OpenAPI route", err)
	}
}

func TestVerifyPublicFilteringRejectsInternalOperationInPublicSpec(t *testing.T) {
	t.Parallel()

	publicSpec := minimalSpec()
	internalSpec := minimalSpec()
	publicPaths, ok := object(publicSpec["paths"])
	if !ok {
		t.Fatal("public paths missing")
	}
	internalPaths, ok := object(internalSpec["paths"])
	if !ok {
		t.Fatal("internal paths missing")
	}
	publicOperation := addTestOperation(publicPaths, operationKey{"GET", "/oauth/google/callback"})
	publicOperation["tags"] = []any{"internal"}
	internalOperation := addTestOperation(internalPaths, operationKey{"GET", "/oauth/google/callback"})
	internalOperation["tags"] = []any{"internal"}

	err := verifyPublicFiltering(publicSpec, internalSpec)
	if err == nil || !strings.Contains(err.Error(), "public OpenAPI exposes internal operation") {
		t.Fatalf("verifyPublicFiltering() error = %v, want exposed internal operation", err)
	}
}

func TestVerifyMergePatchesRejectsApplicationJSON(t *testing.T) {
	t.Parallel()

	spec := minimalSpec()
	if err := normalizeMergePatches(spec); err != nil {
		t.Fatal(err)
	}
	operation, err := getOperation(spec, operationKey{"PATCH", "/api/v1/goals/{id}"})
	if err != nil {
		t.Fatal(err)
	}
	requestBody, _ := object(operation["requestBody"])
	content, _ := object(requestBody["content"])
	content["application/json"] = content["application/merge-patch+json"]

	err = verifyMergePatches(spec)
	if err == nil || !strings.Contains(err.Error(), "must expose one request media type") {
		t.Fatalf("verifyMergePatches() error = %v, want application/json rejection", err)
	}
}

func TestVerifyAvatarUploadRejectsMissingBinaryField(t *testing.T) {
	t.Parallel()

	spec := minimalSpec()
	if err := normalizeAvatarUpload(spec); err != nil {
		t.Fatal(err)
	}
	operation, err := getOperation(spec, operationKey{"POST", "/api/v1/account/avatar"})
	if err != nil {
		t.Fatal(err)
	}
	requestBody, _ := object(operation["requestBody"])
	content, _ := object(requestBody["content"])
	media, _ := object(content["multipart/form-data"])
	schema, _ := object(media["schema"])
	properties, _ := object(schema["properties"])
	avatar, _ := object(properties["avatar"])
	avatar["format"] = "string"

	err = verifyAvatarUpload(spec)
	if err == nil || !strings.Contains(err.Error(), "binary avatar field") {
		t.Fatalf("verifyAvatarUpload() error = %v, want binary avatar field rejection", err)
	}
}

func TestVerifyContractsRejectsNoContentBodySchema(t *testing.T) {
	t.Parallel()

	spec := normalizedMinimalSpec(t)
	operation, err := getOperation(spec, operationKey{"DELETE", "/api/v1/account/avatar"})
	if err != nil {
		t.Fatal(err)
	}
	responses, _ := object(operation["responses"])
	response, _ := object(responses["204"])
	response["content"] = map[string]any{
		"application/json": map[string]any{"schema": map[string]any{"type": "object"}},
	}

	err = verifyContracts(spec)
	if err == nil || !strings.Contains(err.Error(), "response 204 must not have a body") {
		t.Fatalf("verifyContracts() error = %v, want 204 body rejection", err)
	}
}

func TestVerifyBrunoEnvironmentsRejectsMissingSecretClassification(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	environment := `vars {
  password: example-password
  new_password: example-new-password
  csrf_token:
  magic_link_token:
  login_attempt_id:
  forgot_password_token:
  email_change_token:
  goal_id:
}
vars:secret [
  csrf_token
  magic_link_token
  login_attempt_id
  forgot_password_token
  email_change_token
]`
	if err := os.WriteFile(filepath.Join(dir, "local.bru"), []byte(environment), 0o600); err != nil {
		t.Fatal(err)
	}

	err := verifyBrunoEnvironments(dir)
	if err == nil || !strings.Contains(err.Error(), "must mark password secret") {
		t.Fatalf("verifyBrunoEnvironments() error = %v, want missing secret classification", err)
	}
}

func TestWriteSpecsIsDeterministic(t *testing.T) {
	t.Parallel()

	spec := minimalSpec()
	jsonPath, yamlPath := writeTestSpec(t, spec)
	firstJSON, err := os.ReadFile(jsonPath)
	if err != nil {
		t.Fatal(err)
	}
	firstYAML, err := os.ReadFile(yamlPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeSpecs(spec, jsonPath, yamlPath); err != nil {
		t.Fatal(err)
	}
	secondJSON, _ := os.ReadFile(jsonPath)
	secondYAML, _ := os.ReadFile(yamlPath)
	if string(firstJSON) != string(secondJSON) || string(firstYAML) != string(secondYAML) {
		t.Fatal("writeSpecs() output is not deterministic")
	}
}

func TestVerifyBrunoEnvironmentsRejectsRuntimeValues(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	environment := `vars {
  password: example-password
  new_password: example-new-password
  csrf_token: committed-token
  magic_link_token:
  login_attempt_id:
  forgot_password_token:
  email_change_token:
  goal_id:
}
vars:secret [
  password
  new_password
  csrf_token
  magic_link_token
  login_attempt_id
  forgot_password_token
  email_change_token
]`
	if err := os.WriteFile(filepath.Join(dir, "local.bru"), []byte(environment), 0o600); err != nil {
		t.Fatal(err)
	}
	err := verifyBrunoEnvironments(dir)
	if err == nil || !strings.Contains(err.Error(), "contains runtime value csrf_token") {
		t.Fatalf("verifyBrunoEnvironments() error = %v", err)
	}
}

func minimalSpec() map[string]any {
	paths := map[string]any{}
	for key := range securityContracts {
		addTestOperation(paths, key)
	}
	for _, contract := range patchContracts {
		operation := addTestOperation(paths, contract.Operation)
		operation["requestBody"] = map[string]any{
			"content": map[string]any{
				"application/json":             map[string]any{"schema": map[string]any{"$ref": "#/components/schemas/" + contract.Schema}},
				"application/merge-patch+json": map[string]any{"schema": map[string]any{"type": "string"}},
			},
		}
	}
	avatar := addTestOperation(paths, operationKey{"POST", "/api/v1/account/avatar"})
	avatar["requestBody"] = map[string]any{
		"content": map[string]any{
			"application/x-www-form-urlencoded": map[string]any{"schema": map[string]any{"type": "file"}},
			"multipart/form-data":               map[string]any{"schema": map[string]any{"type": "object"}},
		},
	}

	for _, key := range []operationKey{
		{"DELETE", "/api/v1/account/avatar"},
		{"DELETE", "/api/v1/account/password"},
		{"DELETE", "/api/v1/goals/{id}/entries/{step}"},
		{"GET", "/api/v1/billing/portal"},
		{"POST", "/webhooks/payment/{provider}"},
		{"POST", "/api/v1/billing/checkout"},
	} {
		operation := addTestOperation(paths, key)
		responses, _ := object(operation["responses"])
		switch key {
		case operationKey{"GET", "/api/v1/billing/portal"}:
			responses["422"] = map[string]any{"description": "Unprocessable Entity"}
		case operationKey{"POST", "/webhooks/payment/{provider}"}:
			responses["413"] = map[string]any{"description": "Payload Too Large"}
		default:
			responses["204"] = map[string]any{"description": "No Content"}
		}
	}

	return map[string]any{
		"openapi": "3.1.0",
		"info": map[string]any{
			"title":   "Test",
			"version": "1.0.0",
		},
		"paths": paths,
		"components": map[string]any{
			"schemas": map[string]any{
				"handler.apiGoalRequest":      map[string]any{"type": "object"},
				"handler.apiGoalEntryRequest": map[string]any{"type": "object"},
				"handler.apiNameRequest":      map[string]any{"type": "object"},
			},
		},
	}
}

func addTestOperation(paths map[string]any, key operationKey) map[string]any {
	pathItem, ok := object(paths[key.Path])
	if !ok {
		pathItem = map[string]any{}
		paths[key.Path] = pathItem
	}
	method := strings.ToLower(key.Method)
	operation, ok := object(pathItem[method])
	if !ok {
		operation = map[string]any{
			"responses": map[string]any{
				"200": map[string]any{"description": "OK"},
			},
		}
		pathItem[method] = operation
	}
	return operation
}

func writeTestSpec(t *testing.T, spec map[string]any) (string, string) {
	t.Helper()

	dir := t.TempDir()
	jsonPath := filepath.Join(dir, "openapi.json")
	yamlPath := filepath.Join(dir, "openapi.yaml")
	if err := writeSpecs(spec, jsonPath, yamlPath); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(jsonPath); err != nil {
		t.Fatal(err)
	}
	return jsonPath, yamlPath
}

func normalizedMinimalSpec(t *testing.T) map[string]any {
	t.Helper()

	jsonPath, yamlPath := writeTestSpec(t, minimalSpec())
	if err := Normalize(jsonPath, yamlPath); err != nil {
		t.Fatal(err)
	}
	spec, err := readJSONSpec(jsonPath)
	if err != nil {
		t.Fatal(err)
	}

	return spec
}
