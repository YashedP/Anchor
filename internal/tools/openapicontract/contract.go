//nolint:err113,gochecknoglobals,wsl_v5,nlreturn // Contract failures and declarative policy tables favor direct diagnostics.
package openapicontract

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/pb33f/libopenapi"
	"gopkg.in/yaml.v3"
	sigsyaml "sigs.k8s.io/yaml"
)

const (
	sessionCookieScheme      = "SessionCookie"
	csrfTokenScheme          = "CSRFToken"
	bearerAPIKeyScheme       = "BearerAPIKey"
	generatedDocMode         = 0o644
	minParamAnnotationFields = 5
	minResponseCommentFields = 2
	httpStatusCodeLength     = 3
)

var (
	routePattern       = regexp.MustCompile(`\.(?:Handle|HandleFunc|HandleAPI|HandleAPIKey)\("([A-Z]+) ([^"]+)"`)
	apiKeyRoutePattern = regexp.MustCompile(`\.HandleAPIKey\("([A-Z]+) ([^"]+)"`)
	brunoURLVar        = regexp.MustCompile(`\{\{([^}]+)\}\}`)
	brunoAssertStatus  = regexp.MustCompile(`^res\.status:\s*eq\s*([0-9]{3})$`)
	brunoTestStatus    = regexp.MustCompile(`expect\s*\(\s*res\.status\s*\)\s*\.to\.equal\s*\(\s*([0-9]{3})\s*\)\s*;?`)
	brunoAssertBody    = regexp.MustCompile(`^res\.body(?:\b|\.|\[)`)
	brunoTestBody      = regexp.MustCompile(`expect\s*\(\s*res\.body(?:\b|\.|\[)`)
	routerLine         = regexp.MustCompile(`@Router\s+(\S+)\s+\[([A-Za-z]+)\]`)
	enumLine           = regexp.MustCompile(`Enums\(([^)]*)\)`)
)

type operationKey struct {
	Method string
	Path   string
}

type handlerContracts struct {
	MergePatches     []patchContract
	MultipartUploads []multipartContract
	ValidationEnums  []validationEnumContract
	ParameterEnums   []parameterEnumContract
	Responses        []responseContract
}

type patchContract struct {
	Operation operationKey
	Schema    string
}

type multipartContract struct {
	Operation operationKey
	Fields    []multipartFieldContract
}

type multipartFieldContract struct {
	Name     string
	Required bool
}

type validationEnumContract struct {
	Schema  string
	Field   string
	Values  []string
	IsArray bool
}

type parameterEnumContract struct {
	Operation operationKey
	Name      string
	In        string
	Values    []string
}

type responseContract struct {
	Operation operationKey
	Status    string
}

type brunoRequestContract struct {
	Operation         operationKey
	File              string
	Status            string
	HasBodyAssertions bool
}

type brunoCollection struct {
	Operations map[operationKey]struct{}
	Requests   []brunoRequestContract
}

var brunoOnlyOperations = map[operationKey]string{
	{"GET", "/docs/api/"}:             "200",
	{"GET", "/docs/api/doc.json"}:     "200",
	{"GET", "/docs/session/"}:         "200",
	{"GET", "/docs/session/doc.json"}: "200",
}

var brunoAssertionOptionalOperations = map[operationKey]struct{}{
	{"GET", "/auth/google"}:                                      {},
	{"GET", "/auth/google/callback"}:                             {},
	{"GET", "/auth/github"}:                                      {},
	{"GET", "/auth/github/callback"}:                             {},
	{"POST", "/webhooks/pushover/receipts/{delivery_public_id}"}: {},
}

