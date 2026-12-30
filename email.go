package quemailer

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
)

// Address is an email address. Name is optional.
type Address struct {
	Email string `json:"email"`
	Name  string `json:"name,omitempty"`
}

// Attachment is a file sent with a message. Content is base64-encoded (encode
// raw bytes with base64.StdEncoding). Set ContentID to make it an inline image
// referenced from the HTML as <img src="cid:ID">.
type Attachment struct {
	Type      string `json:"type"`
	Name      string `json:"name"`
	Content   string `json:"content"`
	ContentID string `json:"content_id,omitempty"`
}

// SendEmailRequest is the payload for Send and for each item of Batch.
// Recipients are capped at 50 across To, Cc and Bcc. At least one of HTML or
// Text is required; when only HTML is set, a text part is generated for you.
type SendEmailRequest struct {
	From        Address           `json:"from"`
	To          []Address         `json:"to"`
	Subject     string            `json:"subject"`
	HTML        string            `json:"html,omitempty"`
	Text        string            `json:"text,omitempty"`
	CC          []Address         `json:"cc,omitempty"`
	BCC         []Address         `json:"bcc,omitempty"`
	ReplyTo     *Address          `json:"reply_to,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`
	Attachments []Attachment      `json:"attachments,omitempty"`
}

// SendEmailResponse is returned by Send: a unique id for the accepted message.
type SendEmailResponse struct {
	MessageID string `json:"message_id"`
}

// BatchEmailResponse is returned by Batch: one result per input email, in order.
type BatchEmailResponse struct {
	Results []BatchEmailResult `json:"results"`
}

// BatchEmailResult is one per-email outcome in a batch. Status is "success",
// "error" or "spam"; the other fields are set only on a failed item.
type BatchEmailResult struct {
	Status     string         `json:"status"`
	MessageID  string         `json:"message_id,omitempty"`
	StatusCode int            `json:"status_code,omitempty"`
	ErrorType  string         `json:"error_type,omitempty"`
	Message    string         `json:"message,omitempty"`
	Errors     map[string]any `json:"errors,omitempty"`
}

// Recipient is one recipient's state within a MessageStatus.
type Recipient struct {
	RecipientID   string `json:"recipientId"`
	Address       string `json:"address"`
	Field         string `json:"field"`
	Status        string `json:"status"`
	FailureReason string `json:"failureReason,omitempty"`
}

// MessageMeta carries optional message metadata.
type MessageMeta struct {
	SpamRecipients []string `json:"spam_recipients,omitempty"`
}

// MessageStatus is the status of a sent message, from GetMessage.
type MessageStatus struct {
	MessageID      string       `json:"messageId"`
	From           string       `json:"from"`
	Subject        string       `json:"subject"`
	RecipientCount int          `json:"recipientCount"`
	AcceptedAt     string       `json:"acceptedAt"`
	Recipients     []Recipient  `json:"recipients"`
	Meta           *MessageMeta `json:"meta,omitempty"`
}

// Send sends one message to up to 50 recipients across To/Cc/Bcc. A non-error
// return means the message was accepted and billed, not that it was delivered.
func (c *Client) Send(ctx context.Context, req *SendEmailRequest) (*SendEmailResponse, error) {
	if req == nil {
		return nil, &Error{StatusCode: 422, ErrorType: "validation_error", Message: "request is required"}
	}
	if err := validateSend(req); err != nil {
		return nil, err
	}
	data, err := c.do(ctx, http.MethodPost, "/v1/messages", req, nil)
	if err != nil {
		return nil, err
	}
	var out SendEmailResponse
	_ = json.Unmarshal(data, &out)
	return &out, nil
}

// BatchOption configures a Batch call.
type BatchOption func(*batchConfig)

type batchConfig struct {
	idempotencyKey string
}

// WithIdempotencyKey makes a batch safe to retry: a repeat with the same key
// and body returns the original response and sends nothing again. Use one key
// per distinct batch (e.g. a UUID): 1-255 printable ASCII characters, no spaces.
func WithIdempotencyKey(key string) BatchOption {
	return func(b *batchConfig) { b.idempotencyKey = key }
}

// Batch sends 1-100 emails in one request, each validated and billed on its
// own. It returns one result per input email, in order; inspect each result's
// Status. It returns an error only on a whole-batch failure (auth, credit, a
// malformed body, an empty slice) — per-email problems come back in Results.
func (c *Client) Batch(ctx context.Context, emails []SendEmailRequest, opts ...BatchOption) (*BatchEmailResponse, error) {
	if len(emails) == 0 {
		return nil, &Error{
			StatusCode: 422, ErrorType: "validation_error",
			Message: "emails is required and cannot be empty",
			Errors:  map[string]any{"emails": "at least one email is required"},
		}
	}
	var cfg batchConfig
	for _, o := range opts {
		o(&cfg)
	}
	var headers map[string]string
	if cfg.idempotencyKey != "" {
		if len(cfg.idempotencyKey) > 255 || !isPrintableASCII(cfg.idempotencyKey) {
			return nil, &Error{
				StatusCode: 422, ErrorType: "validation_error",
				Message: "idempotency key must be 1-255 printable ASCII characters without spaces",
			}
		}
		headers = map[string]string{"Idempotency-Key": cfg.idempotencyKey}
	}
	body := struct {
		Emails []SendEmailRequest `json:"emails"`
	}{Emails: emails}
	data, err := c.do(ctx, http.MethodPost, "/v1/messages/batch", body, headers)
	if err != nil {
		return nil, err
	}
	var out BatchEmailResponse
	_ = json.Unmarshal(data, &out)
	return &out, nil
}

// GetMessage fetches the current status of a sent message. A non-error return
// from Send means accepted and billed, not delivered — poll this for the final
// per-recipient outcome.
func (c *Client) GetMessage(ctx context.Context, messageID string) (*MessageStatus, error) {
	data, err := c.do(ctx, http.MethodGet, "/v1/messages/"+url.PathEscape(messageID), nil, nil)
	if err != nil {
		return nil, err
	}
	var out MessageStatus
	_ = json.Unmarshal(data, &out)
	return &out, nil
}

var emailRe = regexp.MustCompile(`^[^\s@]+@[^\s@]+\.[^\s@]+$`)

// validateSend is a lightweight client-side check so obvious mistakes fail
// before a round trip. It is kept no stricter than the server.
func validateSend(r *SendEmailRequest) *Error {
	errs := map[string]any{}
	if r.From.Email == "" {
		errs["from"] = `"from" is required`
	} else if !emailRe.MatchString(r.From.Email) {
		errs["from"] = `"from" is not a valid address`
	}
	hasValidTo := false
	for _, t := range r.To {
		if emailRe.MatchString(t.Email) {
			hasValidTo = true
			break
		}
	}
	if !hasValidTo {
		errs["to"] = `"to" must contain at least one valid recipient`
	}
	if r.Subject == "" {
		errs["subject"] = `"subject" is required`
	}
	if r.HTML == "" && r.Text == "" {
		errs["body"] = `either "html" or "text" is required`
	}
	if len(errs) == 0 {
		return nil
	}
	msg := "validation failed"
	for _, k := range []string{"from", "to", "subject", "body"} {
		if v, ok := errs[k]; ok {
			msg = v.(string)
			break
		}
	}
	return &Error{StatusCode: 422, ErrorType: "validation_error", Message: msg, Errors: errs}
}
