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
	ErrRequestBodyRequired            = errors.New("request body is required")
	ErrInvalidContentType             = errors.New("invalid content type")
	ErrMultipleJSONObjects            = errors.New("request body must contain a single JSON object")
	ErrRequestBodyTooLarge            = errors.New("request body too large")
	ErrMergePatchRequiredFieldRemoved = errors.New("merge patch removed required field")
)

const maxJSONBodyBytes = 1 << 20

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
		return BadRequest(err.Error())
	}

	return nil
}

func readMergePatch(r *http.Request) ([]byte, error) {
	if r.Body == nil {
		return nil, ErrRequestBodyRequired
	}

	contentType := r.Header.Get("Content-Type")
	if contentType == "" {
		return nil, fmt.Errorf("%w: must be %s", ErrInvalidContentType, MergePatchContentType)
	}

	mediaType := strings.ToLower(strings.TrimSpace(strings.Split(contentType, ";")[0]))
	if mediaType != MergePatchContentType {
		return nil, fmt.Errorf("%w: must be %s", ErrInvalidContentType, MergePatchContentType)
	}

	patch, err := io.ReadAll(io.LimitReader(r.Body, maxJSONBodyBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read merge patch body: %w", err)
	}

	if len(patch) == 0 {
		return nil, ErrRequestBodyRequired
	}

	if len(patch) > maxJSONBodyBytes {
		return nil, fmt.Errorf("%w: must be smaller than %d bytes", ErrRequestBodyTooLarge, maxJSONBodyBytes)
	}

	var patchObject map[string]json.RawMessage
	if err := json.Unmarshal(patch, &patchObject); err != nil {
		return nil, fmt.Errorf("decode merge patch object: %w", err)
	}

	if patchObject == nil {
		return nil, ErrMultipleJSONObjects
	}

	return patch, nil
}

func ReadMergePatch(r *http.Request) ([]byte, error) {
	patch, err := readMergePatch(r)
	if err != nil {
		return nil, BadRequest(err.Error())
	}

	return patch, nil
}

func validateMergePatch[T any](patch []byte) error {
	var request T

	decoder := json.NewDecoder(bytes.NewReader(patch))
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(&request); err != nil {
		return fmt.Errorf("decode merge patch request: %w", err)
	}

	if decoder.Decode(&struct{}{}) != io.EOF {
		return ErrMultipleJSONObjects
	}

	return nil
}

func ValidateMergePatch[T any](patch []byte) error {
	if err := validateMergePatch[T](patch); err != nil {
		return BadRequest(err.Error())
	}

	return nil
}

//nolint:ireturn // The generic helper returns the caller's concrete request type.
func mergePatch[T any](current T, patch []byte, requiredFields ...string) (T, error) {
	var result T

	currentJSON, err := json.Marshal(current)
	if err != nil {
		return result, fmt.Errorf("marshal current resource: %w", err)
	}

	merged, err := jsonpatch.MergePatch(currentJSON, patch)
	if err != nil {
		return result, fmt.Errorf("apply merge patch: %w", err)
	}

	var mergedObject map[string]json.RawMessage
	if err := json.Unmarshal(merged, &mergedObject); err != nil {
		return result, fmt.Errorf("decode merged resource: %w", err)
	}

	for _, field := range requiredFields {
		if _, ok := mergedObject[field]; !ok {
			return result, fmt.Errorf("%w: %s", ErrMergePatchRequiredFieldRemoved, field)
		}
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

//nolint:ireturn // The generic decoder returns the caller's concrete request type.
func MergePatch[T any](current T, patch []byte, requiredFields ...string) (T, error) {
	result, err := mergePatch(current, patch, requiredFields...)
	if err != nil {
		if isInternalMergePatchError(err) {
			return result, fmt.Errorf("merge api patch: %w", err)
		}

		return result, BadRequest(err.Error())
	}

	return result, nil
}

//nolint:ireturn // The generic decoder returns the caller's concrete request type.
func DecodeMergePatch[T any](r *http.Request, current T, requiredFields ...string) (T, error) {
	patch, err := ReadMergePatch(r)
	if err != nil {
		var result T

		return result, err
	}

	return MergePatch(current, patch, requiredFields...)
}

func isInternalMergePatchError(err error) bool {
	return strings.HasPrefix(err.Error(), "marshal current resource:")
}