// Normalize rewrites only the known Swag OpenAPI 3 generation gaps.
func Normalize(jsonPath, yamlPath, handlerDir string) error {
	spec, err := readJSONSpec(jsonPath)
	if err != nil {
		return err
	}

	contracts, err := discoverHandlerContracts(handlerDir)
	if err != nil {
		return err
	}

	if err := normalizeMergePatches(spec, contracts.MergePatches); err != nil {
		return err
	}
	if err := normalizeMultipartUploads(spec, contracts.MultipartUploads); err != nil {
		return err
	}
	if err := normalizeEmptyObjectRequestBodyOneOfs(spec); err != nil {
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

func normalizeEmptyObjectRequestBodyOneOfs(spec map[string]any) error {
	operations, err := specOperations(spec)
	if err != nil {
		return err
	}
	for key := range operations {
		operation, err := getOperation(spec, key)
		if err != nil {
			return err
		}
		requestBody, _ := object(operation["requestBody"])
		content, _ := object(requestBody["content"])
		for _, value := range content {
			media, _ := object(value)
			schema, _ := object(media["schema"])
			if !isEmptyObjectRefOneOf(schema) {
				continue
			}
			for _, candidate := range schema["oneOf"].([]any) { //nolint:forcetypeassert // Shape was verified above.
				item, _ := object(candidate)
				if _, ok := item["$ref"]; ok {
					media["schema"] = item

					break
				}
			}
		}
	}

	return nil
}

// GenerateAPIDocs derives the public API-key OpenAPI document from the full session document.
func GenerateAPIDocs(sessionJSON, sessionYAML, apiJSON, apiYAML string) error {
	sessionSpec, err := readJSONSpec(sessionJSON)
	if err != nil {
		return err
	}
	if err := verifyEquivalent(sessionSpec, sessionYAML); err != nil {
		return fmt.Errorf("session OpenAPI formats: %w", err)
	}
	apiSpec, err := cloneSpec(sessionSpec)
	if err != nil {
		return err
	}
	filterToBearerOperations(apiSpec)
	pruneUnreferencedSchemas(apiSpec)
	if err := writeSpecs(apiSpec, apiJSON, apiYAML); err != nil {
		return err
	}

	return nil
}

// Verify checks OpenAPI structure, project contracts, routes, and Bruno coverage.
func Verify(sessionJSON, sessionYAML, apiJSON, apiYAML, handlerDir, routesPath, brunoDir string) error {
	sessionSpec, err := readJSONSpec(sessionJSON)
	if err != nil {
		return err
	}
	apiSpec, err := readJSONSpec(apiJSON)
	if err != nil {
		return err
	}
	contracts, err := discoverHandlerContracts(handlerDir)
	if err != nil {
		return err
	}

	for _, item := range []struct {
		name     string
		jsonPath string
		yamlPath string
		spec     map[string]any
	}{
		{"session", sessionJSON, sessionYAML, sessionSpec},
		{"api", apiJSON, apiYAML, apiSpec},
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
	}

	if err := verifyContracts(sessionSpec, contracts); err != nil {
		return fmt.Errorf("session OpenAPI contracts: %w", err)
	}
	if err := verifyAPIDocs(sessionSpec, apiSpec, contracts); err != nil {
		return err
	}

	routes, err := parseRoutes(routesPath)
	if err != nil {
		return err
	}
	sessionOperations, err := specOperations(sessionSpec)
	if err != nil {
		return err
	}
	if err := compareOperationSets("routes", routes, "session OpenAPI", sessionOperations); err != nil {
		return err
	}
	apiKeyRoutes, err := parseAPIKeyRoutes(routesPath)
	if err != nil {
		return err
	}
	apiOperations, err := specOperations(apiSpec)
	if err != nil {
		return err
	}
	if err := compareOperationSets("API-key routes", apiKeyRoutes, "api OpenAPI", apiOperations); err != nil {
		return err
	}

	bruno, err := parseBruno(brunoDir)
	if err != nil {
		return err
	}
	expectedBruno := cloneOperationSet(routes)
	for operation := range brunoOnlyOperations {
		expectedBruno[operation] = struct{}{}
	}
	if err := compareOperationSets("expected Bruno", expectedBruno, "Bruno", bruno.Operations); err != nil {
		return err
	}
	if err := verifyBrunoResponseAssertions(sessionSpec, bruno.Requests); err != nil {
		return err
	}
	if err := verifyBrunoEnvironments(filepath.Join(brunoDir, "environments")); err != nil {
		return err
	}

	return nil
}

func filterToBearerOperations(spec map[string]any) {
	paths, ok := object(spec["paths"])
	if !ok {
		return
	}
	for path, value := range paths {
		pathItem, ok := object(value)
		if !ok {
			continue
		}
		for _, method := range []string{"get", "post", "put", "patch", "delete"} {
			operation, ok := object(pathItem[method])
			if ok && !operationHasBearerAPIKey(operation) {
				delete(pathItem, method)
			}
		}
		if len(pathItem) == 0 {
			delete(paths, path)
		}
	}
}

func pruneUnreferencedSchemas(spec map[string]any) {
	components, ok := object(spec["components"])
	if !ok {
		return
	}
	schemas, ok := object(components["schemas"])
	if !ok {
		return
	}

	used := map[string]struct{}{}
	queue := schemaRefs(spec["paths"])
	for len(queue) > 0 {
		name := queue[0]
		queue = queue[1:]
		if _, seen := used[name]; seen {
			continue
		}
		schema, ok := schemas[name]
		if !ok {
			continue
		}
		used[name] = struct{}{}
		queue = append(queue, schemaRefs(schema)...)
	}
	for name := range schemas {
		if _, ok := used[name]; !ok {
			delete(schemas, name)
		}
	}
}

func schemaRefs(value any) []string {
	var refs []string
	switch typed := value.(type) {
	case map[string]any:
		if ref, ok := typed["$ref"].(string); ok {
			if name, ok := strings.CutPrefix(ref, "#/components/schemas/"); ok {
				refs = append(refs, name)
			}
		}
		for _, child := range typed {
			refs = append(refs, schemaRefs(child)...)
		}
	case []any:
		for _, child := range typed {
			refs = append(refs, schemaRefs(child)...)
		}
	}

	return refs
}

func normalizeMergePatches(spec map[string]any, contracts []patchContract) error {
	for _, contract := range contracts {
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

func discoverHandlerContracts(handlerDir string) (handlerContracts, error) {
	var contracts handlerContracts

	err := filepath.WalkDir(handlerDir, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || filepath.Ext(path) != ".go" || strings.HasSuffix(path, "_test.go") {
			return nil
		}

		fileSet := token.NewFileSet()
		file, err := parser.ParseFile(fileSet, path, nil, parser.ParseComments)
		if err != nil {
			return fmt.Errorf("parse handler source %s: %w", path, err)
		}

		for _, declaration := range file.Decls {
			switch typed := declaration.(type) {
			case *ast.GenDecl:
				if err := discoverValidationEnumContracts(typed, &contracts); err != nil {
					return fmt.Errorf("%s: %w", path, err)
				}
			case *ast.FuncDecl:
				if err := discoverFunctionContracts(typed, &contracts); err != nil {
					return fmt.Errorf("%s: %w", typed.Name.Name, err)
				}
			}
		}

		return nil
	})
	if err != nil {
		return handlerContracts{}, fmt.Errorf("discover handler contracts: %w", err)
	}

	sortHandlerContracts(&contracts)

	return contracts, nil
}

func discoverValidationEnumContracts(declaration *ast.GenDecl, contracts *handlerContracts) error {
	if declaration.Tok != token.TYPE {
		return nil
	}
	for _, spec := range declaration.Specs {
		typeSpec, ok := spec.(*ast.TypeSpec)
		if !ok {
			continue
		}
		structType, ok := typeSpec.Type.(*ast.StructType)
		if !ok {
			continue
		}
		for _, field := range structType.Fields.List {
			if len(field.Names) == 0 || field.Tag == nil {
				continue
			}
			tagValue, err := strconv.Unquote(field.Tag.Value)
			if err != nil {
				return fmt.Errorf("%s.%s has invalid struct tag: %w", typeSpec.Name.Name, field.Names[0].Name, err)
			}
			tag := reflect.StructTag(tagValue)
			values, hasDive, ok := validationOneOfValues(tag.Get("validate"))
			if !ok {
				continue
			}
			if enumTag := tag.Get("enums"); enumTag != "" {
				enumValues := commaValues(enumTag)
				if !slices.Equal(enumValues, values) {
					return fmt.Errorf("%s.%s enums tag %v does not match validate oneof %v", typeSpec.Name.Name, field.Names[0].Name, enumValues, values)
				}
			}
			fieldName := jsonFieldName(tag.Get("json"))
			if fieldName == "" {
				continue
			}
			contracts.ValidationEnums = append(contracts.ValidationEnums, validationEnumContract{
				Schema:  "handler." + typeSpec.Name.Name,
				Field:   fieldName,
				Values:  values,
				IsArray: hasDive || isArrayType(field.Type),
			})
		}
	}

	return nil
}

func discoverFunctionContracts(function *ast.FuncDecl, contracts *handlerContracts) error {
	if err := discoverMergePatchFunctionContract(function, contracts); err != nil {
		return err
	}
	if function.Doc == nil {
		return nil
	}

	return discoverCommentContracts(function.Doc.List, contracts)
}

func discoverMergePatchFunctionContract(function *ast.FuncDecl, contracts *handlerContracts) error {
	if function.Body == nil {
		return nil
	}
	schema, usesMergePatch, err := mergePatchSchema(function)
	if err != nil {
		return err
	}
	if !usesMergePatch {
		return nil
	}
	operation, err := routerOperation(function)
	if err != nil {
		return err
	}
	if operation.Method != http.MethodPatch {
		return fmt.Errorf("merge patch handler must use @Router patch, got %s", operation.Method)
	}
	contracts.MergePatches = append(contracts.MergePatches, patchContract{
		Operation: operation,
		Schema:    schema,
	})

	return nil
}

func discoverCommentContracts(comments []*ast.Comment, contracts *handlerContracts) error {
	operation, hasRouter := routerOperationFromComments(comments)
	multipart := multipartCommentContracts{}
	for _, comment := range comments {
		text := cleanCommentText(comment.Text)
		fields := strings.Fields(text)
		if len(fields) == 0 {
			continue
		}
		if err := collectCommentContract(text, fields, operation, hasRouter, &multipart, contracts); err != nil {
			return err
		}
	}
	if err := validateMultipartCommentContract(multipart, hasRouter); err != nil {
		return err
	}
	if multipart.enabled() {
		contracts.MultipartUploads = append(contracts.MultipartUploads, multipartContract{
			Operation: operation,
			Fields:    multipart.fields,
		})
	}

	return nil
}

type multipartCommentContracts struct {
	hasAccept bool
	fields    []multipartFieldContract
}

func (contract multipartCommentContracts) enabled() bool {
	return contract.hasAccept || len(contract.fields) > 0
}

func collectCommentContract(text string, fields []string, operation operationKey, hasRouter bool, multipart *multipartCommentContracts, contracts *handlerContracts) error {
	switch fields[0] {
	case "@Accept":
		if len(fields) > 1 && fields[1] == "multipart/form-data" {
			multipart.hasAccept = true
		}
	case "@Param":
		if len(fields) < minParamAnnotationFields {
			return nil
		}
		return collectParamContract(text, fields, operation, hasRouter, multipart, contracts)
	case "@Success", "@Failure":
		if len(fields) < minResponseCommentFields {
			return nil
		}
		if !hasRouter {
			return errors.New("response annotation is missing @Router annotation")
		}
		for status := range strings.SplitSeq(fields[1], ",") {
			status = strings.TrimSpace(status)
			if len(status) == httpStatusCodeLength {
				contracts.Responses = append(contracts.Responses, responseContract{
					Operation: operation,
					Status:    status,
				})
			}
		}
	}

	return nil
}

func collectParamContract(text string, fields []string, operation operationKey, hasRouter bool, multipart *multipartCommentContracts, contracts *handlerContracts) error {
	name, in, typ, required := fields[1], fields[2], fields[3], fields[4]
	if enumValues, ok := commentEnumValues(text); ok {
		if !hasRouter {
			return errors.New("@Param enum is missing @Router annotation")
		}
		contracts.ParameterEnums = append(contracts.ParameterEnums, parameterEnumContract{
			Operation: operation,
			Name:      name,
			In:        in,
			Values:    enumValues,
		})
	}
	if in == "formData" && typ == "file" {
		multipart.fields = append(multipart.fields, multipartFieldContract{
			Name:     name,
			Required: required == "true",
		})
	}

	return nil
}

func validateMultipartCommentContract(contract multipartCommentContracts, hasRouter bool) error {
	if !contract.enabled() {
		return nil
	}
	if !hasRouter {
		return errors.New("multipart handler is missing @Router annotation")
	}
	if !contract.hasAccept {
		return errors.New("multipart file params require @Accept multipart/form-data")
	}
	if len(contract.fields) == 0 {
		return errors.New("@Accept multipart/form-data requires at least one formData file parameter")
	}

	return nil
}

func sortHandlerContracts(contracts *handlerContracts) {
	slices.SortFunc(contracts.MergePatches, func(left, right patchContract) int {
		return compareOperations(left.Operation, right.Operation)
	})
	slices.SortFunc(contracts.MultipartUploads, func(left, right multipartContract) int {
		return compareOperations(left.Operation, right.Operation)
	})
	for index := range contracts.MultipartUploads {
		slices.SortFunc(contracts.MultipartUploads[index].Fields, func(left, right multipartFieldContract) int {
			return strings.Compare(left.Name, right.Name)
		})
	}
	slices.SortFunc(contracts.ValidationEnums, func(left, right validationEnumContract) int {
		if left.Schema != right.Schema {
			return strings.Compare(left.Schema, right.Schema)
		}
		return strings.Compare(left.Field, right.Field)
	})
	slices.SortFunc(contracts.ParameterEnums, func(left, right parameterEnumContract) int {
		if diff := compareOperations(left.Operation, right.Operation); diff != 0 {
			return diff
		}
		if left.In != right.In {
			return strings.Compare(left.In, right.In)
		}
		return strings.Compare(left.Name, right.Name)
	})
	slices.SortFunc(contracts.Responses, func(left, right responseContract) int {
		if diff := compareOperations(left.Operation, right.Operation); diff != 0 {
			return diff
		}
		return strings.Compare(left.Status, right.Status)
	})
}

func compareOperations(left, right operationKey) int {
	if left.Path != right.Path {
		return strings.Compare(left.Path, right.Path)
	}

	return strings.Compare(left.Method, right.Method)
}

func validationOneOfValues(validateTag string) ([]string, bool, bool) {
	if validateTag == "" {
		return nil, false, false
	}
	var hasDive bool
	for rule := range strings.SplitSeq(validateTag, ",") {
		rule = strings.TrimSpace(rule)
		if rule == "dive" {
			hasDive = true
			continue
		}
		value, ok := strings.CutPrefix(rule, "oneof=")
		if !ok {
			continue
		}
		values := strings.Fields(value)
		return values, hasDive, len(values) > 0
	}

	return nil, hasDive, false
}

func commaValues(value string) []string {
	var values []string
	for part := range strings.SplitSeq(value, ",") {
		part = strings.TrimSpace(part)
		if part != "" {
			values = append(values, part)
		}
	}

	return values
}

func jsonFieldName(jsonTag string) string {
	name, _, _ := strings.Cut(jsonTag, ",")
	if name == "-" {
		return ""
	}

	return name
}

func isArrayType(expression ast.Expr) bool {
	_, ok := expression.(*ast.ArrayType)
	return ok
}

func routerOperationFromComments(comments []*ast.Comment) (operationKey, bool) {
	for _, comment := range comments {
		match := routerLine.FindStringSubmatch(comment.Text)
		if len(match) == 0 {
			continue
		}

		return operationKey{
			Method: strings.ToUpper(match[2]),
			Path:   canonicalPath(match[1]),
		}, true
	}

	return operationKey{}, false
}

func cleanCommentText(text string) string {
	text = strings.TrimSpace(text)
	text = strings.TrimPrefix(text, "//")
	text = strings.TrimPrefix(text, "/*")
	text = strings.TrimSuffix(text, "*/")

	return strings.TrimSpace(text)
}

func commentEnumValues(text string) ([]string, bool) {
	match := enumLine.FindStringSubmatch(text)
	if len(match) == 0 {
		return nil, false
	}

	return commaValues(match[1]), true
}

func mergePatchSchema(function *ast.FuncDecl) (string, bool, error) {
	var (
		found  bool
		schema string
	)

	ast.Inspect(function.Body, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}

		requestType, ok := mergePatchRequestType(call.Fun)
		if !ok {
			return true
		}

		found = true
		schema = requestType

		return false
	})

	if !found {
		return "", false, nil
	}

	if schema == "" {
		return "", true, errors.New("api.MergePatch request DTO type must be a handler-local identifier")
	}

	return "handler." + schema, true, nil
}

func mergePatchRequestType(expression ast.Expr) (string, bool) {
	indexList, ok := expression.(*ast.IndexListExpr)
	if !ok || len(indexList.Indices) != 2 || !isMergePatchSelector(indexList.X) {
		return "", false
	}

	identifier, ok := indexList.Indices[1].(*ast.Ident)
	if !ok {
		return "", true
	}

	return identifier.Name, true
}

func isMergePatchSelector(expression ast.Expr) bool {
	selector, ok := expression.(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != "MergePatch" {
		return false
	}

	identifier, ok := selector.X.(*ast.Ident)

	return ok && identifier.Name == "api"
}

func routerOperation(function *ast.FuncDecl) (operationKey, error) {
	if function.Doc == nil {
		return operationKey{}, errors.New("merge patch handler is missing @Router annotation")
	}

	for _, comment := range function.Doc.List {
		match := routerLine.FindStringSubmatch(comment.Text)
		if len(match) == 0 {
			continue
		}

		return operationKey{
			Method: strings.ToUpper(match[2]),
			Path:   canonicalPath(match[1]),
		}, nil
	}

	return operationKey{}, errors.New("merge patch handler is missing @Router annotation")
}

func normalizeMultipartUploads(spec map[string]any, contracts []multipartContract) error {
	for _, contract := range contracts {
		operation, err := getOperation(spec, contract.Operation)
		if err != nil {
			return err
		}
		requestBody, ok := object(operation["requestBody"])
		if !ok {
			return fmt.Errorf("%s %s multipart upload has no request body", contract.Operation.Method, contract.Operation.Path)
		}
		content, ok := object(requestBody["content"])
		if !ok {
			return fmt.Errorf("%s %s multipart upload has no request content", contract.Operation.Method, contract.Operation.Path)
		}
		correct := multipartMedia(contract.Fields)
		if len(content) == 1 && valuesEqual(content["multipart/form-data"], correct) {
			return fmt.Errorf("%s %s no longer needs multipart normalization; remove the obsolete transformation", contract.Operation.Method, contract.Operation.Path)
		}
		requestBody["content"] = map[string]any{"multipart/form-data": correct}
	}

	return nil
}

func multipartMedia(fields []multipartFieldContract) map[string]any {
	properties := make(map[string]any, len(fields))
	required := make([]any, 0, len(fields))
	for _, field := range fields {
		properties[field.Name] = map[string]any{
			"type":   "string",
			"format": "binary",
		}
		if field.Required {
			required = append(required, field.Name)
		}
	}
	schema := map[string]any{
		"type":       "object",
		"properties": properties,
	}
	if len(required) > 0 {
		schema["required"] = required
	}

	return map[string]any{"schema": schema}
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
			"description": "CSRF token returned by GET /v1/session.",
		},
		bearerAPIKeyScheme: map[string]any{
			"type":         "http",
			"scheme":       "bearer",
			"bearerFormat": "opaque",
			"description":  "Account-owned server-to-server API key.",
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
		requirements, ok := operation["security"].([]any)
		if !ok {
			continue
		}

		normalized := make([]any, 0, len(requirements))
		for _, value := range requirements {
			requirement, ok := object(value)
			if !ok {
				return fmt.Errorf("%s %s has invalid security requirements", key.Method, key.Path)
			}

			schemes := make(map[string]any, len(requirement))
			for combinedName, scopes := range requirement {
				for name := range strings.SplitSeq(combinedName, " && ") {
					name = strings.TrimSpace(name)
					if name == "" {
						return fmt.Errorf("%s %s has an empty security scheme", key.Method, key.Path)
					}
					schemes[name] = scopes
				}
			}
			normalized = append(normalized, schemes)
		}
		operation["security"] = normalized
	}

	return nil
}

func verifyContracts(spec map[string]any, contracts handlerContracts) error {
	if err := verifySecuritySchemes(spec); err != nil {
		return err
	}
	if err := verifyNoInternalTags(spec); err != nil {
		return err
	}
	if err := verifyNoEmptyObjectRequestBodyOneOf(spec); err != nil {
		return err
	}
	if err := verifyValidationEnums(spec, contracts.ValidationEnums); err != nil {
		return err
	}
	if err := verifyParameterEnums(spec, contracts.ParameterEnums); err != nil {
		return err
	}
	if err := verifyMergePatches(spec, contracts.MergePatches); err != nil {
		return err
	}
	if err := verifyMultipartUploads(spec, contracts.MultipartUploads); err != nil {
		return err
	}
	if err := verifyDocumentedResponses(spec, contracts.Responses); err != nil {
		return err
	}
	if err := verifyNoContentResponses(spec); err != nil {
		return err
	}
	if err := verifyStructuredErrorResponses(spec); err != nil {
		return err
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
		bearerAPIKeyScheme:  {"type": "http", "scheme": "bearer", "bearerFormat": "opaque"},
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

func verifyMergePatches(spec map[string]any, contracts []patchContract) error {
	for _, contract := range contracts {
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

func verifyNoEmptyObjectRequestBodyOneOf(spec map[string]any) error {
	operations, err := specOperations(spec)
	if err != nil {
		return err
	}
	for key := range operations {
		operation, err := getOperation(spec, key)
		if err != nil {
			return err
		}
		requestBody, ok := object(operation["requestBody"])
		if !ok {
			continue
		}
		content, ok := object(requestBody["content"])
		if !ok {
			continue
		}
		for mediaType, value := range content {
			media, ok := object(value)
			if !ok {
				continue
			}
			schema, ok := object(media["schema"])
			if !ok {
				continue
			}
			if isEmptyObjectRefOneOf(schema) {
				return fmt.Errorf("%s %s %s request body uses empty-object oneOf schema", key.Method, key.Path, mediaType)
			}
		}
	}

	return nil
}

func isEmptyObjectRefOneOf(schema map[string]any) bool {
	oneOf, ok := schema["oneOf"].([]any)
	if !ok || len(oneOf) != 2 {
		return false
	}

	var emptyObjectCount, refCount int
	for _, value := range oneOf {
		item, ok := object(value)
		if !ok {
			return false
		}
		if len(item) == 1 && item["type"] == "object" {
			emptyObjectCount++
		}
		if _, ok := item["$ref"]; ok {
			refCount++
		}
	}

	return emptyObjectCount == 1 && refCount == 1
}

func verifyValidationEnums(spec map[string]any, contracts []validationEnumContract) error {
	components, ok := object(spec["components"])
	if !ok {
		return errors.New("OpenAPI components are missing")
	}
	schemas, ok := object(components["schemas"])
	if !ok {
		return errors.New("OpenAPI schemas are missing")
	}
	for _, contract := range contracts {
		schema, ok := object(schemas[contract.Schema])
		if !ok {
			continue
		}
		properties, ok := object(schema["properties"])
		if !ok {
			return fmt.Errorf("%s properties are missing", contract.Schema)
		}
		property, ok := object(properties[contract.Field])
		if !ok {
			return fmt.Errorf("%s.%s schema is missing", contract.Schema, contract.Field)
		}
		enumSource := property
		if contract.IsArray {
			items, ok := object(property["items"])
			if !ok {
				return fmt.Errorf("%s.%s items schema is missing", contract.Schema, contract.Field)
			}
			enumSource = items
		}
		enum, ok := enumSource["enum"].([]any)
		if !ok {
			return fmt.Errorf("%s.%s enum is missing", contract.Schema, contract.Field)
		}
		if !enumEquals(enum, contract.Values) {
			return fmt.Errorf("%s.%s enum = %v, want %v", contract.Schema, contract.Field, enum, contract.Values)
		}
	}

	return nil
}

func verifyParameterEnums(spec map[string]any, contracts []parameterEnumContract) error {
	for _, contract := range contracts {
		operation, err := getOperation(spec, contract.Operation)
		if err != nil {
			return err
		}
		parameter, ok := operationParameter(operation, contract.Name, contract.In)
		if !ok {
			return fmt.Errorf("%s %s is missing %s parameter %s", contract.Operation.Method, contract.Operation.Path, contract.In, contract.Name)
		}
		schema, ok := object(parameter["schema"])
		if !ok {
			return fmt.Errorf("%s %s %s parameter %s schema is missing", contract.Operation.Method, contract.Operation.Path, contract.In, contract.Name)
		}
		enum, ok := schema["enum"].([]any)
		if !ok {
			return fmt.Errorf("%s %s %s parameter %s enum is missing", contract.Operation.Method, contract.Operation.Path, contract.In, contract.Name)
		}
		if !enumEquals(enum, contract.Values) {
			return fmt.Errorf("%s %s %s parameter %s enum = %v, want %v", contract.Operation.Method, contract.Operation.Path, contract.In, contract.Name, enum, contract.Values)
		}
	}

	return nil
}

func verifyParameterEnumsForPresentOperations(spec map[string]any, contracts []parameterEnumContract) error {
	operations, err := specOperations(spec)
	if err != nil {
		return err
	}
	for _, contract := range contracts {
		if _, ok := operations[contract.Operation]; !ok {
			continue
		}
		if err := verifyParameterEnums(spec, []parameterEnumContract{contract}); err != nil {
			return err
		}
	}

	return nil
}

func operationParameter(operation map[string]any, name, in string) (map[string]any, bool) {
	parameters, ok := operation["parameters"].([]any)
	if !ok {
		return nil, false
	}
	for _, value := range parameters {
		parameter, ok := object(value)
		if !ok {
			continue
		}
		if parameter["name"] == name && parameter["in"] == in {
			return parameter, true
		}
	}

	return nil, false
}

func verifyMultipartUploads(spec map[string]any, contracts []multipartContract) error {
	for _, contract := range contracts {
		operation, err := getOperation(spec, contract.Operation)
		if err != nil {
			return err
		}
		requestBody, _ := object(operation["requestBody"])
		content, _ := object(requestBody["content"])
		if len(content) != 1 {
			return fmt.Errorf("%s %s multipart upload must expose one request media type", contract.Operation.Method, contract.Operation.Path)
		}
		media, ok := object(content["multipart/form-data"])
		if !ok {
			return fmt.Errorf("%s %s multipart upload is missing multipart/form-data", contract.Operation.Method, contract.Operation.Path)
		}
		if !valuesEqual(media, multipartMedia(contract.Fields)) {
			return fmt.Errorf("%s %s multipart upload schema does not match source file parameters", contract.Operation.Method, contract.Operation.Path)
		}
	}

	return nil
}

func verifyDocumentedResponses(spec map[string]any, contracts []responseContract) error {
	for _, contract := range contracts {
		operation, err := getOperation(spec, contract.Operation)
		if err != nil {
			return err
		}
		responses, ok := object(operation["responses"])
		if !ok || responses[contract.Status] == nil {
			return fmt.Errorf("%s %s is missing documented response %s", contract.Operation.Method, contract.Operation.Path, contract.Status)
		}
	}

	return nil
}

func verifyNoContentResponses(spec map[string]any) error {
	operations, err := specOperations(spec)
	if err != nil {
		return err
	}
	for key := range operations {
		operation, err := getOperation(spec, key)
		if err != nil {
			return err
		}
		responses, ok := object(operation["responses"])
		if !ok {
			continue
		}
		response, ok := object(responses["204"])
		if !ok {
			continue
		}
		if _, hasContent := response["content"]; hasContent {
			return fmt.Errorf("%s %s response 204 must not have a body", key.Method, key.Path)
		}
	}

	return nil
}

func verifyStructuredErrorResponses(spec map[string]any) error {
	operations, err := specOperations(spec)
	if err != nil {
		return err
	}
	for key := range operations {
		operation, err := getOperation(spec, key)
		if err != nil {
			return err
		}
		responses, ok := object(operation["responses"])
		if !ok {
			continue
		}
		for status, value := range responses {
			if !strings.HasPrefix(status, "4") && !strings.HasPrefix(status, "5") {
				continue
			}
			response, ok := object(value)
			if !ok {
				continue
			}
			content, ok := object(response["content"])
			if !ok {
				continue
			}
			media, ok := object(content["application/json"])
			if !ok {
				continue
			}
			schema, ok := object(media["schema"])
			if !ok || schema["type"] == "string" {
				continue
			}
			if schema["$ref"] != "#/components/schemas/api.Problem" {
				return fmt.Errorf("%s %s response %s must use api.Problem for structured JSON errors", key.Method, key.Path, status)
			}
		}
	}

	return nil
}

func enumEquals(enum []any, values []string) bool {
	if len(enum) != len(values) {
		return false
	}
	for index, value := range values {
		if enum[index] != value {
			return false
		}
	}

	return true
}

func verifyAPIDocs(sessionSpec, apiSpec map[string]any, contracts handlerContracts) error {
	if err := verifySecuritySchemes(apiSpec); err != nil {
		return fmt.Errorf("api OpenAPI contracts: %w", err)
	}
	if err := verifyNoInternalTags(apiSpec); err != nil {
		return fmt.Errorf("api OpenAPI contracts: %w", err)
	}
	if err := verifyNoEmptyObjectRequestBodyOneOf(apiSpec); err != nil {
		return fmt.Errorf("api OpenAPI contracts: %w", err)
	}
	if err := verifyValidationEnums(apiSpec, contracts.ValidationEnums); err != nil {
		return fmt.Errorf("api OpenAPI contracts: %w", err)
	}
	if err := verifyParameterEnumsForPresentOperations(apiSpec, contracts.ParameterEnums); err != nil {
		return fmt.Errorf("api OpenAPI contracts: %w", err)
	}
	if err := verifyNoContentResponses(apiSpec); err != nil {
		return fmt.Errorf("api OpenAPI contracts: %w", err)
	}
	if err := verifyStructuredErrorResponses(apiSpec); err != nil {
		return fmt.Errorf("api OpenAPI contracts: %w", err)
	}
	sessionOperations, err := specOperations(sessionSpec)
	if err != nil {
		return err
	}
	apiOperations, err := specOperations(apiSpec)
	if err != nil {
		return err
	}
	expectedAPI := make(map[operationKey]struct{})
	for key := range sessionOperations {
		operation, err := getOperation(sessionSpec, key)
		if err != nil {
			return err
		}
		if operationHasBearerAPIKey(operation) {
			expectedAPI[key] = struct{}{}
		}
	}
	if err := compareOperationSets("session bearer OpenAPI", expectedAPI, "api OpenAPI", apiOperations); err != nil {
		return err
	}
	for key := range apiOperations {
		operation, err := getOperation(apiSpec, key)
		if err != nil {
			return err
		}
		if !operationHasBearerAPIKey(operation) {
			return fmt.Errorf("api OpenAPI operation %s %s is missing BearerAPIKey security", key.Method, key.Path)
		}
		if _, ok := sessionOperations[key]; !ok {
			return fmt.Errorf("api OpenAPI operation %s %s is absent from session OpenAPI", key.Method, key.Path)
		}
	}

	return nil
}

func verifyNoInternalTags(spec map[string]any) error {
	operations, err := specOperations(spec)
	if err != nil {
		return err
	}
	for key := range operations {
		operation, err := getOperation(spec, key)
		if err != nil {
			return err
		}
		if operationHasTag(operation, "internal") {
			return fmt.Errorf("%s %s uses removed internal Swagger tag", key.Method, key.Path)
		}
	}

	return nil
}

func operationHasTag(operation map[string]any, expected string) bool {
	tags, ok := operation["tags"].([]any)
	if !ok {
		return false
	}
	return slices.ContainsFunc(tags, func(tag any) bool {
		return tag == expected
	})
}

func operationHasBearerAPIKey(operation map[string]any) bool {
	requirements, ok := operation["security"].([]any)
	if !ok {
		return false
	}
	for _, value := range requirements {
		requirement, ok := object(value)
		if !ok {
			continue
		}
		if _, ok := requirement[bearerAPIKeyScheme]; ok {
			return true
		}
	}

	return false
}

func cloneSpec(spec map[string]any) (map[string]any, error) {
	data, err := json.Marshal(spec)
	if err != nil {
		return nil, fmt.Errorf("clone OpenAPI spec: %w", err)
	}
	var cloned map[string]any
	if err := json.Unmarshal(data, &cloned); err != nil {
		return nil, fmt.Errorf("clone OpenAPI spec: %w", err)
	}

	return cloned, nil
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
	for _, match := range apiKeyRoutePattern.FindAllStringSubmatch(string(data), -1) {
		key := operationKey{Method: match[1], Path: canonicalPath(match[2])}
		routes[key] = struct{}{}
	}
	if len(routes) == 0 {
		return nil, errors.New("no routes found")
	}

	return routes, nil
}

func parseAPIKeyRoutes(path string) (map[operationKey]struct{}, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read routes: %w", err)
	}

	routes := make(map[operationKey]struct{})
	for _, match := range apiKeyRoutePattern.FindAllStringSubmatch(string(data), -1) {
		key := operationKey{Method: match[1], Path: canonicalPath(match[2])}
		routes[key] = struct{}{}
	}
	if len(routes) == 0 {
		return nil, errors.New("no API-key routes found")
	}

	return routes, nil
}

func parseBruno(root string) (*brunoCollection, error) {
	collection := &brunoCollection{Operations: make(map[operationKey]struct{})}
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
		status, hasBodyAssertions, err := parseBrunoResponseAssertions(data)
		if err != nil {
			return fmt.Errorf("parse Bruno response assertions %s: %w", path, err)
		}

		relativePath, err := filepath.Rel(root, path)
		if err != nil {
			return fmt.Errorf("resolve Bruno request path %s: %w", path, err)
		}

		collection.Operations[key] = struct{}{}
		collection.Requests = append(collection.Requests, brunoRequestContract{
			Operation:         key,
			File:              filepath.ToSlash(relativePath),
			Status:            status,
			HasBodyAssertions: hasBodyAssertions,
		})

		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("parse Bruno collection: %w", err)
	}

	slices.SortFunc(collection.Requests, func(left, right brunoRequestContract) int {
		return strings.Compare(left.File, right.File)
	})

	return collection, nil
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
			"account_session_id":          "id",
			"api_key_id":                  "id",
			"goal_id":                     "id",
			"goal_step":                   "step",
			"automation_id":               "automation_id",
			"notification_id":             "notification_id",
			"notification_public_id":      "notification_public_id",
			"delivery_public_id":          "delivery_public_id",
			"email_challenge_id":          "id",
			"recent_email_challenge_id":   "id",
			"password_reset_challenge_id": "id",
			"email_change_challenge_id":   "id",
			"payment_provider":            "provider",
		}
		if alias, ok := aliases[name]; ok {
			name = alias
		}
		return "{" + name + "}"
	})

	return method, rawURL, true
}

