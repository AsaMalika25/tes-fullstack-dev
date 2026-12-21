//go:build integration

package docproc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	schema "example.com/bulk-document-service/db"
)

// Each test owns a schema; the database is never truncated or dropped. Every pool
// connection receives search_path through its DSN, not a session-only SET command.
func postgresFixture(t *testing.T) (*PostgresRepository, string) {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Fatal("integration tests require TEST_DATABASE_URL (a dedicated PostgreSQL test database URL)")
	}
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
		t.Fatal("TEST_DATABASE_URL must be a postgres:// or postgresql:// URL")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	admin, err := OpenPostgresRepository(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	name, err := randomID("test_")
	if err != nil {
		admin.Close()
		t.Fatal(err)
	}
	if _, err = admin.db.ExecContext(ctx, `CREATE SCHEMA `+name); err != nil {
		admin.Close()
		t.Fatal(err)
	}
	var repo *PostgresRepository
	t.Cleanup(func() {
		if repo != nil {
			_ = repo.Close()
		}
		cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := admin.db.ExecContext(cleanup, `DROP SCHEMA `+name+` CASCADE`); err != nil {
			t.Error(err)
		}
		_ = admin.Close()
	})
	q := u.Query()
	q.Set("search_path", name)
	u.RawQuery = q.Encode()
	repo, err = OpenPostgresRepository(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	if err := schema.Apply(ctx, repo.db); err != nil {
		t.Fatal(err)
	}
	return repo, u.String()
}

func postgresSeed(t *testing.T, s *Service, no string, n int) *Batch {
	t.Helper()
	docs := make([]Document, n)
	for i := range docs {
		docs[i] = Document{DocumentNo: fmt.Sprintf("INV-%03d", i), Payload: json.RawMessage(`{"amount":10}`)}
	}
	b, err := s.CreateBatch(context.Background(), no, docs)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func postgresSnapshot(t *testing.T, r *PostgresRepository, no string) *Batch {
	t.Helper()
	b, err := r.Batch(context.Background(), no)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestPostgresPersistenceValidationAndSnapshots(t *testing.T) {
	r, dsn := postgresFixture(t)
	ctx := context.Background()
	s := NewService(r, clientFunc(func(context.Context, Document) error { return nil }))
	b := postgresSeed(t, s, "persist", 2)
	if b.ID == "" || b.Documents[0].ID == "" || b.Documents[0].RequestID == "" {
		t.Fatal("database must assign IDs")
	}
	if _, err := s.CreateBatch(ctx, "persist", []Document{{DocumentNo: "x", Payload: json.RawMessage(`{}`)}}); !errors.Is(err, ErrBatchExists) {
		t.Fatalf("duplicate: %v", err)
	}
	invalid := [][]Document{
		nil,
		{{DocumentNo: "x", Payload: json.RawMessage(`{}`)}, {DocumentNo: "x", Payload: json.RawMessage(`{}`)}},
		{{DocumentNo: "ok", Payload: json.RawMessage(`{}`)}, {DocumentNo: "bad", Payload: json.RawMessage(`broken`)}},
		{{ID: "custom-id", DocumentNo: "x", Payload: json.RawMessage(`{}`)}},
	}
	for i, docs := range invalid {
		no := fmt.Sprintf("invalid-%d", i)
		if _, err := s.CreateBatch(ctx, no, docs); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("invalid %d: %v", i, err)
		}
		if _, err := r.Batch(ctx, no); !errors.Is(err, ErrBatchNotFound) {
			t.Fatalf("partial batch: %v", err)
		}
	}
	// Force failure after INSERT batches and one document to prove real SQL rollback.
	if _, err := r.db.ExecContext(ctx, `ALTER TABLE documents ADD CONSTRAINT test_reject CHECK(document_no <> 'reject')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateBatch(ctx, "rollback", []Document{{DocumentNo: "ok", Payload: json.RawMessage(`{}`)}, {DocumentNo: "reject", Payload: json.RawMessage(`{}`)}}); err == nil {
		t.Fatal("expected SQL constraint failure")
	}
	if _, err := r.Batch(ctx, "rollback"); !errors.Is(err, ErrBatchNotFound) {
		t.Fatalf("transaction leaked: %v", err)
	}
	st, err := s.GetBatchStatus(ctx, "persist")
	if err != nil || st.Total != 2 || st.Status != BatchPending || st.Counts[StatusPending] != 2 || len(st.Counts) != 4 || st.Done {
		t.Fatalf("status=%+v err=%v", st, err)
	}
	b.Documents[0].Payload[0] = '!'
	if !json.Valid(postgresSnapshot(t, r, "persist").Documents[0].Payload) {
		t.Fatal("payload leaked")
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenPostgresRepository(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	restored := postgresSnapshot(t, reopened, "persist")
	if len(restored.Documents) != 2 || restored.Documents[0].RequestID != b.Documents[0].RequestID {
		t.Fatal("data did not survive connection-pool reopen")
	}
}

func TestPostgresGlobalConcurrencyAndNoDuplicateClaims(t *testing.T) {
	r, _ := postgresFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	gate := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(gate) }) }
	defer release()
	entered := make(chan struct{}, 40)
	var active, maximum, calls atomic.Int32
	var counts sync.Map
	client := clientFunc(func(ctx context.Context, d Document) error {
		value, _ := counts.LoadOrStore(d.ID, new(atomic.Int32))
		value.(*atomic.Int32).Add(1)
		calls.Add(1)
		n := active.Add(1)
		defer active.Add(-1)
		for {
			old := maximum.Load()
			if n <= old || maximum.CompareAndSwap(old, n) {
				break
			}
		}
		entered <- struct{}{}
		select {
		case <-gate:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	s := NewService(r, client)
	a := postgresSeed(t, s, "A", 20)
	postgresSeed(t, s, "B", 20)
	results := make(chan error, 34)
	for _, no := range []string{"A", "B"} {
		go func(no string) { results <- s.ProcessBatch(ctx, no) }(no)
	}
	for i := 0; i < 32; i++ {
		go func() { results <- s.ProcessDocument(ctx, a.Documents[0].ID) }()
	}
	for i := 0; i < MaxConcurrent; i++ {
		await(t, entered)
	}
	if active.Load() != 3 {
		t.Fatal("workers failed to overlap")
	}
	release()
	for i := 0; i < 34; i++ {
		if err := await(t, results); err != nil {
			t.Fatal(err)
		}
	}
	if calls.Load() != 40 || maximum.Load() != 3 || active.Load() != 0 {
		t.Fatalf("calls=%d max=%d active=%d", calls.Load(), maximum.Load(), active.Load())
	}
	counts.Range(func(id, value any) bool {
		if value.(*atomic.Int32).Load() != 1 {
			t.Errorf("duplicate Submit for %s", id)
		}
		return true
	})
	// An external row lock must be skipped immediately; no network request is made.
	c := postgresSeed(t, s, "locked", 1)
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT id FROM documents WHERE id=$1 FOR UPDATE`, c.Documents[0].ID); err != nil {
		t.Fatal(err)
	}
	claimCtx, stop := context.WithTimeout(ctx, 2*time.Second)
	defer stop()
	if _, claimed, err := r.Claim(claimCtx, c.Documents[0].ID); err != nil || claimed {
		t.Fatalf("SKIP LOCKED: claimed=%v err=%v", claimed, err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if _, claimed, err := r.Claim(ctx, c.Documents[0].ID); err != nil || !claimed {
		t.Fatalf("after unlock: claimed=%v err=%v", claimed, err)
	}
}

func TestPostgresRetryLimitBackoffAndFencing(t *testing.T) {
	r, _ := postgresFixture(t)
	ctx := context.Background()
	var calls atomic.Int32
	s := NewService(r, clientFunc(func(context.Context, Document) error { calls.Add(1); return errors.New("rejected") }))
	b := postgresSeed(t, s, "retry", 1)
	id := b.Documents[0].ID
	requestID := b.Documents[0].RequestID
	for attempt := 1; attempt <= 3; attempt++ {
		if err := s.ProcessBatch(ctx, "retry"); !errors.Is(err, ErrPrincipal) {
			t.Fatalf("attempt %d: %v", attempt, err)
		}
		d := postgresSnapshot(t, r, "retry").Documents[0]
		if d.AttemptCount != attempt || d.Status != StatusFailed || d.RequestID != requestID {
			t.Fatalf("attempt state: %+v", d)
		}
		if attempt == 1 {
			if _, err := r.db.ExecContext(ctx, `UPDATE documents SET next_retry_at=now()+interval '1 day' WHERE id=$1`, id); err != nil {
				t.Fatal(err)
			}
			if n, err := s.RetryFailed(ctx, "retry"); err != nil || n != 0 {
				t.Fatalf("early retry %d %v", n, err)
			}
			if _, err := r.db.ExecContext(ctx, `UPDATE documents SET next_retry_at=now()-interval '1 second' WHERE id=$1`, id); err != nil {
				t.Fatal(err)
			}
		}
		want := 1
		if attempt == 3 {
			want = 0
		}
		if n, err := s.RetryFailed(ctx, "retry"); err != nil || n != want {
			t.Fatalf("retry %d: %d %v", attempt, n, err)
		}
	}
	if err := s.ProcessBatch(ctx, "retry"); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 3 {
		t.Fatalf("Submit calls=%d", calls.Load())
	}
	st, err := s.GetBatchStatus(ctx, "retry")
	if err != nil || st.Status != BatchCompleted || !st.Done || st.Counts[StatusFailed] != 1 {
		t.Fatalf("status %+v %v", st, err)
	}
	// Old Submit errors and FAILED callbacks cannot mutate a newer attempt.
	b = postgresSeed(t, s, "fence", 1)
	id = b.Documents[0].ID
	first, ok, err := r.Claim(ctx, id)
	if err != nil || !ok {
		t.Fatalf("claim %v %v", ok, err)
	}
	if err := r.Fail(ctx, id, first.AttemptCount, "first"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Retry(ctx, "fence"); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := r.Claim(ctx, id); err != nil || !ok {
		t.Fatalf("second claim %v %v", ok, err)
	}
	if err := r.Fail(ctx, id, 1, "stale"); err != nil {
		t.Fatal(err)
	}
	if err := s.HandleCallback(ctx, CallbackRequest{CallbackID: "old-failure", DocumentID: id, Status: StatusFailed, AttemptCount: 1}); err != nil {
		t.Fatal(err)
	}
	if d := postgresSnapshot(t, r, "fence").Documents[0]; d.Status != StatusProcessing || d.AttemptCount != 2 {
		t.Fatalf("stale event won %+v", d)
	}
	if err := s.HandleCallback(ctx, CallbackRequest{CallbackID: "old-success", DocumentID: id, Status: StatusSuccess, AttemptCount: 1}); err != nil {
		t.Fatal(err)
	}
	if d := postgresSnapshot(t, r, "fence").Documents[0]; d.Status != StatusSuccess {
		t.Fatalf("success not authoritative %+v", d)
	}
}

func TestPostgresConcurrentCallbacksAtomicityAndSuccessTerminal(t *testing.T) {
	r, _ := postgresFixture(t)
	ctx := context.Background()
	var calls atomic.Int32
	s := NewService(r, clientFunc(func(context.Context, Document) error { calls.Add(1); return nil }))
	b := postgresSeed(t, s, "callbacks", 2)
	id := b.Documents[0].ID
	premature := CallbackRequest{CallbackID: "premature", DocumentID: id, Status: StatusSuccess}
	if err := s.HandleCallback(ctx, premature); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("premature %v", err)
	}
	if err := s.ProcessBatch(ctx, "callbacks"); err != nil {
		t.Fatal(err)
	}
	cb := CallbackRequest{CallbackID: "same", DocumentID: id, Status: StatusSuccess, AttemptCount: 1}
	results := make(chan error, 32)
	for i := 0; i < 32; i++ {
		go func() { results <- s.HandleCallback(ctx, cb) }()
	}
	for i := 0; i < 32; i++ {
		if err := await(t, results); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.HandleCallback(ctx, cb); err != nil {
		t.Fatal(err)
	}
	if n, err := r.CallbackCount(ctx); err != nil || n != 1 {
		t.Fatalf("count=%d err=%v", n, err)
	}
	conflict := cb
	conflict.DocumentID = b.Documents[1].ID
	if err := s.HandleCallback(ctx, conflict); !errors.Is(err, ErrCallbackConflict) {
		t.Fatalf("conflict %v", err)
	}
	late := cb
	late.CallbackID = "late"
	late.Status = StatusFailed
	if err := s.HandleCallback(ctx, late); err != nil {
		t.Fatal(err)
	}
	if err := s.ProcessBatch(ctx, "callbacks"); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 || postgresSnapshot(t, r, "callbacks").Documents[0].Status != StatusSuccess {
		t.Fatal("SUCCESS processed again or overwritten")
	}
	// A SQL update failure rolls back the callback insert as well.
	otherID := b.Documents[1].ID
	if _, err := r.db.ExecContext(ctx, `ALTER TABLE documents ADD CONSTRAINT test_no_failed CHECK(status <> 'FAILED')`); err != nil {
		t.Fatal(err)
	}
	failed := CallbackRequest{CallbackID: "rollback-event", DocumentID: otherID, Status: StatusFailed}
	if err := s.HandleCallback(ctx, failed); err == nil {
		t.Fatal("expected database update failure")
	}
	var count int
	if err := r.db.QueryRowContext(ctx, `SELECT count(*) FROM document_callbacks WHERE callback_id=$1`, failed.CallbackID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("event escaped rollback %d %v", count, err)
	}
	if d := postgresSnapshot(t, r, "callbacks").Documents[1]; d.Status != StatusProcessing {
		t.Fatalf("rollback state %+v", d)
	}
}

func TestPostgresCancellationTimeoutAndMissingRecords(t *testing.T) {
	r, _ := postgresFixture(t)
	entered := make(chan struct{}, 3)
	var active atomic.Int32
	s := NewService(r, clientFunc(func(ctx context.Context, _ Document) error {
		active.Add(1)
		defer active.Add(-1)
		entered <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	}))
	postgresSeed(t, s, "cancel", 20)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.ProcessBatch(ctx, "cancel") }()
	for i := 0; i < 3; i++ {
		await(t, entered)
	}
	cancel()
	if err := await(t, done); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel result %v", err)
	}
	if active.Load() != 0 || len(s.slots) != 0 {
		t.Fatal("active worker leaked")
	}
	st, err := r.Status(context.Background(), "cancel")
	if err != nil || st.Counts[StatusProcessing] != 0 || st.Counts[StatusPending] != 17 || st.Counts[StatusFailed] != 3 {
		t.Fatalf("cancel state %+v %v", st, err)
	}
	timeoutService := NewService(r, clientFunc(func(ctx context.Context, _ Document) error { <-ctx.Done(); return ctx.Err() }))
	timeoutService.submitTimeout = 10 * time.Millisecond
	postgresSeed(t, timeoutService, "timeout", 1)
	if err := timeoutService.ProcessBatch(context.Background(), "timeout"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timeout %v", err)
	}
	if d := postgresSnapshot(t, r, "timeout").Documents[0]; d.Status != StatusFailed || !strings.Contains(d.LastError, "deadline") {
		t.Fatalf("timeout state %+v", d)
	}
	if _, err := r.PendingIDs(context.Background(), "missing"); !errors.Is(err, ErrBatchNotFound) {
		t.Fatal(err)
	}
	if _, err := r.Retry(context.Background(), "missing"); !errors.Is(err, ErrBatchNotFound) {
		t.Fatal(err)
	}
	if _, err := r.Status(context.Background(), "missing"); !errors.Is(err, ErrBatchNotFound) {
		t.Fatal(err)
	}
	if _, _, err := r.Claim(context.Background(), "9223372036854775807"); !errors.Is(err, ErrDocumentNotFound) {
		t.Fatal(err)
	}
	if err := r.Fail(context.Background(), "9223372036854775807", 1, "x"); !errors.Is(err, ErrDocumentNotFound) {
		t.Fatal(err)
	}
	if _, err := r.ApplyCallback(context.Background(), CallbackRequest{CallbackID: "missing", DocumentID: "9223372036854775807", Status: StatusSuccess}); !errors.Is(err, ErrDocumentNotFound) {
		t.Fatal(err)
	}
	if _, _, err := r.Claim(ctx, "1"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled query %v", err)
	}
}

func TestPostgresMixedConcurrentOperations(t *testing.T) {
	r, _ := postgresFixture(t)
	ctx := context.Background()
	var s *Service
	s = NewService(r, clientFunc(func(ctx context.Context, d Document) error {
		return s.HandleCallback(ctx, CallbackRequest{CallbackID: "success-" + d.ID, DocumentID: d.ID, Status: StatusSuccess, AttemptCount: d.AttemptCount})
	}))
	b := postgresSeed(t, s, "mixed", 20)
	results := make(chan error, 60)
	start := make(chan struct{})
	for i := 0; i < 20; i++ {
		id := b.Documents[i].ID
		go func() { <-start; results <- s.ProcessBatch(ctx, "mixed") }()
		go func() { <-start; _, err := s.RetryFailed(ctx, "mixed"); results <- err }()
		go func() {
			<-start
			_, err := s.GetBatchStatus(ctx, "mixed")
			if err == nil {
				err = s.HandleCallback(ctx, CallbackRequest{CallbackID: "late-" + id, DocumentID: id, Status: StatusFailed})
			}
			if errors.Is(err, ErrInvalidTransition) {
				err = nil
			}
			results <- err
		}()
	}
	close(start)
	for i := 0; i < 60; i++ {
		if err := await(t, results); err != nil {
			t.Fatal(err)
		}
	}
	// Settle any valid retry scheduled between mixed operations.
	if err := s.ProcessBatch(ctx, "mixed"); err != nil {
		t.Fatal(err)
	}
	st, err := s.GetBatchStatus(ctx, "mixed")
	if err != nil || !st.Done || st.Counts[StatusSuccess] != 20 {
		t.Fatalf("final mixed status %+v err=%v", st, err)
	}
}
