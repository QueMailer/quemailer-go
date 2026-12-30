# QueMailer Go SDK

Official Go SDK for [QueMailer](https://quemailer.com) — a transactional email API for apps and websites.

[![Go Reference](https://pkg.go.dev/badge/github.com/QueMailer/quemailer-go.svg)](https://pkg.go.dev/github.com/QueMailer/quemailer-go)
[![CI](https://github.com/QueMailer/quemailer-go/actions/workflows/ci.yml/badge.svg)](https://github.com/QueMailer/quemailer-go/actions/workflows/ci.yml)
[![License](https://img.shields.io/badge/license-MIT-blue.svg)](https://github.com/QueMailer/quemailer-go/blob/master/LICENSE)

Send the email your app depends on — password resets, receipts, notifications — through one clean API. One email or up to 100 in a single batch, with attachments, inline images and safe retries.

```bash
go get github.com/QueMailer/quemailer-go
```

To send you need an API key and a verified sending domain from the QueMailer dashboard.

## Features

- **Send one email, or up to 100** in a single batch request
- **To, CC and BCC** with up to 50 recipients per email, plus reply-to and custom headers
- **Attachments and inline images** — a plain-text part is generated for you when you send only HTML
- **Idempotent batches** — retry a timed-out batch with the same key and it never double-sends
- **Typed errors** — `*quemailer.Error` with the API message, field errors, request id, and `IsValidationError` / `IsAuthenticationError` / `IsRateLimitError`
- **Context-aware** — every call takes a `context.Context` for cancellation and deadlines
- **Zero dependencies** — standard library only
- Go 1.21+

## Quick start

```go
package main

import (
	"context"
	"fmt"
	"log"

	"github.com/QueMailer/quemailer-go"
)

func main() {
	qm := quemailer.New("qm_your_api_key")

	res, err := qm.Send(context.Background(), &quemailer.SendEmailRequest{
		From:    quemailer.Address{Email: "hello@yourdomain.com", Name: "Your App"},
		To:      []quemailer.Address{{Email: "user@example.com"}},
		Subject: "Welcome!",
		HTML:    "<h1>Hello!</h1><p>Thanks for signing up.</p>",
	})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(res.MessageID)
}
```

## Usage

### CC, BCC and reply-to

```go
qm.Send(ctx, &quemailer.SendEmailRequest{
	From:    quemailer.Address{Email: "hello@yourdomain.com"},
	To:      []quemailer.Address{{Email: "user@example.com"}},
	CC:      []quemailer.Address{{Email: "cc@example.com"}},
	BCC:     []quemailer.Address{{Email: "bcc@example.com"}},
	ReplyTo: &quemailer.Address{Email: "support@yourdomain.com", Name: "Support"},
	Subject: "Hello",
	HTML:    "<p>Hello world</p>",
})
```

### Attachments

Content is a base64 string — encode raw bytes with `base64.StdEncoding`:

```go
import (
	"encoding/base64"
	"os"
)

pdf, _ := os.ReadFile("invoice.pdf")

qm.Send(ctx, &quemailer.SendEmailRequest{
	From:    quemailer.Address{Email: "hello@yourdomain.com"},
	To:      []quemailer.Address{{Email: "user@example.com"}},
	Subject: "Your invoice",
	HTML:    "<p>Your invoice is attached.</p>",
	Attachments: []quemailer.Attachment{{
		Type:    "application/pdf",
		Name:    "invoice.pdf",
		Content: base64.StdEncoding.EncodeToString(pdf),
	}},
})
```

### Inline images

Give an attachment a `ContentID` and reference it from the HTML with `cid:`:

```go
qm.Send(ctx, &quemailer.SendEmailRequest{
	From:    quemailer.Address{Email: "hello@yourdomain.com"},
	To:      []quemailer.Address{{Email: "user@example.com"}},
	Subject: "Welcome",
	HTML:    `<img src="cid:logo@yourdomain.com" alt="Logo">`,
	Attachments: []quemailer.Attachment{{
		Type:      "image/png",
		Name:      "logo.png",
		Content:   base64.StdEncoding.EncodeToString(logo),
		ContentID: "logo@yourdomain.com",
	}},
})
```

### Batch sending

Send up to 100 emails in one request. Each is validated and billed on its own, and you get one result per email in input order — a single bad address never blocks the rest.

```go
res, err := qm.Batch(ctx, []quemailer.SendEmailRequest{
	{
		From:    quemailer.Address{Email: "hello@yourdomain.com"},
		To:      []quemailer.Address{{Email: "user1@example.com"}},
		Subject: "Hello User 1",
		HTML:    "<p>Welcome!</p>",
	},
	{
		From:    quemailer.Address{Email: "hello@yourdomain.com"},
		To:      []quemailer.Address{{Email: "user2@example.com"}},
		Subject: "Hello User 2",
		HTML:    "<p>Welcome!</p>",
	},
})
if err != nil {
	log.Fatal(err) // whole-batch failure only
}
for _, r := range res.Results {
	if r.Status == "success" {
		fmt.Println("Sent:", r.MessageID)
	} else {
		fmt.Println("Not sent:", r.Status, r.Message) // "error" or "spam"
	}
}
```

The call itself returns an error only on a whole-batch failure — auth, insufficient credit, a malformed body, or an empty slice. Per-email problems come back inside `Results`.

### Idempotent retries

Pass `WithIdempotencyKey` to make a batch safe to retry. Create the key **once** and reuse it across retries: a repeat with the same key and body returns the original response and sends nothing again.

```go
key := uuid.NewString()

qm.Batch(ctx, emails, quemailer.WithIdempotencyKey(key))
// ...network blip, retry with the same key — no double send:
qm.Batch(ctx, emails, quemailer.WithIdempotencyKey(key))
```

Single `Send` calls are **not** deduplicated — a retried `Send` can send twice. For exactly-once delivery, use `Batch` (it may hold a single email) with a key.

### Message status

A non-error return from `Send` means the message was accepted and billed, not that it was delivered. Poll its status:

```go
st, err := qm.GetMessage(ctx, res.MessageID)
if err != nil {
	log.Fatal(err)
}
fmt.Println(st.RecipientCount, st.AcceptedAt)
for _, r := range st.Recipients {
	fmt.Println(r.Address, r.Field, r.Status, r.FailureReason)
}
```

## Configuration

```go
// API key only
qm := quemailer.New("qm_your_api_key")

// with options
qm := quemailer.New("qm_your_api_key",
	quemailer.WithTimeout(10*time.Second),
	quemailer.WithHTTPClient(myClient), // bring your own *http.Client
)
```

The API base URL is fixed to `https://api.quemailer.com`.

## Error handling

Every method returns `*quemailer.Error` on failure. Use `errors.As`:

```go
_, err := qm.Send(ctx, req)
var qerr *quemailer.Error
if errors.As(err, &qerr) {
	fmt.Println(qerr.Message)    // human-readable message
	fmt.Println(qerr.StatusCode) // HTTP status (0 = network, 408 = timeout)
	fmt.Println(qerr.Errors)     // per-field detail
	fmt.Println(qerr.RequestID)  // quote this in a bug report

	switch {
	case qerr.IsValidationError(): // 422
	case qerr.IsAuthenticationError(): // 401 / 403
	case qerr.IsRateLimitError(): // 429
		time.Sleep(time.Duration(qerr.RetryAfter) * time.Second) // then resend
	}
}
```

The server enforces the rate limit and returns `429` with a `Retry-After` header; the SDK does not retry on its own — read `qerr.RetryAfter` (seconds) to pace your retry.

## Limits and behaviour

| | |
|---|---|
| Base URL | `https://api.quemailer.com` (fixed) |
| API key | Passed as a Bearer token. Create it in the dashboard; it can be restricted to one sending domain |
| From address | Must use a domain you have verified in QueMailer |
| Recipients | Up to 50 per request across `To`, `CC` and `BCC` |
| Subject | Up to 998 characters |
| Attachments | Up to 10 MB per email (sum of decoded sizes) |
| Batch | Up to 100 emails per request |
| Billing | One credit per unique recipient across `To`/`CC`/`BCC`; an address repeated across fields counts once |
| Rate limit (per workspace) | 50 emails/second across every send path combined; the batch endpoint also allows up to 10 requests/second. Over either, `429` with `Retry-After: 5` |

## Requirements

- Go 1.21 or higher

## License

MIT
