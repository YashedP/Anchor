package pushover

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

var (
	ErrInvalidCredentials = errors.New("Pushover credentials are invalid")       //nolint:staticcheck // Pushover is a proper noun.
	ErrInvalidContent     = errors.New("Pushover rejected notification content") //nolint:staticcheck // Pushover is a proper noun.
	ErrTemporary          = errors.New("temporary Pushover failure")
	ErrRateLimited        = errors.New("Pushover rate limit reached")                     //nolint:staticcheck // Pushover is a proper noun.
	ErrQuotaExhausted     = errors.New("Pushover monthly message quota exhausted")        //nolint:staticcheck // Pushover is a proper noun.
	ErrReceiptNotFound    = errors.New("Pushover receipt not found")                      //nolint:staticcheck // Pushover is a proper noun.
	ErrMissingReceipt     = errors.New("Pushover emergency response omitted its receipt") //nolint:staticcheck // Pushover is a proper noun.
)

type providerError struct {
	cause      error
	status     int
	retryAfter time.Duration
}

func (e *providerError) Error() string { return e.cause.Error() }
func (e *providerError) Unwrap() error { return e.cause }

func withHTTPStatus(err error, status int) error {
	if err == nil || status == 0 {
		return err
	}

	return &providerError{cause: err, status: status}
}

// HTTPStatus returns the provider response status carried by a classified error.
func HTTPStatus(err error) (int, bool) {
	var providerErr *providerError
	if !errors.As(err, &providerErr) {
		return 0, false
	}

	return providerErr.status, true
}

// RetryAfter returns how long the provider said a rate or quota limit lasts, or
// zero when it did not say.
func RetryAfter(err error) time.Duration {
	var providerErr *providerError
	if !errors.As(err, &providerErr) {
		return 0
	}

	return providerErr.retryAfter
}

type SendRequest struct {
	Token       string
	User        string
	Title       string
	Message     string
	URL         string
	URLTitle    string
	Priority    int
	Retry       int
	Expire      int
	Sound       string
	CallbackURL string
}

type SendResult struct {
	RequestID  string
	Receipt    string
	HTTPStatus int
}

type ReceiptResult struct {
	Acknowledged bool
	Expired      bool
	CalledBack   bool
}

type Client struct {
	baseURL    string
	httpClient *http.Client
	sem        chan struct{}
}

func NewClient(baseURL string, httpClient *http.Client) *Client {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 15 * time.Second}
	}

	return &Client{
		baseURL:    strings.TrimRight(baseURL, "/"),
		httpClient: httpClient,
		sem:        make(chan struct{}, 2),
	}
}

func (c *Client) Send(ctx context.Context, request SendRequest) (SendResult, error) {
	values := url.Values{
		"token":    {request.Token},
		"user":     {request.User},
		"title":    {request.Title},
		"message":  {request.Message},
		"priority": {strconv.Itoa(request.Priority)},
	}
	if request.URL != "" {
		values.Set("url", request.URL)
		values.Set("url_title", request.URLTitle)
	}
	if request.Sound != "" {
		values.Set("sound", request.Sound)
	}
	if request.Priority == 2 {
		values.Set("retry", strconv.Itoa(request.Retry))
		values.Set("expire", strconv.Itoa(request.Expire))
		values.Set("callback", request.CallbackURL)
	}

	var response struct {
		Status  int      `json:"status"`
		Request string   `json:"request"`
		Receipt string   `json:"receipt"`
		Errors  []string `json:"errors"`
	}
	status, err := c.doForm(ctx, http.MethodPost, "/1/messages.json", values, &response)
	if err != nil {
		return SendResult{}, err
	}
	if response.Status != 1 {
		return SendResult{}, withHTTPStatus(classify(response.Errors), status)
	}

	result := SendResult{
		RequestID:  response.Request,
		Receipt:    response.Receipt,
		HTTPStatus: status,
	}
	if request.Priority == 2 && result.Receipt == "" {
		return result, ErrMissingReceipt
	}

	return result, nil
}

