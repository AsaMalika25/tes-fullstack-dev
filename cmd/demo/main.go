package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

	"example.com/bulk-document-service/internal/docproc"
	"example.com/bulk-document-service/internal/principal"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	ctx := context.Background()
	repo := docproc.NewMemoryRepository()
	s := docproc.NewService(repo, principal.DemoClient{})
	_, err := s.CreateBatch(ctx, "BATCH-DEMO", []docproc.Document{
		{ID: "doc-001", DocumentNo: "INV-001", Payload: json.RawMessage(`{"amount":100000}`)},
		{ID: "doc-002", DocumentNo: "INV-002", Payload: json.RawMessage(`{"amount":200000,"fail_first":true}`)},
	})
	if err != nil {
		return err
	}
	show := func(label string) error {
		st, err := s.GetBatchStatus(ctx, "BATCH-DEMO")
		if err != nil {
			return err
		}
		data, _ := json.Marshal(st)
		fmt.Printf("%s\n%s\n\n", label, data)
		return nil
	}
	if err := show("1. Batch dibuat; kedua dokumen masih PENDING."); err != nil {
		return err
	}
	if err := s.ProcessBatch(ctx, "BATCH-DEMO"); err != nil {
		fmt.Printf("2. Kegagalan simulasi yang disengaja: %v\n\n", err)
	}
	if err := show("3. Dokumen pertama menunggu callback; dokumen kedua FAILED."); err != nil {
		return err
	}
	cb := docproc.CallbackRequest{CallbackID: "event-001", DocumentID: "doc-001", Status: docproc.StatusSuccess, AttemptCount: 1}
	if err := s.HandleCallback(ctx, cb); err != nil {
		return err
	}
	if err := s.HandleCallback(ctx, cb); err != nil {
		return err
	} // Same event = no extra effect.
	n, err := s.RetryFailed(ctx, "BATCH-DEMO")
	if err != nil {
		return err
	}
	fmt.Printf("4. Callback pertama dikirim dua kali. Dokumen untuk retry: %d.\n\n", n)
	if err := s.ProcessBatch(ctx, "BATCH-DEMO"); err != nil {
		return err
	}
	if err := s.HandleCallback(ctx, docproc.CallbackRequest{CallbackID: "event-002", DocumentID: "doc-002", Status: docproc.StatusSuccess, AttemptCount: 2}); err != nil {
		return err
	}
	if err := s.HandleCallback(ctx, docproc.CallbackRequest{CallbackID: "late-failure", DocumentID: "doc-001", Status: docproc.StatusFailed, AttemptCount: 1}); err != nil {
		return err
	}
	return show("5. Selesai. Callback FAILED terlambat tidak mengubah SUCCESS.")
}