func parseBrunoResponseAssertions(data []byte) (string, bool, error) {
	var statuses []string
	hasBodyAssertions := false
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if match := brunoAssertStatus.FindStringSubmatch(line); match != nil {
			statuses = append(statuses, match[1])
		} else if match := brunoTestStatus.FindStringSubmatch(line); match != nil {
			statuses = append(statuses, match[1])
		}
		if brunoAssertBody.MatchString(line) || brunoTestBody.MatchString(line) {
			hasBodyAssertions = true
		}
	}
	if err := scanner.Err(); err != nil {
		return "", false, fmt.Errorf("scan Bruno response assertions: %w", err)
	}
	if len(statuses) > 1 {
		return "", false, fmt.Errorf("found %d response status assertions, want exactly one", len(statuses))
	}
	if len(statuses) == 0 {
		return "", hasBodyAssertions, nil
	}

	return statuses[0], hasBodyAssertions, nil
}

func verifyBrunoResponseAssertions(spec map[string]any, requests []brunoRequestContract) error {
	for _, request := range requests {
		if request.Status == "" {
			if _, optional := brunoAssertionOptionalOperations[request.Operation]; optional {
				continue
			}

			return fmt.Errorf(
				"bruno request %s for %s %s must assert exactly one response status",
				request.File,
				request.Operation.Method,
				request.Operation.Path,
			)
		}

		if expectedStatus, brunoOnly := brunoOnlyOperations[request.Operation]; brunoOnly {
			if request.Status != expectedStatus {
				return fmt.Errorf(
					"bruno request %s asserts response %s for %s %s, want %s",
					request.File,
					request.Status,
					request.Operation.Method,
					request.Operation.Path,
					expectedStatus,
				)
			}

			continue
		}

		operation, err := getOperation(spec, request.Operation)
		if err != nil {
			return err
		}
		responses, ok := object(operation["responses"])
		if !ok {
			return fmt.Errorf("%s %s OpenAPI responses are missing", request.Operation.Method, request.Operation.Path)
		}
		response, ok := object(responses[request.Status])
		if !ok {
			return fmt.Errorf(
				"bruno request %s asserts undocumented response %s for %s %s",
				request.File,
				request.Status,
				request.Operation.Method,
				request.Operation.Path,
			)
		}
		if request.HasBodyAssertions && !responseHasContent(response) {
			return fmt.Errorf(
				"bruno request %s asserts a response body for bodyless response %s on %s %s",
				request.File,
				request.Status,
				request.Operation.Method,
				request.Operation.Path,
			)
		}
	}

	return nil
}

