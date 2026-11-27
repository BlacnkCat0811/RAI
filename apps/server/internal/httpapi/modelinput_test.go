package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"rai/server/internal/modelinput"
	"rai/server/internal/syncing"
)

type stubModelInputStore struct {
	syncing.Store
	commitCalls int
	revokeCalls int
}

func (s *stubModelInputStore) CommitModelInput(context.Context, syncing.Principal, modelinput.Request) (modelinput.Receipt, error) {
	s.commitCalls++
	return modelinput.Receipt{InputID: "synthetic-input", ContentHash: "synthetic-hash"}, nil
}

func (s *stubModelInputStore) RevokeModelInput(context.Context, syncing.Principal, string, string) (modelinput.Receipt, error) {
	s.revokeCalls++
	return modelinput.Receipt{InputID: "synthetic-revocation", ContentHash: "synthetic-hash"}, nil
}

type failingReader struct {
	err error
}

func (r failingReader) Read([]byte) (int, error) { return 0, r.err }
func (r failingReader) Close() error             { return nil }

func TestModelInputBodyReadErrorsDistinguishTooLargeFromInterrupted(t *testing.T) {
	store := &stubModelInputStore{}
	api := &API{store: store, log: slog.New(slog.NewJSONHandler(io.Discard, nil))}

	cases := []struct {
		name       string
		call       func(w *httptest.ResponseRecorder, body io.Reader) error
		body       io.Reader
		wantStatus int
		wantCode   string
	}{
		{
			name: "model input interrupted read returns 400 body_read_failed",
			call: func(w *httptest.ResponseRecorder, body io.Reader) error {
				req := httptest.NewRequest(http.MethodPost, "/v2/model-inputs/hr-references", body)
				req.SetPathValue("kind", "hr-references")
				return api.modelInput(w, req, syncing.Principal{})
			},
			body:       failingReader{err: io.ErrUnexpectedEOF},
			wantStatus: 400,
			wantCode:   "body_read_failed",
		},
		{
			name: "model input oversized body returns 413 model_input_too_large",
			call: func(w *httptest.ResponseRecorder, body io.Reader) error {
				req := httptest.NewRequest(http.MethodPost, "/v2/model-inputs/hr-references", body)
				req.SetPathValue("kind", "hr-references")
				return api.modelInput(w, req, syncing.Principal{})
			},
			body:       strings.NewReader(strings.Repeat("a", 65537)),
			wantStatus: 413,
			wantCode:   "model_input_too_large",
		},
		{
			name: "revocation interrupted read returns 400 body_read_failed",
			call: func(w *httptest.ResponseRecorder, body io.Reader) error {
				req := httptest.NewRequest(http.MethodPost, "/v2/model-inputs/id/revocations", body)
				req.SetPathValue("id", "00000000-0000-4000-8000-000000000001")
				return api.modelInputRevocation(w, req, syncing.Principal{})
			},
			body:       failingReader{err: errors.New("connection reset")},
			wantStatus: 400,
			wantCode:   "body_read_failed",
		},
		{
			name: "revocation oversized body returns 413 model_input_too_large",
			call: func(w *httptest.ResponseRecorder, body io.Reader) error {
				req := httptest.NewRequest(http.MethodPost, "/v2/model-inputs/id/revocations", body)
				req.SetPathValue("id", "00000000-0000-4000-8000-000000000001")
				return api.modelInputRevocation(w, req, syncing.Principal{})
			},
			body:       bytes.NewReader(bytes.Repeat([]byte("a"), 4097)),
			wantStatus: 413,
			wantCode:   "model_input_too_large",
		},
		{
			name: "revocation empty body still succeeds",
			call: func(w *httptest.ResponseRecorder, body io.Reader) error {
				req := httptest.NewRequest(http.MethodPost, "/v2/model-inputs/id/revocations", body)
				req.SetPathValue("id", "00000000-0000-4000-8000-000000000001")
				return api.modelInputRevocation(w, req, syncing.Principal{})
			},
			body:       bytes.NewReader(nil),
			wantStatus: 200,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			err := tc.call(w, tc.body)
			if tc.wantStatus == 200 {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if w.Code != 200 {
					t.Fatalf("got status %d, want 200", w.Code)
				}
				return
			}
			api.fail(w, err)
			var resp struct {
				Code string `json:"code"`
			}
			_ = json.Unmarshal(w.Body.Bytes(), &resp)
			if w.Code != tc.wantStatus || resp.Code != tc.wantCode {
				t.Fatalf("got %d %q, want %d %q", w.Code, resp.Code, tc.wantStatus, tc.wantCode)
			}
		})
	}
	if store.commitCalls != 0 || store.revokeCalls != 1 {
		t.Fatalf("unexpected store calls: commit=%d revoke=%d", store.commitCalls, store.revokeCalls)
	}
}