func (c *Client) Receipt(ctx context.Context, token, receipt string) (ReceiptResult, error) {
	var response struct {
		Status       int `json:"status"`
		Acknowledged int `json:"acknowledged"`
		Expired      int `json:"expired"`
		CalledBack   int `json:"called_back"`
	}
	path := "/1/receipts/" + url.PathEscape(receipt) + ".json?token=" + url.QueryEscape(token)
	status, err := c.doJSON(ctx, http.MethodGet, path, &response)
	if err != nil {
		return ReceiptResult{}, err
	}
	if response.Status != 1 {
		if status == http.StatusNotFound {
			return ReceiptResult{}, ErrReceiptNotFound
		}

		return ReceiptResult{}, withHTTPStatus(classify(nil), status)
	}

	return ReceiptResult{
		Acknowledged: response.Acknowledged == 1,
		Expired:      response.Expired == 1,
		CalledBack:   response.CalledBack == 1,
	}, nil
}

func (c *Client) Cancel(ctx context.Context, token, receipt string) error {
	values := url.Values{"token": {token}}
	var response struct {
		Status int `json:"status"`
	}
	status, err := c.doForm(ctx, http.MethodPost, "/1/receipts/"+url.PathEscape(receipt)+"/cancel.json", values, &response)
	if err != nil {
		return err
	}
	if response.Status != 1 && status != http.StatusNotFound {
		return withHTTPStatus(classify(nil), status)
	}

	return nil
}

func (c *Client) doForm(ctx context.Context, method, path string, values url.Values, destination any) (int, error) {
	request, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, strings.NewReader(values.Encode()))
	if err != nil {
		return 0, fmt.Errorf("create Pushover request: %w", err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	return c.do(request, destination)
}

func (c *Client) doJSON(ctx context.Context, method, path string, destination any) (int, error) {
	request, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, nil)
	if err != nil {
		return 0, fmt.Errorf("create Pushover request: %w", err)
	}

	return c.do(request, destination)
}

func (c *Client) do(request *http.Request, destination any) (int, error) {
	select {
	case c.sem <- struct{}{}:
		defer func() { <-c.sem }()
	case <-request.Context().Done():
		return 0, fmt.Errorf("%w: %w", ErrTemporary, request.Context().Err())
	}

	response, err := c.httpClient.Do(request)
	if err != nil {
		return 0, fmt.Errorf("%w: request failed", ErrTemporary)
	}
	defer func() { _ = response.Body.Close() }()

	body := io.LimitReader(response.Body, 64<<10)
	decodeErr := json.NewDecoder(body).Decode(destination)

	switch {
	case response.StatusCode >= 500:
		return response.StatusCode, withHTTPStatus(ErrTemporary, response.StatusCode)
	case response.StatusCode == http.StatusTooManyRequests:
		return response.StatusCode, limitError(response.Header)
	case decodeErr != nil:
		return response.StatusCode, fmt.Errorf("decode sanitized Pushover response: %w", decodeErr)
	}

	return response.StatusCode, nil
}

// limitError classifies a 429. Pushover documents 429 for an exhausted monthly
// quota and reports the quota in X-Limit-App-* headers. A 429 that does not
// report an empty quota is treated as a short-term limit.
func limitError(header http.Header) error {
	limit := &providerError{cause: ErrRateLimited, status: http.StatusTooManyRequests}

	if header.Get("X-Limit-App-Remaining") == "0" {
		limit.cause = ErrQuotaExhausted
		if reset, err := strconv.ParseInt(header.Get("X-Limit-App-Reset"), 10, 64); err == nil {
			limit.retryAfter = max(0, time.Until(time.Unix(reset, 0)))
		}

		return limit
	}

	if seconds, err := strconv.Atoi(header.Get("Retry-After")); err == nil {
		limit.retryAfter = max(0, time.Duration(seconds)*time.Second)
	}

	return limit
}

func classify(messages []string) error {
	joined := strings.ToLower(strings.Join(messages, " "))
	if strings.Contains(joined, "user") || strings.Contains(joined, "token") {
		return ErrInvalidCredentials
	}

	return ErrInvalidContent
}
