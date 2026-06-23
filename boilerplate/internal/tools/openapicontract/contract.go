//nolint:err113,gochecknoglobals,wsl_v5,nlreturn // Contract failures and declarative policy tables favor direct diagnostics.
package openapicontract

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/pb33f/libopenapi"
	"gopkg.in/yaml.v3"
)

const (
	sessionCookieScheme = "SessionCookie"
	csrfTokenScheme     = "CSRFToken"
	yamlIndent          = 2
	generatedDocMode    = 0o644
)

var (
	routePattern = regexp.MustCompile(`mux\.HandleFunc\("([A-Z]+) ([^"]+)"`)
	brunoURLVar  = regexp.MustCompile(`\{\{([^}]+)\}\}`)
)

type operationKey struct {
	Method string
	Path   string
}

type patchContract struct {
	Operation operationKey
	Schema    string
}

var patchContracts = []patchContract{
	{operationKey{"PATCH", "/api/v1/goals/{id}"}, "handler.apiGoalRequest"},
	{operationKey{"PATCH", "/api/v1/goals/{id}/entries/{step}"}, "handler.apiGoalEntryRequest"},
	{operationKey{"PATCH", "/api/v1/profile/name"}, "handler.apiNameRequest"},
}

var securityContracts = map[operationKey][]string{
	{"POST", "/api/v1/auth/magic-link"}:                    {csrfTokenScheme},
	{"POST", "/api/v1/auth/login-attempts/{id}/complete"}:  {csrfTokenScheme},
	{"POST", "/api/v1/auth/password"}:                      {csrfTokenScheme},
	{"POST", "/api/v1/auth/logout"}:                        {sessionCookieScheme, csrfTokenScheme},
	{"POST", "/api/v1/auth/onboarding"}:                    {sessionCookieScheme, csrfTokenScheme},
	{"POST", "/api/v1/auth/forgot-password"}:               {csrfTokenScheme},
	{"POST", "/api/v1/auth/reset-password"}:                {csrfTokenScheme},
	{"PATCH", "/api/v1/profile/name"}:                      {sessionCookieScheme, csrfTokenScheme},
	{"PATCH", "/api/v1/account/email"}:                     {sessionCookieScheme, csrfTokenScheme},
	{"POST", "/api/v1/account/password"}:                   {sessionCookieScheme, csrfTokenScheme},
	{"POST", "/api/v1/account/password/set"}:               {sessionCookieScheme, csrfTokenScheme},
	{"DELETE", "/api/v1/account/password"}:                 {sessionCookieScheme, csrfTokenScheme},
	{"POST", "/api/v1/account/avatar"}:                     {sessionCookieScheme, csrfTokenScheme},
	{"DELETE", "/api/v1/account/avatar"}:                   {sessionCookieScheme, csrfTokenScheme},
	{"DELETE", "/api/v1/account"}:                          {sessionCookieScheme, csrfTokenScheme},
	{"GET", "/api/v1/billing/subscription"}:                {sessionCookieScheme},
	{"POST", "/api/v1/billing/checkout"}:                   {sessionCookieScheme, csrfTokenScheme},
	{"GET", "/api/v1/billing/portal"}:                      {sessionCookieScheme},
	{"GET", "/api/v1/goals"}:                               {sessionCookieScheme},
	{"POST", "/api/v1/goals"}:                              {sessionCookieScheme, csrfTokenScheme},
	{"GET", "/api/v1/goals/{id}"}:                          {sessionCookieScheme},
	{"PATCH", "/api/v1/goals/{id}"}:                        {sessionCookieScheme, csrfTokenScheme},
	{"DELETE", "/api/v1/goals/{id}"}:                       {sessionCookieScheme, csrfTokenScheme},
	{"POST", "/api/v1/goals/{id}/entries/{step}/complete"}: {sessionCookieScheme, csrfTokenScheme},
	{"PATCH", "/api/v1/goals/{id}/entries/{step}"}:         {sessionCookieScheme, csrfTokenScheme},
	{"DELETE", "/api/v1/goals/{id}/entries/{step}"}:        {sessionCookieScheme, csrfTokenScheme},
	{"POST", "/api/v1/newsletter/subscribe"}:               {csrfTokenScheme},
}

