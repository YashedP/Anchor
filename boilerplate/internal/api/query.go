package api

import (
	"errors"
	"net/http"

	"github.com/gofiber/schema"
)

const DefaultLimit = 25

//nolint:gochecknoglobals // queryDecoder is immutable package parsing infrastructure.
var queryDecoder = newQueryDecoder()

func newQueryDecoder() *schema.Decoder {
	decoder := schema.NewDecoder()
	decoder.SetAliasTag("query")
	decoder.IgnoreUnknownKeys(true)
	decoder.ZeroEmpty(true)

	return decoder
}

func ParseQuery(r *http.Request, dst any) error {
	if err := queryDecoder.Decode(dst, r.URL.Query()); err != nil {
		return Validation(queryErrorFields(err))
	}

	return nil
}

func queryErrorFields(err error) map[string]string {
	var multiErr schema.MultiError
	if errors.As(err, &multiErr) {
		fields := make(map[string]string, len(multiErr))
		for field, fieldErr := range multiErr {
			fields[field] = queryErrorMessage(fieldErr)
		}

		return fields
	}

	var conversionErr schema.ConversionError
	if errors.As(err, &conversionErr) && conversionErr.Key != "" {
		return map[string]string{conversionErr.Key: queryErrorMessage(conversionErr)}
	}

	return map[string]string{"query": err.Error()}
}

func queryErrorMessage(err error) string {
	var conversionErr schema.ConversionError
	if errors.As(err, &conversionErr) {
		return "must be a valid value"
	}

	return err.Error()
}
