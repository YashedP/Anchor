package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	jsonpatch "github.com/evanphx/json-patch/v5"
)

var (
	ErrRequestBodyRequired = errors.New("request body is required")
	ErrInvalidContentType  = errors.New("invalid content type")
	ErrMultipleJSONObjects = errors.New("request body must contain a single JSON object")
	ErrRequestBodyTooLarge = errors.New("request body too large")
)

const (
	invalidMergePatchDetail = "Request body must be a valid JSON merge patch."
	maxJSONBodyBytes        = 1 << 20
)

func decodeJSON(r *http.Request, dst any) error {
	if r.Body == nil {
		return ErrRequestBodyRequired
	}

	contentType := r.Header.Get("Content-Type")
	if contentType != "" {
		mediaType := strings.ToLower(strings.TrimSpace(strings.Split(contentType, ";")[0]))
		if mediaType != JSONContentType {
			return fmt.Errorf("%w: must be %s", ErrInvalidContentType, JSONContentType)
		}
	}

	decoder := json.NewDecoder(io.LimitReader(r.Body, maxJSONBodyBytes))
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(dst); err != nil {
		return fmt.Errorf("decode json request body: %w", err)
	}

	if decoder.Decode(&struct{}{}) != io.EOF {
		return ErrMultipleJSONObjects
	}

	return nil
}

func DecodeJSON(r *http.Request, dst any) error {
	if err := decodeJSON(r, dst); err != nil {
		return BadRequest("Invalid JSON")
	}

	return nil
}

// MergePatchFieldSet identifies top-level fields explicitly present in a merge patch.
type MergePatchFieldSet map[string]struct{}

func (fields MergePatchFieldSet) Has(name string) bool {
	_, ok := fields[name]

	return ok
}

func readMergePatchWithFields(r *http.Request) ([]byte, MergePatchFieldSet, error) {
	if r.Body == nil {
		return nil, nil, ErrRequestBodyRequired
	}

	contentType := r.Header.Get("Content-Type")
	if contentType == "" {
		return nil, nil, fmt.Errorf("%w: must be %s", ErrInvalidContentType, MergePatchContentType)
	}

	mediaType := strings.ToLower(strings.TrimSpace(strings.Split(contentType, ";")[0]))
	if mediaType != MergePatchContentType {
		return nil, nil, fmt.Errorf("%w: must be %s", ErrInvalidContentType, MergePatchContentType)
	}

	patch, err := io.ReadAll(io.LimitReader(r.Body, maxJSONBodyBytes+1))
	if err != nil {
		return nil, nil, fmt.Errorf("read merge patch body: %w", err)
	}

	if len(patch) == 0 {
		return nil, nil, ErrRequestBodyRequired
	}

	if len(patch) > maxJSONBodyBytes {
		return nil, nil, fmt.Errorf("%w: must be smaller than %d bytes", ErrRequestBodyTooLarge, maxJSONBodyBytes)
	}

	var patchObject map[string]json.RawMessage
	if err := json.Unmarshal(patch, &patchObject); err != nil {
		return nil, nil, fmt.Errorf("decode merge patch object: %w", err)
	}

	if patchObject == nil {
		return nil, nil, ErrMultipleJSONObjects
	}

	fields := make(MergePatchFieldSet, len(patchObject))
	for name := range patchObject {
		fields[name] = struct{}{}
	}

	return patch, fields, nil
}

//nolint:ireturn // The generic helper returns the caller's concrete request type.
func mergePatch[T any](current T, patch []byte) (T, error) {
	var result T

	currentJSON, err := json.Marshal(current)
	if err != nil {
		return result, fmt.Errorf("marshal current resource: %w", err)
	}

	merged, err := jsonpatch.MergePatch(currentJSON, patch)
	if err != nil {
		return result, fmt.Errorf("apply merge patch: %w", err)
	}

	decoder := json.NewDecoder(bytes.NewReader(merged))
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(&result); err != nil {
		return result, fmt.Errorf("decode merged resource into destination: %w", err)
	}

	if decoder.Decode(&struct{}{}) != io.EOF {
		return result, ErrMultipleJSONObjects
	}

	return result, nil
}

//nolint:ireturn // The generic helper returns the caller's concrete request type.
func mergePatchShape[T any, V any](current T, patch []byte) (V, error) {
	var request V

	currentJSON, err := json.Marshal(current)
	if err != nil {
		return request, fmt.Errorf("marshal current merge patch request: %w", err)
	}

	if err := json.Unmarshal(currentJSON, &request); err != nil {
		return request, fmt.Errorf("decode current merge patch request: %w", err)
	}

	return mergePatch(request, patch)
}

// MergePatch returns the merged resource and the merged request shape for validation.
// T is the resource type to persist, and V is the API request type that constrains patch fields.
//
//nolint:ireturn // The generic helper returns the caller's concrete resource and request types.
func MergePatch[T any, V any](r *http.Request, current T) (T, V, error) {
	result, request, _, err := mergePatchWithFields[T, V](r, current)

	return result, request, err
}

// MergePatchWithFields behaves like MergePatch and also reports which top-level
// fields were explicitly present in the merge-patch document.
//
//nolint:ireturn // The generic helper returns the caller's concrete resource and request types.
func MergePatchWithFields[T any, V any](r *http.Request, current T) (T, V, MergePatchFieldSet, error) {
	return mergePatchWithFields[T, V](r, current)
}

//nolint:ireturn // The generic helper returns the caller's concrete resource and request types.
func mergePatchWithFields[T any, V any](r *http.Request, current T) (T, V, MergePatchFieldSet, error) {
	var (
		zero    T
		request V
	)

	patch, fields, err := readMergePatchWithFields(r)
	if err != nil {
		return zero, request, nil, BadRequest(invalidMergePatchDetail)
	}

	request, err = mergePatchShape[T, V](current, patch)
	if err != nil {
		if isInternalMergePatchError(err) {
			return zero, request, nil, fmt.Errorf("merge api patch request: %w", err)
		}

		return zero, request, nil, BadRequest(invalidMergePatchDetail)
	}

	result, err := mergePatch(current, patch)
	if err != nil {
		if isInternalMergePatchError(err) {
			return result, request, nil, fmt.Errorf("merge api patch: %w", err)
		}

		return result, request, nil, BadRequest(invalidMergePatchDetail)
	}

	return result, request, fields, nil
}

func isInternalMergePatchError(err error) bool {
	return strings.HasPrefix(err.Error(), "marshal current resource:") ||
		strings.HasPrefix(err.Error(), "marshal current merge patch request:") ||
		strings.HasPrefix(err.Error(), "decode current merge patch request:")
}
