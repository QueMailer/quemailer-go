package quemailer

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// capture records the last request a test server received.
type capture struct {
	path    string
	headers http.Header
	body    map[string]any
}

// newServer starts a test server, points baseURL at it, and restores baseURL
// when the test ends. Handlers record into a capture in the caller's scope.
func newServer(t *testing.T, h http.HandlerFunc) {
	t.Helper()
	srv := httptest.NewServer(h)
	old := baseURL
	baseURL = srv.URL
	t.Cleanup(func() { baseURL = old; srv.Close() })
}

func readBody(r *http.Request) map[string]any {
	var m map[string]any
	b, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(b, &m)
	return m
}

func sampleReq() *SendEmailRequest {
	return &SendEmailRequest{
		From:    Address{Email: "a@b.com"},
		To:      []Address{{Email: "c@d.com"}},
		Subject: "s",
		Text:    "t",
	}
}

func TestNewRejectsBadKey(t *testing.T) {
	_, err := New("   ").Send(context.Background(), sampleReq())
	e, ok := err.(*Error)
	if !ok || e.StatusCode != 401 {
		t.Fatalf("want 401 *Error, got %v", err)
	}
	if New("qm_abc").initErr != nil {
		t.Fatal("valid key should not set initErr")
	}
}

func TestSendPayloadAndHeaders(t *testing.T) {
	var cap capture
	h := func(w http.ResponseWriter, r *http.Request) {
		cap.path, cap.headers, cap.body = r.URL.Path, r.Header, readBody(r)
		w.Write([]byte(`{"message_id":"m1"}`))
	}
	newServer(t, h)
	res, err := New("qm_abc_def").Send(context.Background(), sampleReq())
	if err != nil {
		t.Fatal(err)
	}
	if res.MessageID != "m1" {
		t.Fatalf("message id = %q", res.MessageID)
	}
	if cap.path != "/v1/messages" {
		t.Fatalf("path = %q", cap.path)
	}
	if got := cap.headers.Get("Authorization"); got != "Bearer qm_abc_def" {
		t.Fatalf("auth = %q", got)
	}
	if got := cap.headers.Get("Accept"); got != "application/json" {
		t.Fatalf("accept = %q", got)
	}
	if !strings.HasPrefix(cap.headers.Get("User-Agent"), "quemailer-go/") {
		t.Fatalf("user-agent = %q", cap.headers.Get("User-Agent"))
	}
	if cap.headers.Get("Idempotency-Key") != "" {
		t.Fatal("single send must not carry an idempotency key")
	}
	if cap.body["from"].(map[string]any)["email"] != "a@b.com" {
		t.Fatalf("from not sent: %v", cap.body["from"])
	}
}

func TestSendValidationBeforeRequest(t *testing.T) {
	called := false
	newServer(t, func(w http.ResponseWriter, r *http.Request) { called = true })
	_, err := New("k").Send(context.Background(), &SendEmailRequest{
		From: Address{Email: "a@b.com"}, To: []Address{{Email: "c@d.com"}}, Subject: "", Text: "t",
	})
	e, ok := err.(*Error)
	if !ok || !e.IsValidationError() || e.StatusCode != 422 {
		t.Fatalf("want 422 validation error, got %v", err)
	}
	if called {
		t.Fatal("no request should have been made")
	}
}

func TestBatchResultsAndIdempotencyKey(t *testing.T) {
	var cap capture
	newServer(t, func(w http.ResponseWriter, r *http.Request) {
		cap.path, cap.headers, cap.body = r.URL.Path, r.Header, readBody(r)
		w.WriteHeader(http.StatusMultiStatus) // 207
		w.Write([]byte(`{"results":[{"status":"success","message_id":"m1"},{"status":"error","status_code":422,"error_type":"validation_error","message":"Domain x not found"}]}`))
	})
	res, err := New("k").Batch(context.Background(),
		[]SendEmailRequest{*sampleReq(), *sampleReq()},
		WithIdempotencyKey("batch-1"))
	if err != nil {
		t.Fatal(err)
	}
	if cap.path != "/v1/messages/batch" {
		t.Fatalf("path = %q", cap.path)
	}
	if cap.headers.Get("Idempotency-Key") != "batch-1" {
		t.Fatalf("idempotency header = %q", cap.headers.Get("Idempotency-Key"))
	}
	if emails, _ := cap.body["emails"].([]any); len(emails) != 2 {
		t.Fatalf("emails len = %d", len(emails))
	}
	if len(res.Results) != 2 || res.Results[0].Status != "success" || res.Results[1].Status != "error" {
		t.Fatalf("results = %+v", res.Results)
	}
	if res.Results[1].StatusCode != 422 {
		t.Fatalf("item status code = %d", res.Results[1].StatusCode)
	}
}