var brunoOnlyOperations = map[operationKey]struct{}{
	{"GET", "/docs/"}:         {},
	{"GET", "/docs/doc.json"}: {},
}

// Normalize rewrites only the known Swag OpenAPI 3 generation gaps.
func Normalize(jsonPath, yamlPath string) error {
	spec, err := readJSONSpec(jsonPath)
	if err != nil {
		return err
	}

	if err := normalizeMergePatches(spec); err != nil {
		return err
	}
	if err := normalizeAvatarUpload(spec); err != nil {
		return err
	}
	if err := normalizeSecurity(spec); err != nil {
		return err
	}
	if err := writeSpecs(spec, jsonPath, yamlPath); err != nil {
		return err
	}

	return nil
}

// Verify checks OpenAPI structure, project contracts, routes, and Bruno coverage.
func Verify(publicJSON, publicYAML, internalJSON, internalYAML, routesPath, brunoDir string) error {
	publicSpec, err := readJSONSpec(publicJSON)
	if err != nil {
		return err
	}
	internalSpec, err := readJSONSpec(internalJSON)
	if err != nil {
		return err
	}

	for _, item := range []struct {
		name     string
		jsonPath string
		yamlPath string
		spec     map[string]any
	}{
		{"public", publicJSON, publicYAML, publicSpec},
		{"internal", internalJSON, internalYAML, internalSpec},
	} {
		if err := verifyOpenAPIDocument(item.jsonPath); err != nil {
			return fmt.Errorf("%s OpenAPI JSON: %w", item.name, err)
		}
		if err := verifyOpenAPIDocument(item.yamlPath); err != nil {
			return fmt.Errorf("%s OpenAPI YAML: %w", item.name, err)
		}
		if err := verifyEquivalent(item.spec, item.yamlPath); err != nil {
			return fmt.Errorf("%s OpenAPI formats: %w", item.name, err)
		}
		if err := verifyContracts(item.spec); err != nil {
			return fmt.Errorf("%s OpenAPI contracts: %w", item.name, err)
		}
	}

	if err := verifyPublicFiltering(publicSpec, internalSpec); err != nil {
		return err
	}

	routes, err := parseRoutes(routesPath)
	if err != nil {
		return err
	}
	internalOperations, err := specOperations(internalSpec)
	if err != nil {
		return err
	}
	if err := compareOperationSets("routes", routes, "internal OpenAPI", internalOperations); err != nil {
		return err
	}

	brunoOperations, err := parseBruno(brunoDir)
	if err != nil {
		return err
	}
	expectedBruno := cloneOperationSet(routes)
	for operation := range brunoOnlyOperations {
		expectedBruno[operation] = struct{}{}
	}
	if err := compareOperationSets("expected Bruno", expectedBruno, "Bruno", brunoOperations); err != nil {
		return err
	}
	if err := verifyBrunoEnvironments(filepath.Join(brunoDir, "environments")); err != nil {
		return err
	}

	return nil
}

func normalizeMergePatches(spec map[string]any) error {
	for _, contract := range patchContracts {
		operation, err := getOperation(spec, contract.Operation)
		if err != nil {
			return err
		}
		if !schemaExists(spec, contract.Schema) {
			return fmt.Errorf("missing schema %q", contract.Schema)
		}

		requestBody, ok := object(operation["requestBody"])
		if !ok {
			return fmt.Errorf("%s %s has no request body", contract.Operation.Method, contract.Operation.Path)
		}
		content, ok := object(requestBody["content"])
		if !ok {
			return fmt.Errorf("%s %s has no request content", contract.Operation.Method, contract.Operation.Path)
		}

		correct := map[string]any{
			"schema": map[string]any{
				"$ref": "#/components/schemas/" + contract.Schema,
			},
		}
		if len(content) == 1 && valuesEqual(content["application/merge-patch+json"], correct) {
			return fmt.Errorf("%s %s no longer needs merge-patch normalization; remove the obsolete transformation", contract.Operation.Method, contract.Operation.Path)
		}
		requestBody["content"] = map[string]any{"application/merge-patch+json": correct}
	}

	return nil
}

