package principal

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"example.com/bulk-document-service/internal/docproc"
)

// DemoClient accepts requests locally; final results still require callbacks.
type DemoClient struct{}

func (DemoClient) Submit(ctx context.Context, doc docproc.Document) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var payload struct {
		FailFirst bool `json:"fail_first"`
		Reject    bool `json:"reject"`
	}
	if err := json.Unmarshal(doc.Payload, &payload); err != nil {
		return fmt.Errorf("demo payload must be a JSON object: %w", err)
	}
	if payload.Reject || (payload.FailFirst && doc.AttemptCount == 1) {
		return fmt.Errorf("simulated Principal rejection (attempt %d)", doc.AttemptCount)
	}
	return nil
}

type HTTPClient struct {
	endpoint string
	client   *http.Client
}

func NewHTTPClient(endpoint string) (*HTTPClient, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, fmt.Errorf("Principal endpoint: %w", docproc.ErrInvalidInput)
	}
	// Redirects can change the destination or replay a POST; reject them explicitly.
	return &HTTPClient{endpoint: endpoint, client: &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

func (c *HTTPClient) Submit(ctx context.Context, doc docproc.Document) error {
	body, err := json.Marshal(doc)
	if err != nil {
		return fmt.Errorf("encode document: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("build submit request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", doc.RequestID)
	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("request Principal: %w", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("Principal HTTP status %d", resp.StatusCode)
	}
	return nil
}
