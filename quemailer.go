// Package quemailer provides a Go client for the QueMailer email API.
//
// One credit is charged per unique recipient across To/Cc/Bcc. Single Send
// calls are not deduplicated; for a safe retry use Batch with an idempotency
// key (a batch may hold a single email).
//
//	qm := quemailer.New("qm_your_api_key")
//	res, err := qm.Send(context.Background(), &quemailer.SendEmailRequest{
//		From:    quemailer.Address{Email: "hello@yourdomain.com", Name: "Acme"},
//		To:      []quemailer.Address{{Email: "jane@example.com"}},
//		Subject: "Welcome!",
//		HTML:    "<h1>Hello!</h1>",
//	})
package quemailer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Version is the SDK version, reported in the User-Agent.
const Version = "0.1.0"

const (
	defaultTimeout   = 30 * time.Second
	maxResponseBytes = 10 << 20 // 10 MiB cap on a response body we read
)

// baseURL is the fixed API origin. It is a var only so tests can point the
// client at a local server; there is no public option to change it.
var baseURL = "https://api.quemailer.com"

var userAgent = "quemailer-go/" + Version

// Client is a QueMailer API client. Create it with New; it is safe for
// concurrent use by multiple goroutines.
type Client struct {
	apiKey     string
	httpClient *http.Client
	initErr    *Error // set by New on a bad key; returned by every call
}

// Option configures a Client.
type Option func(*Client)

// WithTimeout sets the HTTP client timeout (default 30s). A per-call
// context deadline, if shorter, still applies.
func WithTimeout(d time.Duration) Option {
	return func(c *Client) { c.httpClient.Timeout = d }
}

// WithHTTPClient replaces the underlying *http.Client. The SDK still disables
// redirect-following on it (to avoid forwarding the API key to another host)
// unless you have set your own CheckRedirect.
func WithHTTPClient(h *http.Client) Option {
	return func(c *Client) {
		if h != nil {
			c.httpClient = h
		}
	}
}

// New returns a Client for the given API key. There is no base-URL option: the
// SDK always calls https://api.quemailer.com.
func New(apiKey string, opts ...Option) *Client {
	c := &Client{
		httpClient: &http.Client{Timeout: defaultTimeout, CheckRedirect: noRedirect},
	}
	c.apiKey = strings.TrimSpace(apiKey)
	for _, o := range opts {
		o(c)
	}
	if c.httpClient.CheckRedirect == nil {
		c.httpClient.CheckRedirect = noRedirect
	}
	// Validate the key after options are applied. http.Header would otherwise
	// reject control bytes with an error that echoes the key.
	switch {
	case c.apiKey == "":
		c.initErr = &Error{StatusCode: 401, ErrorType: "unauthorized", Message: "API key is required"}
	case !isPrintableASCII(c.apiKey):
		c.initErr = &Error{StatusCode: 401, ErrorType: "unauthorized", Message: "API key contains invalid characters"}
	}
	return c
}

// noRedirect stops the client from following redirects, so the Authorization
// header is never resent to a different host.
func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// do performs one request and returns the response body for a 2xx, or an
// *Error otherwise.
func (c *Client) do(ctx context.Context, method, path string, body any, headers map[string]string) ([]byte, error) {
	if c.initErr != nil {
		return nil, c.initErr
	}
	if ctx == nil {
		ctx = context.Background()
	}

	var reqBody io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, &Error{ErrorType: "internal_error", Message: "encode request: " + err.Error()}
		}
		reqBody = bytes.NewReader(b)
	}

	req, err := http.NewRequestWithContext(ctx, method, baseURL+path, reqBody)
	if err != nil {
		return nil, &Error{ErrorType: "internal_error", Message: err.Error()}
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		var netErr net.Error
		switch {
		case errors.Is(err, context.Canceled):
			return nil, &Error{ErrorType: "canceled", Message: "request canceled"}
		case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
			return nil, &Error{StatusCode: 408, ErrorType: "timeout", Message: "request timed out"}
		default:
			return nil, &Error{ErrorType: "network_error", Message: err.Error()}
		}
	}
	defer resp.Body.Close()

	data, _ := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, parseError(resp, data)
	}
	return data, nil
}

// Error is the typed error returned by every method. Inspect StatusCode /
// ErrorType or the Is* helpers to branch. StatusCode is 0 for a network
// failure and 408 for a timeout. The API key is never included.
type Error struct {
	StatusCode int            `json:"status_code"`
	ErrorType  string         `json:"error_type,omitempty"`
	Message    string         `json:"message"`
	Errors     map[string]any `json:"errors,omitempty"`
	RequestID  string         `json:"-"` // X-Request-Id; quote it in a bug report
	RetryAfter int            `json:"-"` // seconds, from Retry-After on a 429
}

func (e *Error) Error() string {
	if e.ErrorType != "" {
		return fmt.Sprintf("quemailer: %s (status %d, type %s)", e.Message, e.StatusCode, e.ErrorType)
	}
	return fmt.Sprintf("quemailer: %s (status %d)", e.Message, e.StatusCode)
}

// IsValidationError reports a 422 / validation_error.
func (e *Error) IsValidationError() bool {
	return e.ErrorType == "validation_error" || e.StatusCode == 422
}

// IsAuthenticationError reports a 401 or 403.
func (e *Error) IsAuthenticationError() bool {
	return e.ErrorType == "unauthorized" || e.ErrorType == "forbidden" ||
		e.StatusCode == 401 || e.StatusCode == 403
}

// IsRateLimitError reports a 429; honor RetryAfter before retrying.
func (e *Error) IsRateLimitError() bool {
	return e.ErrorType == "rate_limit_exceeded" || e.StatusCode == 429
}

var errorTypeByStatus = map[int]string{
	400: "bad_request",
	401: "unauthorized",
	402: "payment_required",
	403: "forbidden",
	404: "not_found",
	409: "conflict",
	422: "validation_error",
	429: "rate_limit_exceeded",
}

func parseError(resp *http.Response, data []byte) *Error {
	e := &Error{}
	// The rate-limit / DDoS layer can return a non-JSON body, so parse
	// defensively and keep the HTTP status regardless.
	_ = json.Unmarshal(data, e)
	e.StatusCode = resp.StatusCode
	if e.Message == "" {
		e.Message = http.StatusText(resp.StatusCode)
		if e.Message == "" {
			e.Message = "request failed"
		}
	}
	if e.ErrorType == "" {
		if t, ok := errorTypeByStatus[resp.StatusCode]; ok {
			e.ErrorType = t
		} else {
			e.ErrorType = "internal_error"
		}
	}
	e.RequestID = resp.Header.Get("X-Request-Id")
	if ra := strings.TrimSpace(resp.Header.Get("Retry-After")); ra != "" {
		if n, err := strconv.Atoi(ra); err == nil {
			e.RetryAfter = n
		}
	}
	return e
}

// isPrintableASCII reports whether s is non-empty and every byte is printable
// ASCII with no space (0x21-0x7e).
func isPrintableASCII(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x21 || s[i] > 0x7e {
			return false
		}
	}
	return true
}
