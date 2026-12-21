// Package docproc implements the document state machine independently of HTTP.
package docproc

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

type DocStatus string
type BatchState string

const (
	StatusPending    DocStatus  = "PENDING"
	StatusProcessing DocStatus  = "PROCESSING"
	StatusSuccess    DocStatus  = "SUCCESS"
	StatusFailed     DocStatus  = "FAILED"
	BatchPending     BatchState = "PENDING"
	BatchInProgress  BatchState = "IN_PROGRESS"
	BatchCompleted   BatchState = "COMPLETED"
	MaxAttempts                 = 3
	MaxConcurrent               = 3
)

// Sentinel errors are immutable by convention; no application state is global.
var (
	ErrBatchNotFound     = errors.New("batch not found")
	ErrDocumentNotFound  = errors.New("document not found")
	ErrBatchExists       = errors.New("batch number already exists")
	ErrInvalidInput      = errors.New("invalid input")
	ErrInvalidTransition = errors.New("document has not been submitted")
	ErrCallbackConflict  = errors.New("callback ID reused with different content")
	ErrPrincipal         = errors.New("principal submission failed")
)

type Document struct {
	ID           string          `json:"id"`
	BatchID      string          `json:"batch_id"`
	DocumentNo   string          `json:"document_no"`
	Payload      json.RawMessage `json:"payload"`
	Status       DocStatus       `json:"status"`
	AttemptCount int             `json:"attempt_count"`
	// RequestID stays the same across retries for Principal-side deduplication.
	RequestID string    `json:"request_id"`
	LastError string    `json:"last_error,omitempty"`
	LockedAt  time.Time `json:"locked_at,omitempty"`
}

type Batch struct {
	ID        string     `json:"id"`
	BatchNo   string     `json:"batch_no"`
	Documents []Document `json:"documents"`
}

type BatchStatus struct {
	BatchNo string            `json:"batch_no"`
	Status  BatchState        `json:"status"`
	Total   int               `json:"total"`
	Counts  map[DocStatus]int `json:"counts"`
	Done    bool              `json:"done"`
}

type CallbackRequest struct {
	CallbackID string    `json:"callback_id"`
	DocumentID string    `json:"document_id"`
	Status     DocStatus `json:"status"`
	Message    string    `json:"message,omitempty"`
	// Zero supports the original contract. Supply the attempt for stale-failure fencing.
	AttemptCount int `json:"attempt_count,omitempty"`
}

// Submit returns nil when accepted, not when processing has finished.
// Implementations MUST honor ctx cancellation and must not mutate doc.Payload.
type PrincipalClient interface {
	Submit(ctx context.Context, doc Document) error
}

// Each write method is atomic. Claim and Fail use attempt_count as a fencing token.
type Repository interface {
	Create(ctx context.Context, batchNo string, docs []Document) (*Batch, error)
	Batch(ctx context.Context, batchNo string) (*Batch, error)
	PendingIDs(ctx context.Context, batchNo string) ([]string, error)
	Claim(ctx context.Context, id string) (Document, bool, error)
	Fail(ctx context.Context, id string, attempt int, message string) error
	ApplyCallback(ctx context.Context, cb CallbackRequest) (bool, error)
	Retry(ctx context.Context, batchNo string) (int, error)
	Status(ctx context.Context, batchNo string) (*BatchStatus, error)
}
