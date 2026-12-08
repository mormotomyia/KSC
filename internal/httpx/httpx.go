// Package httpx is the small JSON-over-HTTP helper all clients share.
package httpx

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"
)

// Request describes one JSON call.
type Request struct {
	Method      string
	URL         string
	Body        any    // marshalled as JSON when non-nil
	Out         any    // response is unmarshalled into it when non-nil
	Bearer      string // Authorization: Bearer <token> when non-empty
	ContentType string // defaults to application/json
	Form        []byte // raw form body; overrides Body (used for OAuth token requests)
}

// StatusError is returned for non-2xx responses.
type StatusError struct {
	Method, URL string
	Status      int
	Body        string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("%s %s: HTTP %d: %s", e.Method, e.URL, e.Status, e.Body)
}

const maxAttempts = 3

// Do sends the request, retrying on 429 and 503 with backoff (honouring
// Retry-After in seconds).
func Do(ctx context.Context, c *http.Client, r Request) error {
	var payload []byte
	contentType := r.ContentType
	switch {
	case r.Form != nil:
		payload = r.Form
		contentType = "application/x-www-form-urlencoded"
	case r.Body != nil:
		var err error
		if payload, err = json.Marshal(r.Body); err != nil {
			return err
		}
		if contentType == "" {
			contentType = "application/json"
		}
	}

	delay := 500 * time.Millisecond
	for attempt := 1; ; attempt++ {
		var body io.Reader
		if payload != nil {
			body = bytes.NewReader(payload)
		}
		req, err := http.NewRequestWithContext(ctx, r.Method, r.URL, body)
		if err != nil {
			return err
		}
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		req.Header.Set("Accept", "application/json, application/scim+json")
		if r.Bearer != "" {
			req.Header.Set("Authorization", "Bearer "+r.Bearer)
		}

		resp, err := c.Do(req)
		if err != nil {
			return err
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
		resp.Body.Close()
		if err != nil {
			return err
		}

		// Only retry statuses that mean "not processed": a retried 500 on a
		// create could create the object twice.
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable {
			if attempt < maxAttempts {
				wait := delay
				if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && s > 0 {
					wait = time.Duration(s) * time.Second
				}
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(wait):
				}
				delay *= 2
				continue
			}
		}
		if resp.StatusCode < 200 || resp.StatusCode > 299 {
			snippet := string(data)
			if len(snippet) > 512 {
				snippet = snippet[:512] + "…"
			}
			return &StatusError{Method: r.Method, URL: r.URL, Status: resp.StatusCode, Body: snippet}
		}
		if r.Out != nil && len(bytes.TrimSpace(data)) > 0 {
			if err := json.Unmarshal(data, r.Out); err != nil {
				return fmt.Errorf("%s %s: decode response: %w", r.Method, r.URL, err)
			}
		}
		return nil
	}
}
