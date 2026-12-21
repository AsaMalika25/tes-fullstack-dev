package docproc

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

type memoryBatch struct {
	id  string
	ids []string
}

type MemoryRepository struct {
	mu        sync.Mutex
	batches   map[string]memoryBatch
	documents map[string]Document
	callbacks map[string]CallbackRequest
}

func NewMemoryRepository() *MemoryRepository {
	return &MemoryRepository{batches: make(map[string]memoryBatch), documents: make(map[string]Document), callbacks: make(map[string]CallbackRequest)}
}

func randomID(prefix string) (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate ID: %w", err)
	}
	return prefix + hex.EncodeToString(b[:]), nil
}

func cloneDoc(d Document) Document { d.Payload = append(json.RawMessage(nil), d.Payload...); return d }

func (r *MemoryRepository) Create(ctx context.Context, batchNo string, docs []Document) (*Batch, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(batchNo) == "" || len(batchNo) > 64 || len(docs) == 0 {
		return nil, fmt.Errorf("batch number or empty documents: %w", ErrInvalidInput)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, ok := r.batches[batchNo]; ok {
		return nil, ErrBatchExists
	}
	bid, err := randomID("batch-")
	if err != nil {
		return nil, err
	}
	prepared := make([]Document, 0, len(docs))
	ids, numbers := make(map[string]bool), make(map[string]bool)
	for _, in := range docs {
		if strings.TrimSpace(in.DocumentNo) == "" || len(in.DocumentNo) > 64 || !json.Valid(in.Payload) || numbers[in.DocumentNo] {
			return nil, fmt.Errorf("document number or payload: %w", ErrInvalidInput)
		}
		id := in.ID
		if id == "" {
			id, err = randomID("doc-")
			if err != nil {
				return nil, err
			}
		}
		if _, exists := r.documents[id]; exists || ids[id] || strings.TrimSpace(id) == "" {
			return nil, fmt.Errorf("document ID must be unique: %w", ErrInvalidInput)
		}
		numbers[in.DocumentNo], ids[id] = true, true
		prepared = append(prepared, Document{ID: id, BatchID: bid, DocumentNo: in.DocumentNo, Payload: append(json.RawMessage(nil), in.Payload...), Status: StatusPending, RequestID: id})
	}
	// Validate the whole input first: invalid document N cannot partially create a batch.
	mb := memoryBatch{id: bid, ids: make([]string, 0, len(prepared))}
	for _, d := range prepared {
		r.documents[d.ID] = d
		mb.ids = append(mb.ids, d.ID)
	}
	sort.Strings(mb.ids)
	r.batches[batchNo] = mb
	return r.batchLocked(batchNo, mb), nil
}

func (r *MemoryRepository) batchLocked(no string, b memoryBatch) *Batch {
	out := &Batch{ID: b.id, BatchNo: no, Documents: make([]Document, 0, len(b.ids))}
	for _, id := range b.ids {
		out.Documents = append(out.Documents, cloneDoc(r.documents[id]))
	}
	return out
}

func (r *MemoryRepository) Batch(ctx context.Context, batchNo string) (*Batch, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	b, ok := r.batches[batchNo]
	if !ok {
		return nil, ErrBatchNotFound
	}
	return r.batchLocked(batchNo, b), nil
}

func (r *MemoryRepository) PendingIDs(ctx context.Context, batchNo string) ([]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	b, ok := r.batches[batchNo]
	if !ok {
		return nil, ErrBatchNotFound
	}
	ids := make([]string, 0, len(b.ids))
	for _, id := range b.ids {
		if r.documents[id].Status == StatusPending {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

func (r *MemoryRepository) Claim(ctx context.Context, id string) (Document, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return Document{}, false, err
	}
	d, ok := r.documents[id]
	if !ok {
		return Document{}, false, ErrDocumentNotFound
	}
	if d.Status != StatusPending || d.AttemptCount >= MaxAttempts {
		return Document{}, false, nil
	}
	d.Status, d.AttemptCount, d.LockedAt, d.LastError = StatusProcessing, d.AttemptCount+1, time.Now().UTC(), ""
	r.documents[id] = d
	return cloneDoc(d), true, nil
}

func (r *MemoryRepository) Fail(ctx context.Context, id string, attempt int, message string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	d, ok := r.documents[id]
	if !ok {
		return ErrDocumentNotFound
	}
	// A late Submit result must not overwrite SUCCESS or a newer retry attempt.
	if d.Status == StatusProcessing && d.AttemptCount == attempt {
		d.Status, d.LastError, d.LockedAt = StatusFailed, message, time.Time{}
		r.documents[id] = d
	}
	return nil
}

func (r *MemoryRepository) ApplyCallback(ctx context.Context, cb CallbackRequest) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if old, ok := r.callbacks[cb.CallbackID]; ok {
		if old != cb {
			return false, ErrCallbackConflict
		}
		return false, nil
	}
	d, ok := r.documents[cb.DocumentID]
	if !ok {
		return false, ErrDocumentNotFound
	}
	if cb.Status != StatusSuccess && cb.Status != StatusFailed {
		return false, ErrInvalidInput
	}
	if d.AttemptCount == 0 || cb.AttemptCount > d.AttemptCount {
		return false, ErrInvalidTransition
	}
	// SUCCESS is authoritative even from an older attempt. FAILED is attempt-scoped.
	if d.Status != StatusSuccess {
		if cb.Status == StatusSuccess {
			d.Status, d.LastError, d.LockedAt = StatusSuccess, "", time.Time{}
		} else if d.Status == StatusProcessing && (cb.AttemptCount == 0 || cb.AttemptCount == d.AttemptCount) {
			d.Status, d.LastError, d.LockedAt = StatusFailed, cb.Message, time.Time{}
		}
	}
	// Record event + update state in the SAME critical section, including no-op events.
	r.documents[d.ID], r.callbacks[cb.CallbackID] = d, cb
	return true, nil
}

func (r *MemoryRepository) Retry(ctx context.Context, batchNo string) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	b, ok := r.batches[batchNo]
	if !ok {
		return 0, ErrBatchNotFound
	}
	n := 0
	for _, id := range b.ids {
		d := r.documents[id]
		if d.Status == StatusFailed && d.AttemptCount < MaxAttempts {
			d.Status = StatusPending
			r.documents[id] = d
			n++
		}
	}
	return n, nil
}

func (r *MemoryRepository) Status(ctx context.Context, batchNo string) (*BatchStatus, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	b, ok := r.batches[batchNo]
	if !ok {
		return nil, ErrBatchNotFound
	}
	st := &BatchStatus{BatchNo: batchNo, Total: len(b.ids), Counts: map[DocStatus]int{StatusPending: 0, StatusProcessing: 0, StatusSuccess: 0, StatusFailed: 0}, Done: true}
	started := false
	for _, id := range b.ids {
		d := r.documents[id]
		st.Counts[d.Status]++
		started = started || d.AttemptCount > 0
		if d.Status == StatusPending || d.Status == StatusProcessing || (d.Status == StatusFailed && d.AttemptCount < MaxAttempts) {
			st.Done = false
		}
	}
	switch {
	case st.Done:
		st.Status = BatchCompleted
	case started:
		st.Status = BatchInProgress
	default:
		st.Status = BatchPending
	}
	return st, nil
}

func (r *MemoryRepository) CallbackCount(ctx context.Context) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return len(r.callbacks), nil
}