func normalizeAvatarUpload(spec map[string]any) error {
	key := operationKey{"POST", "/api/v1/account/avatar"}
	operation, err := getOperation(spec, key)
	if err != nil {
		return err
	}
	requestBody, ok := object(operation["requestBody"])
	if !ok {
		return errors.New("avatar upload has no request body")
	}

	correct := map[string]any{
		"schema": map[string]any{
			"type":     "object",
			"required": []any{"avatar"},
			"properties": map[string]any{
				"avatar": map[string]any{
					"type":   "string",
					"format": "binary",
				},
			},
		},
	}
	content, ok := object(requestBody["content"])
	if !ok {
		return errors.New("avatar upload has no request content")
	}
	if len(content) == 1 && valuesEqual(content["multipart/form-data"], correct) {
		return errors.New("avatar upload no longer needs multipart normalization; remove the obsolete transformation")
	}
	requestBody["content"] = map[string]any{"multipart/form-data": correct}

	return nil
}

func normalizeSecurity(spec map[string]any) error {
	components, ok := object(spec["components"])
	if !ok {
		return errors.New("OpenAPI components are missing")
	}
	components["securitySchemes"] = map[string]any{
		sessionCookieScheme: map[string]any{
			"type":        "apiKey",
			"in":          "cookie",
			"name":        "session_id",
			"description": "Opaque browser session cookie.",
		},
		csrfTokenScheme: map[string]any{
			"type":        "apiKey",
			"in":          "header",
			"name":        "X-CSRF-Token",
			"description": "CSRF token returned by GET /api/v1/session.",
		},
	}

	operations, err := specOperations(spec)
	if err != nil {
		return err
	}
	for key := range operations {
		operation, err := getOperation(spec, key)
		if err != nil {
			return err
		}
		requirements, protected := securityContracts[key]
		if !protected {
			delete(operation, "security")
			continue
		}

		requirement := make(map[string]any, len(requirements))
		for _, name := range requirements {
			requirement[name] = []any{}
		}
		operation["security"] = []any{requirement}
	}

	return nil
}

func verifyContracts(spec map[string]any) error {
	if err := verifySecuritySchemes(spec); err != nil {
		return err
	}
	if err := verifySecurityRequirements(spec); err != nil {
		return err
	}
	if err := verifyMergePatches(spec); err != nil {
		return err
	}
	if err := verifyAvatarUpload(spec); err != nil {
		return err
	}

	for _, check := range []struct {
		key              operationKey
		status           string
		requireNoContent bool
	}{
		{operationKey{"DELETE", "/api/v1/account/avatar"}, "204", true},
		{operationKey{"DELETE", "/api/v1/account/password"}, "204", true},
		{operationKey{"DELETE", "/api/v1/goals/{id}/entries/{step}"}, "204", true},
		{operationKey{"GET", "/api/v1/billing/portal"}, "422", false},
		{operationKey{"POST", "/webhooks/payment/{provider}"}, "413", false},
	} {
		operation, err := getOperation(spec, check.key)
		if err != nil {
			// Internal-only operations are intentionally absent from the public spec.
			if check.key.Path == "/webhooks/payment/{provider}" {
				continue
			}
			return err
		}
		responses, ok := object(operation["responses"])
		if !ok || responses[check.status] == nil {
			return fmt.Errorf("%s %s is missing response %s", check.key.Method, check.key.Path, check.status)
		}
		if check.requireNoContent {
			response, ok := object(responses[check.status])
			if !ok {
				return fmt.Errorf("%s %s response %s is invalid", check.key.Method, check.key.Path, check.status)
			}
			if _, hasContent := response["content"]; hasContent {
				return fmt.Errorf("%s %s response %s must not have a body", check.key.Method, check.key.Path, check.status)
			}
		}
	}

	for _, key := range []operationKey{
		{"POST", "/api/v1/billing/checkout"},
		{"GET", "/api/v1/billing/portal"},
	} {
		operation, err := getOperation(spec, key)
		if err != nil {
			return err
		}
		responses, _ := object(operation["responses"])
		if responses["503"] != nil {
			return fmt.Errorf("%s %s must not publish development-only response 503", key.Method, key.Path)
		}
	}

	return nil
}

