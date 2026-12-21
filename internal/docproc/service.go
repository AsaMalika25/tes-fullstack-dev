package docproc

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

type Service struct {
	repo          Repository
	client        PrincipalClient
	slots         chan struct{}
	submitTimeout time.Duration
}

func NewService(repo Repository, client PrincipalClient) *Service {
	return &Service{repo: repo, client: client, slots: make(chan struct{}, MaxConcurrent), submitTimeout: 5 * time.Second}
}

func (s *Service) CreateBatch(ctx context.Context, batchNo string, docs []Document) (*Batch, error) {
	b, err := s.repo.Create(ctx, batchNo, docs)
	if err != nil {
		return nil, fmt.Errorf("create batch %q: %w", batchNo, err)
	}
	return b, nil
}

// ProcessBatch waits for ALL its workers before returning, including on cancellation.
// Its snapshot is safe to overlap with other ProcessBatch calls: Claim is authoritative.
func (s *Service) ProcessBatch(ctx context.Context, batchNo string) error {
	ids, err := s.repo.PendingIDs(ctx, batchNo)
	if err != nil {
		return fmt.Errorf("list pending in %q: %w", batchNo, err)
	}
	jobs := make(chan string)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var combined error
	for i := 0; i < min(MaxConcurrent, len(ids)); i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for id := range jobs {
				if err := s.ProcessDocument(ctx, id); err != nil {
					mu.Lock()
					combined = errors.Join(combined, err)
					mu.Unlock()
				}
			}
		}()
	}
feed:
	for _, id := range ids {
		select {
		case <-ctx.Done():
			break feed
		case jobs <- id:
		}
	}
	close(jobs)
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("process batch %q: %w", batchNo, err)
	}
	return combined
}

func (s *Service) ProcessDocument(ctx context.Context, documentID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// Acquire BEFORE claiming. Waiting documents remain PENDING on cancellation.
	select {
	case <-ctx.Done():
		return ctx.Err()
	case s.slots <- struct{}{}:
	}
	defer func() { <-s.slots }()
	if err := ctx.Err(); err != nil {
		return err
	}
	doc, claimed, err := s.repo.Claim(ctx, documentID)
	if err != nil {
		return fmt.Errorf("claim %q: %w", documentID, err)
	}
	if !claimed {
		return nil
	}

	// The repository lock is already released; callbacks can arrive during Submit.
	submitCtx, cancel := context.WithTimeout(ctx, s.submitTimeout)
	err = s.client.Submit(submitCtx, doc)
	cancel()
	if err == nil {
		return nil
	} // Leave PROCESSING until the callback arrives.

	// Cleanup must run even if the original context was cancelled.
	cleanupCtx, cleanupCancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cleanupCancel()
	cleanupErr := s.repo.Fail(cleanupCtx, doc.ID, doc.AttemptCount, err.Error())
	if cleanupErr != nil {
		return errors.Join(fmt.Errorf("submit %q: %w: %w", doc.ID, ErrPrincipal, err), fmt.Errorf("record failure: %w", cleanupErr))
	}
	return fmt.Errorf("submit %q attempt %d: %w: %w", doc.ID, doc.AttemptCount, ErrPrincipal, err)
}

func (s *Service) HandleCallback(ctx context.Context, cb CallbackRequest) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if strings.TrimSpace(cb.CallbackID) == "" || len(cb.CallbackID) > 128 || strings.TrimSpace(cb.DocumentID) == "" || cb.AttemptCount < 0 || cb.AttemptCount > MaxAttempts || (cb.Status != StatusSuccess && cb.Status != StatusFailed) {
		return fmt.Errorf("callback fields: %w", ErrInvalidInput)
	}
	if _, err := s.repo.ApplyCallback(ctx, cb); err != nil {
		return fmt.Errorf("callback %q: %w", cb.CallbackID, err)
	}
	return nil
}

func (s *Service) RetryFailed(ctx context.Context, batchNo string) (int, error) {
	n, err := s.repo.Retry(ctx, batchNo)
	if err != nil {
		return 0, fmt.Errorf("retry batch %q: %w", batchNo, err)
	}
	return n, nil
}

func (s *Service) GetBatchStatus(ctx context.Context, batchNo string) (*BatchStatus, error) {
	status, err := s.repo.Status(ctx, batchNo)
	if err != nil {
		return nil, fmt.Errorf("status batch %q: %w", batchNo, err)
	}
	return status, nil
}