func responseHasContent(response map[string]any) bool {
	content, ok := object(response["content"])

	return ok && len(content) > 0
}

func verifyBrunoEnvironments(root string) error {
	requiredSecrets := []string{
		"password",
		"new_password",
		"csrf_token",
		"email_code",
		"recent_auth_email_code",
		"password_reset_code",
		"email_change_code",
		"api_key",
	}
	runtimeValues := []string{
		"csrf_token",
		"email_code",
		"recent_auth_email_code",
		"password_reset_code",
		"email_change_code",
		"email_challenge_id",
		"recent_email_challenge_id",
		"password_reset_challenge_id",
		"email_change_challenge_id",
		"api_key",
		"api_key_id",
		"account_session_id",
		"goal_id",
		"automation_id",
		"notification_id",
		"notification_public_id",
		"delivery_public_id",
		"response_token",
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
			if _, ok := values[name]; ok {
				return fmt.Errorf("bruno environment %s must not declare %s in both vars and vars:secret", entry.Name(), name)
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
				line = strings.TrimSuffix(line, ",")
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

	yamlData, err := sigsyaml.JSONToYAML(jsonData)
	if err != nil {
		return fmt.Errorf("convert JSON to YAML: %w", err)
	}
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
	switch path {
	case "/docs":
		return "/docs/api/"
	case "/docs/api":
		return "/docs/api/"
	case "/docs/session":
		return "/docs/session/"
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

func object(value any) (map[string]any, bool) {
	object, ok := value.(map[string]any)
	return object, ok
}

func valuesEqual(left, right any) bool {
	leftJSON, leftErr := json.Marshal(left)
	rightJSON, rightErr := json.Marshal(right)
	return leftErr == nil && rightErr == nil && bytes.Equal(leftJSON, rightJSON)
}
