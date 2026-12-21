package docproc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type clientFunc func(context.Context, Document) error

func (f clientFunc) Submit(ctx context.Context, d Document) error { return f(ctx, d) }

func seed(t testing.TB, s *Service, no string, count int) *Batch {
	t.Helper()
	docs := make([]Document, count)
	for i := range docs {
		docs[i] = Document{ID: fmt.Sprintf("%s-doc-%03d", no, i), DocumentNo: fmt.Sprintf("INV-%03d", i), Payload: json.RawMessage(`{"amount":10}`)}
	}
	b, err := s.CreateBatch(context.Background(), no, docs)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The timer is a deadlock guard, never a synchronization mechanism.
func await[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for test barrier")
	}
	var zero T
	return zero
}

func snapshot(t *testing.T, r *MemoryRepository, no string) *Batch {
	t.Helper()
	b, err := r.Batch(context.Background(), no)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestGlobalConcurrencyAcrossBatches(t *testing.T) {
	r := NewMemoryRepository()
	gate := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(gate) }) }
	t.Cleanup(release)
	entered := make(chan struct{}, 40)
	var inflight, maximum, calls atomic.Int32
	client := clientFunc(func(ctx context.Context, d Document) error {
		n := inflight.Add(1)
		defer inflight.Add(-1)
		calls.Add(1)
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
	seed(t, s, "A", 20)
	seed(t, s, "B", 20)
	done := make(chan error, 2)
	for _, no := range []string{"A", "B"} {
		go func(no string) { done <- s.ProcessBatch(context.Background(), no) }(no)
	}
	for i := 0; i < MaxConcurrent; i++ {
		await(t, entered)
	}
	if got := inflight.Load(); got != MaxConcurrent {
		t.Errorf("inflight = %d", got)
	}
	release()
	for i := 0; i < 2; i++ {
		if err := await(t, done); err != nil {
			t.Fatal(err)
		}
	}
	if maximum.Load() != MaxConcurrent || calls.Load() != 40 || inflight.Load() != 0 {
		t.Fatalf("max=%d calls=%d active=%d", maximum.Load(), calls.Load(), inflight.Load())
	}
}

func TestRetryStopsAtThreeAttempts(t *testing.T) {
	r := NewMemoryRepository()
	var mu sync.Mutex
	calls := make(map[string]int)
	s := NewService(r, clientFunc(func(ctx context.Context, d Document) error {
		mu.Lock()
		calls[d.ID]++
		mu.Unlock()
		return errors.New("Principal unavailable")
	}))
	seed(t, s, "A", 4)
	for round := 0; round < 5; round++ {
		err := s.ProcessBatch(context.Background(), "A")
		if round < 3 && !errors.Is(err, ErrPrincipal) {
			t.Fatalf("round %d error %v", round, err)
		}
		if round >= 3 && err != nil {
			t.Fatal(err)
		}
		n, err := s.RetryFailed(context.Background(), "A")
		if err != nil {
			t.Fatal(err)
		}
		want := 0
		if round < 2 {
			want = 4
		}
		if n != want {
			t.Fatalf("round %d retries=%d want=%d", round, n, want)
		}
	}
	for _, d := range snapshot(t, r, "A").Documents {
		if d.AttemptCount != 3 || d.Status != StatusFailed || calls[d.ID] != 3 {
			t.Fatalf("unexpected doc=%+v calls=%d", d, calls[d.ID])
		}
	}
	st, err := s.GetBatchStatus(context.Background(), "A")
	if err != nil {
		t.Fatal(err)
	}
	if !st.Done || st.Status != BatchCompleted || st.Counts[StatusFailed] != 4 {
		t.Fatalf("status=%+v", st)
	}
}

func TestAtomicClaimForSameDocument(t *testing.T) {
	var calls atomic.Int32
	r := NewMemoryRepository()
	s := NewService(r, clientFunc(func(context.Context, Document) error { calls.Add(1); return nil }))
	b := seed(t, s, "A", 1)
	start := make(chan struct{})
	results := make(chan error, 100)
	for i := 0; i < 100; i++ {
		go func() { <-start; results <- s.ProcessDocument(context.Background(), b.Documents[0].ID) }()
	}
	close(start)
	for i := 0; i < 100; i++ {
		if err := await(t, results); err != nil {
			t.Fatal(err)
		}
	}
	if calls.Load() != 1 || snapshot(t, r, "A").Documents[0].AttemptCount != 1 {
		t.Fatal("duplicate processing")
	}
}

func TestDuplicateCallbacksSequentialAndParallel(t *testing.T) {
	r := NewMemoryRepository()
	s := NewService(r, clientFunc(func(context.Context, Document) error { return nil }))
	b := seed(t, s, "A", 1)
	ctx := context.Background()
	if err := s.ProcessBatch(ctx, "A"); err != nil {
		t.Fatal(err)
	}
	cb := CallbackRequest{CallbackID: "event-1", DocumentID: b.Documents[0].ID, Status: StatusSuccess, AttemptCount: 1}
	for i := 0; i < 5; i++ {
		if err := s.HandleCallback(ctx, cb); err != nil {
			t.Fatal(err)
		}
	}
	results := make(chan error, 100)
	for i := 0; i < 100; i++ {
		go func() { results <- s.HandleCallback(ctx, cb) }()
	}
	for i := 0; i < 100; i++ {
		if err := await(t, results); err != nil {
			t.Fatal(err)
		}
	}
	n, err := r.CallbackCount(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 || snapshot(t, r, "A").Documents[0].Status != StatusSuccess {
		t.Fatal("duplicate callback had extra effects")
	}
	cb.Status = StatusFailed
	if err := s.HandleCallback(ctx, cb); !errors.Is(err, ErrCallbackConflict) {
		t.Fatalf("conflicting event error: %v", err)
	}
}

func TestLateFailureNeverOverwritesSuccess(t *testing.T) {
	r := NewMemoryRepository()
	s := NewService(r, clientFunc(func(context.Context, Document) error { return nil }))
	b := seed(t, s, "A", 1)
	ctx := context.Background()
	if err := s.ProcessBatch(ctx, "A"); err != nil {
		t.Fatal(err)
	}
	for i, status := range []DocStatus{StatusSuccess, StatusFailed} {
		if err := s.HandleCallback(ctx, CallbackRequest{CallbackID: fmt.Sprint(i), DocumentID: b.Documents[0].ID, Status: status}); err != nil {
			t.Fatal(err)
		}
	}
	if got := snapshot(t, r, "A").Documents[0].Status; got != StatusSuccess {
		t.Fatalf("status=%s", got)
	}
}

func TestCallbackDuringSubmitWinsOverSubmitFailure(t *testing.T) {
	r := NewMemoryRepository()
	var s *Service
	s = NewService(r, clientFunc(func(ctx context.Context, d Document) error {
		if err := s.HandleCallback(ctx, CallbackRequest{CallbackID: "early", DocumentID: d.ID, Status: StatusSuccess}); err != nil {
			return err
		}
		return errors.New("connection lost after Principal accepted")
	}))
	seed(t, s, "A", 1)
	if err := s.ProcessBatch(context.Background(), "A"); !errors.Is(err, ErrPrincipal) {
		t.Fatal(err)
	}
	d := snapshot(t, r, "A").Documents[0]
	if d.Status != StatusSuccess || d.LastError != "" {
		t.Fatalf("doc=%+v", d)
	}
}

func TestCancellationJoinsWorkersAndLeavesUnstartedPending(t *testing.T) {
	r := NewMemoryRepository()
	entered := make(chan struct{}, 20)
	var active atomic.Int32
	s := NewService(r, clientFunc(func(ctx context.Context, d Document) error {
		active.Add(1)
		defer active.Add(-1)
		entered <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	}))
	seed(t, s, "A", 20)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.ProcessBatch(ctx, "A") }()
	for i := 0; i < 3; i++ {
		await(t, entered)
	}
	cancel()
	if err := await(t, done); !errors.Is(err, context.Canceled) {
		t.Fatalf("error=%v", err)
	}
	if active.Load() != 0 {
		t.Fatal("Submit worker leaked")
	}
	pending, failed := 0, 0
	for _, d := range snapshot(t, r, "A").Documents {
		switch d.Status {
		case StatusPending:
			pending++
		case StatusFailed:
			failed++
		default:
			t.Fatalf("unrecoverable document: %+v", d)
		}
	}
	if pending != 17 || failed != 3 {
		t.Fatalf("pending=%d failed=%d", pending, failed)
	}
	if len(s.slots) != 0 {
		t.Fatal("semaphore slot leaked")
	}
}

func TestSubmitDeadlineIsRecordedAndSlotReleased(t *testing.T) {
	r := NewMemoryRepository()
	var active atomic.Int32
	s := NewService(r, clientFunc(func(ctx context.Context, d Document) error {
		active.Add(1)
		defer active.Add(-1)
		<-ctx.Done()
		return ctx.Err()
	}))
	s.submitTimeout = 10 * time.Millisecond // Set before use; no shared mutation during processing.
	seed(t, s, "A", 1)
	if err := s.ProcessBatch(context.Background(), "A"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error=%v", err)
	}
	d := snapshot(t, r, "A").Documents[0]
	if d.Status != StatusFailed || d.AttemptCount != 1 || active.Load() != 0 || len(s.slots) != 0 {
		t.Fatalf("doc=%+v active=%d", d, active.Load())
	}
}

func TestSuccessIsNotSubmittedAgain(t *testing.T) {
	r := NewMemoryRepository()
	var calls atomic.Int32
	s := NewService(r, clientFunc(func(context.Context, Document) error { calls.Add(1); return nil }))
	b := seed(t, s, "A", 20)
	ctx := context.Background()
	if err := s.ProcessBatch(ctx, "A"); err != nil {
		t.Fatal(err)
	}
	for _, d := range b.Documents {
		if err := s.HandleCallback(ctx, CallbackRequest{CallbackID: "ok-" + d.ID, DocumentID: d.ID, Status: StatusSuccess}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.ProcessBatch(ctx, "A"); err != nil {
		t.Fatal(err)
	}
	if n, err := s.RetryFailed(ctx, "A"); err != nil || n != 0 {
		t.Fatalf("retry %d %v", n, err)
	}
	if calls.Load() != 20 {
		t.Fatalf("calls=%d", calls.Load())
	}
}

func TestMixedConcurrentOperations(t *testing.T) {
	r := NewMemoryRepository()
	s := NewService(r, clientFunc(func(context.Context, Document) error { return nil }))
	b := seed(t, s, "A", 20)
	ctx := context.Background()
	if err := s.ProcessBatch(ctx, "A"); err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	done := make(chan error, 5)
	for worker := 0; worker < 5; worker++ {
		go func(worker int) {
			<-start
			for i := 0; i < 100; i++ {
				var err error
				switch worker {
				case 0:
					err = s.ProcessBatch(ctx, "A")
				case 1:
					_, err = s.RetryFailed(ctx, "A")
				case 2:
					_, err = s.GetBatchStatus(ctx, "A")
				case 3, 4:
					status := StatusFailed
					if worker == 4 {
						status = StatusSuccess
					}
					err = s.HandleCallback(ctx, CallbackRequest{CallbackID: fmt.Sprintf("%d-%d", worker, i), DocumentID: b.Documents[i%20].ID, Status: status})
				}
				if err != nil {
					done <- err
					return
				}
			}
			done <- nil
		}(worker)
	}
	close(start)
	for i := 0; i < 5; i++ {
		if err := await(t, done); err != nil {
			t.Fatal(err)
		}
	}
	st, err := s.GetBatchStatus(ctx, "A")
	if err != nil {
		t.Fatal(err)
	}
	if st.Counts[StatusSuccess] != 20 || !st.Done {
		t.Fatalf("status=%+v", st)
	}
	for _, d := range snapshot(t, r, "A").Documents {
		if d.AttemptCount > 3 {
			t.Fatal("attempt cap exceeded")
		}
	}
}

func TestStaleFailureAndOldSubmitResultCannotFailNewAttempt(t *testing.T) {
	r := NewMemoryRepository()
	s := NewService(r, clientFunc(func(context.Context, Document) error { return nil }))
	b := seed(t, s, "A", 1)
	id := b.Documents[0].ID
	ctx := context.Background()
	if err := s.ProcessBatch(ctx, "A"); err != nil {
		t.Fatal(err)
	}
	if err := s.HandleCallback(ctx, CallbackRequest{CallbackID: "fail-1", DocumentID: id, Status: StatusFailed, AttemptCount: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RetryFailed(ctx, "A"); err != nil {
		t.Fatal(err)
	}
	if err := s.ProcessBatch(ctx, "A"); err != nil {
		t.Fatal(err)
	}
	if err := s.HandleCallback(ctx, CallbackRequest{CallbackID: "late-fail-1", DocumentID: id, Status: StatusFailed, AttemptCount: 1}); err != nil {
		t.Fatal(err)
	}
	if err := r.Fail(ctx, id, 1, "late I/O error"); err != nil {
		t.Fatal(err)
	}
	d := snapshot(t, r, "A").Documents[0]
	if d.Status != StatusProcessing || d.AttemptCount != 2 {
		t.Fatalf("doc=%+v", d)
	}
	// Success from attempt 1 is still authoritative.
	if err := s.HandleCallback(ctx, CallbackRequest{CallbackID: "late-success", DocumentID: id, Status: StatusSuccess, AttemptCount: 1}); err != nil {
		t.Fatal(err)
	}
	if snapshot(t, r, "A").Documents[0].Status != StatusSuccess {
		t.Fatal("lost authoritative success")
	}
}

func TestValidationErrorsAndSnapshotIsolation(t *testing.T) {
	r := NewMemoryRepository()
	s := NewService(r, clientFunc(func(context.Context, Document) error { return nil }))
	ctx := context.Background()
	for _, tc := range []struct {
		name, no string
		docs     []Document
	}{
		{"blank", "", []Document{{DocumentNo: "x", Payload: json.RawMessage(`{}`)}}},
		{"empty", "A", nil},
		{"invalid json", "A", []Document{{DocumentNo: "x", Payload: json.RawMessage(`{`)}}},
		{"duplicate number", "A", []Document{{DocumentNo: "x", Payload: json.RawMessage(`{}`)}, {DocumentNo: "x", Payload: json.RawMessage(`{}`)}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := s.CreateBatch(ctx, tc.no, tc.docs); !errors.Is(err, ErrInvalidInput) {
				t.Fatal(err)
			}
		})
	}
	b := seed(t, s, "A", 1)
	b.Documents[0].Payload[0] = 'X'
	b.Documents[0].Status = StatusSuccess
	if d := snapshot(t, r, "A").Documents[0]; !json.Valid(d.Payload) || d.Status != StatusPending {
		t.Fatal("snapshot aliases repository state")
	}
	if _, err := s.CreateBatch(ctx, "A", []Document{{DocumentNo: "x", Payload: json.RawMessage(`{}`)}}); !errors.Is(err, ErrBatchExists) {
		t.Fatal(err)
	}
	if err := s.ProcessBatch(ctx, "missing"); !errors.Is(err, ErrBatchNotFound) {
		t.Fatal(err)
	}
	if err := s.ProcessDocument(ctx, "missing"); !errors.Is(err, ErrDocumentNotFound) {
		t.Fatal(err)
	}
	if err := s.HandleCallback(ctx, CallbackRequest{CallbackID: "early", DocumentID: b.Documents[0].ID, Status: StatusSuccess}); !errors.Is(err, ErrInvalidTransition) {
		t.Fatal(err)
	}
	if n, _ := r.CallbackCount(ctx); n != 0 {
		t.Fatal("invalid callback was recorded")
	}
}

func TestAllOperationsRespectPreCanceledContext(t *testing.T) {
	r := NewMemoryRepository()
	s := NewService(r, clientFunc(func(context.Context, Document) error { t.Fatal("unexpected Submit"); return nil }))
	b := seed(t, s, "A", 1)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	checks := []func() error{
		func() error { _, err := s.CreateBatch(ctx, "B", b.Documents); return err },
		func() error { return s.ProcessBatch(ctx, "A") },
		func() error { return s.ProcessDocument(ctx, b.Documents[0].ID) },
		func() error {
			return s.HandleCallback(ctx, CallbackRequest{CallbackID: "x", DocumentID: b.Documents[0].ID, Status: StatusSuccess})
		},
		func() error { _, err := s.RetryFailed(ctx, "A"); return err },
		func() error { _, err := s.GetBatchStatus(ctx, "A"); return err },
	}
	for i, check := range checks {
		if err := check(); !errors.Is(err, context.Canceled) {
			t.Fatalf("operation %d: %v", i, err)
		}
	}
}

func BenchmarkProcessBatch20(b *testing.B) {
	for i := 0; i < b.N; i++ {
		r := NewMemoryRepository()
		s := NewService(r, clientFunc(func(context.Context, Document) error { return nil }))
		seed(b, s, "A", 20)
		if err := s.ProcessBatch(context.Background(), "A"); err != nil {
			b.Fatal(err)
		}
	}
}