func verifySecuritySchemes(spec map[string]any) error {
	components, ok := object(spec["components"])
	if !ok {
		return errors.New("OpenAPI components are missing")
	}
	schemes, ok := object(components["securitySchemes"])
	if !ok {
		return errors.New("security schemes are missing")
	}

	expected := map[string]map[string]string{
		sessionCookieScheme: {"type": "apiKey", "in": "cookie", "name": "session_id"},
		csrfTokenScheme:     {"type": "apiKey", "in": "header", "name": "X-CSRF-Token"},
	}
	for name, fields := range expected {
		scheme, ok := object(schemes[name])
		if !ok {
			return fmt.Errorf("security scheme %s is missing", name)
		}
		for field, value := range fields {
			if scheme[field] != value {
				return fmt.Errorf("security scheme %s has invalid %s", name, field)
			}
		}
	}

	return nil
}

func verifySecurityRequirements(spec map[string]any) error {
	operations, err := specOperations(spec)
	if err != nil {
		return err
	}
	for key := range operations {
		operation, err := getOperation(spec, key)
		if err != nil {
			return err
		}
		expected := securityContracts[key]
		actual, present := operation["security"]
		if len(expected) == 0 {
			if present {
				return fmt.Errorf("%s %s unexpectedly declares security", key.Method, key.Path)
			}
			continue
		}

		requirements, ok := actual.([]any)
		if !ok || len(requirements) != 1 {
			return fmt.Errorf("%s %s must have one AND security requirement", key.Method, key.Path)
		}
		requirement, ok := object(requirements[0])
		if !ok || len(requirement) != len(expected) {
			return fmt.Errorf("%s %s has incorrect security requirements", key.Method, key.Path)
		}
		for _, name := range expected {
			if _, ok := requirement[name]; !ok {
				return fmt.Errorf("%s %s is missing security requirement %s", key.Method, key.Path, name)
			}
		}
	}

	return nil
}

func verifyMergePatches(spec map[string]any) error {
	for _, contract := range patchContracts {
		operation, err := getOperation(spec, contract.Operation)
		if err != nil {
			return err
		}
		requestBody, _ := object(operation["requestBody"])
		content, _ := object(requestBody["content"])
		if len(content) != 1 {
			return fmt.Errorf("%s %s must expose one request media type", contract.Operation.Method, contract.Operation.Path)
		}
		media, ok := object(content["application/merge-patch+json"])
		if !ok {
			return fmt.Errorf("%s %s is missing merge-patch media type", contract.Operation.Method, contract.Operation.Path)
		}
		schema, ok := object(media["schema"])
		if !ok || schema["$ref"] != "#/components/schemas/"+contract.Schema {
			return fmt.Errorf("%s %s has incorrect merge-patch schema", contract.Operation.Method, contract.Operation.Path)
		}
	}

	return nil
}