func TestBatchEmptyAndBadKey(t *testing.T) {
	if _, err := New("k").Batch(context.Background(), nil); err == nil {
		t.Fatal("empty batch should error")
	}
	if _, err := New("k").Batch(context.Background(), []SendEmailRequest{*sampleReq()}, WithIdempotencyKey("has space")); err == nil {
		t.Fatal("idempotency key with a space should error")
	}
}

func TestErrorResponseMapping(t *testing.T) {
	newServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Request-Id", "req-9")
		w.WriteHeader(422)
		w.Write([]byte(`{"status_code":422,"message":"Validation failed","errors":{"subject":"required"}}`))
	})
	_, err := New("k").Send(context.Background(), sampleReq())
	e, ok := err.(*Error)
	if !ok {
		t.Fatalf("want *Error, got %T", err)
	}
	if e.StatusCode != 422 || e.ErrorType != "validation_error" || e.Message != "Validation failed" {
		t.Fatalf("error = %+v", e)
	}
	if e.RequestID != "req-9" {
		t.Fatalf("request id = %q", e.RequestID)
	}
	if e.Errors["subject"] != "required" {
		t.Fatalf("field errors = %v", e.Errors)
	}
}

func TestNonJSON429(t *testing.T) {
	newServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "5")
		w.WriteHeader(429)
		w.Write([]byte("<html>429 Too Many Requests</html>"))
	})
	_, err := New("k").Send(context.Background(), sampleReq())
	e, ok := err.(*Error)
	if !ok || !e.IsRateLimitError() || e.StatusCode != 429 {
		t.Fatalf("want 429 rate-limit error, got %v", err)
	}
	if e.RetryAfter != 5 {
		t.Fatalf("retry after = %d", e.RetryAfter)
	}
}

func TestTimeoutIs408(t *testing.T) {
	newServer(t, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(300 * time.Millisecond)
		w.Write([]byte(`{"message_id":"late"}`))
	})
	_, err := New("k", WithTimeout(50*time.Millisecond)).Send(context.Background(), sampleReq())
	e, ok := err.(*Error)
	if !ok || e.StatusCode != 408 {
		t.Fatalf("want 408, got %v", err)
	}
}

func TestRedirectNotFollowed(t *testing.T) {
	targetHit := false
	newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/target" {
			targetHit = true
			w.Write([]byte(`{"message_id":"leaked"}`))
			return
		}
		http.Redirect(w, r, "/target", http.StatusMovedPermanently) // 301
	})
	_, err := New("k").Send(context.Background(), sampleReq())
	e, ok := err.(*Error)
	if !ok || e.StatusCode != 301 {
		t.Fatalf("want 301 error, got %v", err)
	}
	if targetHit {
		t.Fatal("redirect was followed — Authorization could leak")
	}
}

func TestGetMessageParsesCamelCase(t *testing.T) {
	var cap capture
	newServer(t, func(w http.ResponseWriter, r *http.Request) {
		cap.path = r.URL.EscapedPath()
		w.Write([]byte(`{"messageId":"m1","from":"a@b.com","subject":"s","recipientCount":2,"acceptedAt":"2026-12-30T00:00:00Z","recipients":[{"recipientId":"r1","address":"c@d.com","field":"to","status":"sent"},{"recipientId":"r2","address":"e@f.com","field":"cc","status":"failed","failureReason":"bounce"}],"meta":{"spam_recipients":["x@spam.com"]}}`))
	})
	st, err := New("k").GetMessage(context.Background(), "m 1/2")
	if err != nil {
		t.Fatal(err)
	}
	if cap.path != "/v1/messages/m%201%2F2" {
		t.Fatalf("path not escaped: %q", cap.path)
	}
	if st.MessageID != "m1" || st.RecipientCount != 2 || st.AcceptedAt != "2026-12-30T00:00:00Z" {
		t.Fatalf("status = %+v", st)
	}
	if st.Recipients[1].FailureReason != "bounce" || st.Recipients[1].Field != "cc" {
		t.Fatalf("recipient = %+v", st.Recipients[1])
	}
	if st.Meta == nil || len(st.Meta.SpamRecipients) != 1 {
		t.Fatalf("meta = %+v", st.Meta)
	}
}
