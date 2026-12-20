package httpapi_test

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// timedUpload supplies a chunk every four seconds on the synctest clock.
// The handler sets the read deadline through http.ResponseController just
// as it does on a network connection.
type timedUpload struct {
	*httptest.ResponseRecorder
	body     *bytes.Reader
	chunk    int
	ready    int
	deadline time.Time
}

func (u *timedUpload) SetReadDeadline(deadline time.Time) error {
	u.deadline = deadline
	return nil
}

func (u *timedUpload) Read(p []byte) (int, error) {
	if u.body.Len() == 0 {
		return 0, io.EOF
	}
	if u.ready == 0 {
		time.Sleep(4 * time.Second)
		u.ready = u.chunk
	}
	if !u.deadline.IsZero() && !time.Now().Before(u.deadline) {
		return 0, os.ErrDeadlineExceeded
	}
	n, err := u.body.Read(p[:min(len(p), u.ready)])
	u.ready -= n
	return n, err
}

func TestResponsesUploadDeadlineFollowsProgress(t *testing.T) {
	for _, tt := range []struct {
		name      string
		chunked   bool
		gzipLevel *int
		chunk     int
		want      int
	}{
		{"declared", false, nil, 64 << 10, 200},
		{"chunked", true, nil, 64 << 10, 200},
		{"gzip", true, new(gzip.NoCompression), 64 << 10, 200},
		{"trickle", false, nil, 1024, 408},
		// More than a MiB decodes before 120 s but only 1856 bytes arrive.
		{"gzip trickle", true, new(gzip.DefaultCompression), 64, 408},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				route := newPoolRoute(t, nil, false)
				budget := route.bodies
				body := responsesBody("slow", 3<<20)
				if tt.gzipLevel != nil {
					var wire bytes.Buffer
					gz, err := gzip.NewWriterLevel(&wire, *tt.gzipLevel)
					if err != nil {
						t.Fatal(err)
					}
					if _, err := gz.Write(body); err != nil {
						t.Fatal(err)
					}
					if err := gz.Close(); err != nil {
						t.Fatal(err)
					}
					body = wire.Bytes()
				}
				u := &timedUpload{ResponseRecorder: httptest.NewRecorder(), body: bytes.NewReader(body), chunk: tt.chunk}
				r := httptest.NewRequest(http.MethodPost, "/backend-api/codex/responses", u)
				r.Header.Set("Authorization", "Bearer synthetic-key")
				r.Header.Set("Content-Type", "application/json")
				if tt.chunked {
					r.TransferEncoding = []string{"chunked"}
				} else {
					r.ContentLength = int64(len(body))
				}
				if tt.gzipLevel != nil {
					r.Header.Set("Content-Encoding", "gzip")
				}
				start := time.Now()
				route.handler.ServeHTTP(u, r)
				if u.Code != tt.want || budget.Usage().UsedBytes != 0 {
					t.Fatalf("after %v: status %d, budget %+v, response %s", time.Since(start), u.Code, budget.Usage(), u.Body)
				}
				if tt.want == 408 {
					if route.calls.Load() != 0 || time.Since(start) != 2*time.Minute ||
						!strings.Contains(u.Body.String(), "request_body_timeout") || !strings.Contains(u.Body.String(), "upload exceeded") {
						t.Fatalf("trickle: %v, %d calls, %s", time.Since(start), route.calls.Load(), u.Body)
					}
				} else if route.calls.Load() != 1 || u.body.Len() != 0 || time.Since(start) <= 2*time.Minute {
					t.Fatalf("progress: %v, %d calls, %d unread", time.Since(start), route.calls.Load(), u.body.Len())
				}
			})
		})
	}
}