func verifyAvatarUpload(spec map[string]any) error {
	operation, err := getOperation(spec, operationKey{"POST", "/api/v1/account/avatar"})
	if err != nil {
		return err
	}
	requestBody, _ := object(operation["requestBody"])
	content, _ := object(requestBody["content"])
	if len(content) != 1 {
		return errors.New("avatar upload must expose one request media type")
	}
	media, ok := object(content["multipart/form-data"])
	if !ok {
		return errors.New("avatar upload is missing multipart/form-data")
	}
	schema, _ := object(media["schema"])
	properties, _ := object(schema["properties"])
	avatar, _ := object(properties["avatar"])
	if schema["type"] != "object" || avatar["type"] != "string" || avatar["format"] != "binary" {
		return errors.New("avatar upload schema must contain binary avatar field")
	}
	required, ok := schema["required"].([]any)
	if !ok || len(required) != 1 || required[0] != "avatar" {
		return errors.New("avatar upload must require avatar")
	}

	return nil
}

func verifyPublicFiltering(publicSpec, internalSpec map[string]any) error {
	publicOperations, err := specOperations(publicSpec)
	if err != nil {
		return err
	}
	internalOperations, err := specOperations(internalSpec)
	if err != nil {
		return err
	}
	for key := range publicOperations {
		if _, ok := internalOperations[key]; !ok {
			return fmt.Errorf("public OpenAPI operation %s %s is absent from internal OpenAPI", key.Method, key.Path)
		}
		operation, err := getOperation(publicSpec, key)
		if err != nil {
			return err
		}
		if hasTag(operation, "internal") {
			return fmt.Errorf("public OpenAPI exposes internal operation %s %s", key.Method, key.Path)
		}
	}
	for key := range internalOperations {
		operation, err := getOperation(internalSpec, key)
		if err != nil {
			return err
		}
		_, public := publicOperations[key]
		if hasTag(operation, "internal") == public {
			return fmt.Errorf("public/internal filtering mismatch for %s %s", key.Method, key.Path)
		}
	}

	return nil
}

func verifyOpenAPIDocument(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	document, err := libopenapi.NewDocument(data)
	if err != nil {
		return fmt.Errorf("parse document: %w", err)
	}
	defer document.Release()
	if document.GetVersion() != "3.1.0" {
		return fmt.Errorf("version is %q, want 3.1.0", document.GetVersion())
	}
	if _, err := document.BuildV3Model(); err != nil {
		return fmt.Errorf("build OpenAPI model: %w", err)
	}

	return nil
}

func verifyEquivalent(jsonSpec map[string]any, yamlPath string) error {
	data, err := os.ReadFile(yamlPath)
	if err != nil {
		return fmt.Errorf("read %s: %w", yamlPath, err)
	}
	var yamlSpec map[string]any
	if err := yaml.Unmarshal(data, &yamlSpec); err != nil {
		return fmt.Errorf("decode %s: %w", yamlPath, err)
	}
	if !valuesEqual(jsonSpec, yamlSpec) {
		return errors.New("JSON and YAML specifications differ")
	}

	return nil
}

func parseRoutes(path string) (map[operationKey]struct{}, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read routes: %w", err)
	}
	routes := make(map[operationKey]struct{})
	for _, match := range routePattern.FindAllStringSubmatch(string(data), -1) {
		key := operationKey{Method: match[1], Path: canonicalPath(match[2])}
		routes[key] = struct{}{}
	}
	if len(routes) == 0 {
		return nil, errors.New("no routes found")
	}

	return routes, nil
}

func parseBruno(root string) (map[operationKey]struct{}, error) {
	operations := make(map[operationKey]struct{})
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || filepath.Ext(path) != ".bru" || strings.Contains(path, string(filepath.Separator)+"environments"+string(filepath.Separator)) {
			return nil
		}
		data, err := os.ReadFile(path) //nolint:gosec // Paths come from the repository-controlled Bruno directory.
		if err != nil {
			return fmt.Errorf("read Bruno request %s: %w", path, err)
		}
		method, requestPath, ok := parseBrunoRequest(data)
		if !ok {
			return nil
		}
		key := operationKey{Method: method, Path: canonicalPath(requestPath)}
		if _, duplicate := operations[key]; duplicate {
			return fmt.Errorf("duplicate Bruno request for %s %s", key.Method, key.Path)
		}
		operations[key] = struct{}{}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("parse Bruno collection: %w", err)
	}

	return operations, nil
}

