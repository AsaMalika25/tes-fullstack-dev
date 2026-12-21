package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"example.com/bulk-document-service/internal/docproc"
	"example.com/bulk-document-service/internal/principal"
)

func call(h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	h.ServeHTTP(w, req)
	return w
}

func TestHTTPWorkflow(t *testing.T) {
	r := docproc.NewMemoryRepository()
	s := docproc.NewService(r, principal.DemoClient{})
	h := NewHandler(s, r)
	w := call(h, "POST", "/batches", `{"batch_no":"A","documents":[{"document_no":"INV-1","payload":{"amount":10}}]}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	var b docproc.Batch
	if err := json.Unmarshal(w.Body.Bytes(), &b); err != nil {
		t.Fatal(err)
	}
	if w := call(h, "POST", "/batches/A/process", ""); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	cb := fmt.Sprintf(`{"callback_id":"event-1","document_id":%q,"status":"SUCCESS","attempt_count":1}`, b.Documents[0].ID)
	for i := 0; i < 2; i++ {
		if w := call(h, "POST", "/callbacks", cb); w.Code != 200 {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
	}
	w = call(h, "GET", "/batches/A", "")
	var st docproc.BatchStatus
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if w.Code != 200 || st.Status != docproc.BatchCompleted || st.Counts[docproc.StatusSuccess] != 1 {
		t.Fatalf("status=%+v", st)
	}
	w = call(h, "GET", "/batches/A/documents", "")
	if w.Code != 200 {
		t.Fatal(w.Code)
	}
	w = call(h, "POST", "/batches/A/retry", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"retried":0`) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestHTTPValidationAndErrors(t *testing.T) {
	r := docproc.NewMemoryRepository()
	s := docproc.NewService(r, principal.DemoClient{})
	h := NewHandler(s, r)
	for _, tc := range []struct {
		name, method, path, body string
		want                     int
	}{
		{"missing", "GET", "/batches/missing", "", 404},
		{"malformed", "POST", "/batches", `{`, 400},
		{"unknown field", "POST", "/batches", `{"batch_no":"A","extra":1}`, 400},
		{"multiple JSON", "POST", "/batches", `{} {}`, 400},
		{"empty documents", "POST", "/batches", `{"batch_no":"A","documents":[]}`, 400},
		{"invalid callback status", "POST", "/callbacks", `{"callback_id":"x","document_id":"x","status":"PENDING"}`, 400},
		{"missing document", "POST", "/callbacks", `{"callback_id":"x","document_id":"missing","status":"SUCCESS"}`, 404},
		{"body too large", "POST", "/callbacks", `{"callback_id":"` + strings.Repeat("x", (1<<20)+1) + `"}`, 400},
		{"create", "POST", "/batches", `{"batch_no":"A","documents":[{"document_no":"INV","payload":{"reject":true}}]}`, 201},
		{"duplicate batch", "POST", "/batches", `{"batch_no":"A","documents":[{"document_no":"INV","payload":{}}]}`, 409},
		{"upstream reject", "POST", "/batches/A/process", "", 502},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := call(h, tc.method, tc.path, tc.body)
			if w.Code != tc.want {
				t.Fatalf("got %d want %d: %s", w.Code, tc.want, w.Body)
			}
		})
	}
}
