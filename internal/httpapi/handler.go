package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"example.com/bulk-document-service/internal/docproc"
)

type API struct {
	service *docproc.Service
	repo    docproc.Repository
}

func NewHandler(service *docproc.Service, repo docproc.Repository) http.Handler {
	a := &API{service: service, repo: repo}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		storage := "memory"
		if pg, ok := repo.(*docproc.PostgresRepository); ok {
			storage = "postgres"
			ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
			defer cancel()
			if err := pg.Ping(ctx); err != nil {
				writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "unavailable", "storage": storage})
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "storage": storage})
	})
	mux.HandleFunc("POST /batches", a.create)
	mux.HandleFunc("GET /batches/{batchNo}", a.status)
	mux.HandleFunc("GET /batches/{batchNo}/documents", a.documents)
	mux.HandleFunc("POST /batches/{batchNo}/process", a.process)
	mux.HandleFunc("POST /batches/{batchNo}/retry", a.retry)
	mux.HandleFunc("POST /callbacks", a.callback)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		mux.ServeHTTP(w, r.WithContext(ctx))
	})
}

func decode(w http.ResponseWriter, r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	defer r.Body.Close()
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(dst); err != nil {
		return err
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return docproc.ErrInvalidInput
	}
	return nil
}

func writeJSON(w http.ResponseWriter, code int, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(data)
}

func writeError(w http.ResponseWriter, err error) {
	code := http.StatusInternalServerError
	switch {
	case errors.Is(err, docproc.ErrInvalidInput):
		code = http.StatusBadRequest
	case errors.Is(err, docproc.ErrBatchNotFound), errors.Is(err, docproc.ErrDocumentNotFound):
		code = http.StatusNotFound
	case errors.Is(err, docproc.ErrBatchExists), errors.Is(err, docproc.ErrCallbackConflict), errors.Is(err, docproc.ErrInvalidTransition):
		code = http.StatusConflict
	case errors.Is(err, context.DeadlineExceeded):
		code = http.StatusGatewayTimeout
	case errors.Is(err, context.Canceled):
		code = http.StatusRequestTimeout
	case errors.Is(err, docproc.ErrPrincipal):
		code = http.StatusBadGateway
	}
	writeJSON(w, code, map[string]string{"error": err.Error()})
}

func (a *API) create(w http.ResponseWriter, r *http.Request) {
	var in struct {
		BatchNo   string `json:"batch_no"`
		Documents []struct {
			DocumentNo string          `json:"document_no"`
			Payload    json.RawMessage `json:"payload"`
		} `json:"documents"`
	}
	if err := decode(w, r, &in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON or unknown field: " + err.Error()})
		return
	}
	if len(in.Documents) > 1000 {
		writeError(w, docproc.ErrInvalidInput)
		return
	}
	docs := make([]docproc.Document, 0, len(in.Documents))
	for _, d := range in.Documents {
		docs = append(docs, docproc.Document{DocumentNo: d.DocumentNo, Payload: d.Payload})
	}
	b, err := a.service.CreateBatch(r.Context(), in.BatchNo, docs)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, b)
}

func (a *API) status(w http.ResponseWriter, r *http.Request) {
	s, err := a.service.GetBatchStatus(r.Context(), r.PathValue("batchNo"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s)
}

func (a *API) documents(w http.ResponseWriter, r *http.Request) {
	b, err := a.repo.Batch(r.Context(), r.PathValue("batchNo"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, b)
}

func (a *API) process(w http.ResponseWriter, r *http.Request) {
	if err := a.service.ProcessBatch(r.Context(), r.PathValue("batchNo")); err != nil {
		writeError(w, err)
		return
	}
	a.status(w, r)
}

func (a *API) retry(w http.ResponseWriter, r *http.Request) {
	n, err := a.service.RetryFailed(r.Context(), r.PathValue("batchNo"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"retried": n})
}

func (a *API) callback(w http.ResponseWriter, r *http.Request) {
	var cb docproc.CallbackRequest
	if err := decode(w, r, &cb); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid callback JSON: " + err.Error()})
		return
	}
	if err := a.service.HandleCallback(r.Context(), cb); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
