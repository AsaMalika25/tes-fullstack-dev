package principal

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"example.com/bulk-document-service/internal/docproc"
)

func TestHTTPClientStatusAndIdempotencyKey(t *testing.T) {
	for _, code := range []int{http.StatusOK, http.StatusAccepted, http.StatusBadRequest, http.StatusServiceUnavailable} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			checked := make(chan bool, 1)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var d docproc.Document
				err := json.NewDecoder(r.Body).Decode(&d)
				checked <- err == nil && r.Method == http.MethodPost && r.Header.Get("Idempotency-Key") == "stable-1" && d.AttemptCount == 2
				w.WriteHeader(code)
			}))
			defer srv.Close()
			c, err := NewHTTPClient(srv.URL)
			if err != nil {
				t.Fatal(err)
			}
			err = c.Submit(context.Background(), docproc.Document{ID: "1", RequestID: "stable-1", AttemptCount: 2, Payload: json.RawMessage(`{}`)})
			if (err != nil) != (code >= 300) {
				t.Fatalf("code=%d err=%v", code, err)
			}
			if !<-checked {
				t.Fatal("invalid request fields")
			}
		})
	}
}

func TestHTTPClientCancellation(t *testing.T) {
	entered, exited := make(chan struct{}), make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		close(entered)
		select {
		case <-r.Context().Done():
			close(exited)
		case <-release:
		}
	}))
	defer srv.Close()
	defer close(release)
	c, err := NewHTTPClient(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- c.Submit(ctx, docproc.Document{Payload: json.RawMessage(`{}`)}) }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("server did not receive request")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("request did not stop")
	}
	select {
	case <-exited:
	case <-time.After(5 * time.Second):
		t.Fatal("server request leaked")
	}
}

func TestInvalidPrincipalURL(t *testing.T) {
	for _, u := range []string{"", ":bad", "file:///tmp/data", "https:///missing-host"} {
		if _, err := NewHTTPClient(u); !errors.Is(err, docproc.ErrInvalidInput) {
			t.Fatalf("url=%q err=%v", u, err)
		}
	}
}