func parseBrunoRequest(data []byte) (string, string, bool) {
	var method, rawURL string
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[1] == "{" {
			candidate := strings.ToUpper(fields[0])
			if slices.Contains([]string{"GET", "POST", "PUT", "PATCH", "DELETE"}, candidate) {
				method = candidate
			}
		}
		if value, ok := strings.CutPrefix(line, "url:"); ok {
			rawURL = strings.TrimSpace(value)
		}
	}
	if method == "" || rawURL == "" {
		return "", "", false
	}
	rawURL = strings.TrimPrefix(rawURL, "{{base_url}}")
	if query := strings.IndexByte(rawURL, '?'); query >= 0 {
		rawURL = rawURL[:query]
	}
	rawURL = brunoURLVar.ReplaceAllStringFunc(rawURL, func(value string) string {
		name := strings.TrimSuffix(strings.TrimPrefix(value, "{{"), "}}")
		aliases := map[string]string{
			"blog_slug":             "slug",
			"blog_tag":              "tag",
			"docs_page":             "path",
			"email_change_token":    "token",
			"forgot_password_token": "token",
			"goal_id":               "id",
			"goal_step":             "step",
			"legal_page":            "page",
			"login_attempt_id":      "id",
			"magic_link_token":      "token",
			"payment_provider":      "provider",
		}
		if alias, ok := aliases[name]; ok {
			name = alias
		}
		return "{" + name + "}"
	})

	return method, rawURL, true
}

func verifyBrunoEnvironments(root string) error {
	requiredSecrets := []string{
		"password",
		"new_password",
		"csrf_token",
		"magic_link_token",
		"login_attempt_id",
		"forgot_password_token",
		"email_change_token",
	}
	runtimeValues := []string{
		"csrf_token",
		"magic_link_token",
		"login_attempt_id",
		"forgot_password_token",
		"email_change_token",
		"goal_id",
	}

	entries, err := os.ReadDir(root)
	if err != nil {
		return fmt.Errorf("read Bruno environments: %w", err)
	}
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".bru" {
			continue
		}
		path := filepath.Join(root, entry.Name())
		data, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("read Bruno environment %s: %w", entry.Name(), err)
		}
		values, secrets := parseBrunoEnvironment(data)
		for _, name := range requiredSecrets {
			if _, ok := secrets[name]; !ok {
				return fmt.Errorf("bruno environment %s must mark %s secret", entry.Name(), name)
			}
		}
		for _, name := range runtimeValues {
			if strings.TrimSpace(values[name]) != "" {
				return fmt.Errorf("bruno environment %s contains runtime value %s", entry.Name(), name)
			}
		}
	}

	return nil
}

func parseBrunoEnvironment(data []byte) (map[string]string, map[string]struct{}) {
	values := make(map[string]string)
	secrets := make(map[string]struct{})
	section := ""
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		switch line {
		case "vars {":
			section = "vars"
			continue
		case "vars:secret [":
			section = "secrets"
			continue
		case "}", "]":
			section = ""
			continue
		}
		switch section {
		case "vars":
			name, value, ok := strings.Cut(line, ":")
			if ok {
				values[strings.TrimSpace(name)] = strings.TrimSpace(value)
			}
		case "secrets":
			if line != "" {
				secrets[line] = struct{}{}
			}
		}
	}

	return values, secrets
}

func specOperations(spec map[string]any) (map[operationKey]struct{}, error) {
	paths, ok := object(spec["paths"])
	if !ok {
		return nil, errors.New("OpenAPI paths are missing")
	}
	operations := make(map[operationKey]struct{})
	for path, value := range paths {
		pathItem, ok := object(value)
		if !ok {
			continue
		}
		for _, method := range []string{"get", "post", "put", "patch", "delete"} {
			if pathItem[method] != nil {
				operations[operationKey{Method: strings.ToUpper(method), Path: canonicalPath(path)}] = struct{}{}
			}
		}
	}

	return operations, nil
}

