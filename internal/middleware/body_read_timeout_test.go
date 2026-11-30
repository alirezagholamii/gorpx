package middleware

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type deadlineRecorder struct {
	*httptest.ResponseRecorder
	readDeadlines []time.Time
}

func (w *deadlineRecorder) SetReadDeadline(deadline time.Time) error {
	w.readDeadlines = append(w.readDeadlines, deadline)
	return nil
}

func TestBodyReadTimeoutHTTP1Deadline(t *testing.T) {
	for _, tt := range []struct {
		name    string
		body    string
		read    func(io.Reader) error
		wantSet []bool
	}{
		{name: "no body"},
		{name: "handler leaves body to server", body: "abc", wantSet: []bool{true}},
		{
			name: "handler reads part of body",
			body: "abc",
			read: func(body io.Reader) error {
				_, err := io.ReadFull(body, make([]byte, 1))
				return err
			},
			wantSet: []bool{true, true},
		},
		{
			name: "handler drains body",
			body: "abc",
			read: func(body io.Reader) error {
				_, err := io.Copy(io.Discard, body)
				return err
			},
			wantSet: []bool{true, true, true, false},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			recorder := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
			r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(tt.body))
			handler := BodyReadTimeout(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tt.body != "" && (len(recorder.readDeadlines) == 0 || recorder.readDeadlines[0].IsZero()) {
					t.Fatal("no read deadline at handler entry")
				}
				if tt.read != nil {
					if err := tt.read(r.Body); err != nil {
						t.Fatal(err)
					}
				}
				w.WriteHeader(http.StatusNoContent)
			}), time.Second)
			handler.ServeHTTP(recorder, r)

			if len(recorder.readDeadlines) != len(tt.wantSet) {
				t.Fatalf("got %d deadline updates, want %d", len(recorder.readDeadlines), len(tt.wantSet))
			}
			for i, wantSet := range tt.wantSet {
				if set := !recorder.readDeadlines[i].IsZero(); set != wantSet {
					t.Errorf("update %d set a read deadline = %t, want %t", i, set, wantSet)
				}
			}
		})
	}
}