func getOperation(spec map[string]any, key operationKey) (map[string]any, error) {
	paths, ok := object(spec["paths"])
	if !ok {
		return nil, errors.New("OpenAPI paths are missing")
	}
	pathItem, ok := object(paths[key.Path])
	if !ok {
		return nil, fmt.Errorf("missing path %s", key.Path)
	}
	operation, ok := object(pathItem[strings.ToLower(key.Method)])
	if !ok {
		return nil, fmt.Errorf("missing operation %s %s", key.Method, key.Path)
	}

	return operation, nil
}

func readJSONSpec(path string) (map[string]any, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	var spec map[string]any
	if err := json.Unmarshal(data, &spec); err != nil {
		return nil, fmt.Errorf("decode %s: %w", path, err)
	}

	return spec, nil
}

func writeSpecs(spec map[string]any, jsonPath, yamlPath string) error {
	jsonData, err := json.MarshalIndent(spec, "", "    ")
	if err != nil {
		return fmt.Errorf("encode JSON: %w", err)
	}
	jsonData = append(jsonData, '\n')
	if err := os.WriteFile(jsonPath, jsonData, generatedDocMode); err != nil {
		return fmt.Errorf("write %s: %w", jsonPath, err)
	}

	var yamlBuffer bytes.Buffer
	yamlEncoder := yaml.NewEncoder(&yamlBuffer)
	yamlEncoder.SetIndent(yamlIndent)
	if err := yamlEncoder.Encode(spec); err != nil {
		return fmt.Errorf("encode YAML: %w", err)
	}
	if err := yamlEncoder.Close(); err != nil {
		return fmt.Errorf("close YAML encoder: %w", err)
	}
	yamlData := yamlBuffer.Bytes()
	if err := os.WriteFile(yamlPath, yamlData, generatedDocMode); err != nil {
		return fmt.Errorf("write %s: %w", yamlPath, err)
	}

	return nil
}

func compareOperationSets(leftName string, left map[operationKey]struct{}, rightName string, right map[operationKey]struct{}) error {
	var differences []string
	for key := range left {
		if _, ok := right[key]; !ok {
			differences = append(differences, fmt.Sprintf("%s %s missing from %s", key.Method, key.Path, rightName))
		}
	}
	for key := range right {
		if _, ok := left[key]; !ok {
			differences = append(differences, fmt.Sprintf("%s %s missing from %s", key.Method, key.Path, leftName))
		}
	}
	if len(differences) == 0 {
		return nil
	}
	slices.Sort(differences)

	return errors.New(strings.Join(differences, "; "))
}

func cloneOperationSet(source map[operationKey]struct{}) map[operationKey]struct{} {
	cloned := make(map[operationKey]struct{}, len(source))
	for key := range source {
		cloned[key] = struct{}{}
	}
	return cloned
}

func canonicalPath(path string) string {
	if path == "/docs" {
		return "/docs/"
	}
	path = strings.ReplaceAll(path, "{path...}", "{path}")
	return path
}

func schemaExists(spec map[string]any, name string) bool {
	components, ok := object(spec["components"])
	if !ok {
		return false
	}
	schemas, ok := object(components["schemas"])
	if !ok {
		return false
	}
	return schemas[name] != nil
}

func hasTag(operation map[string]any, expected string) bool {
	tags, ok := operation["tags"].([]any)
	if !ok {
		return false
	}
	return slices.ContainsFunc(tags, func(tag any) bool {
		return tag == expected
	})
}

func object(value any) (map[string]any, bool) {
	object, ok := value.(map[string]any)
	return object, ok
}

func valuesEqual(left, right any) bool {
	leftJSON, leftErr := json.Marshal(left)
	rightJSON, rightErr := json.Marshal(right)
	return leftErr == nil && rightErr == nil && bytes.Equal(leftJSON, rightJSON)
}
