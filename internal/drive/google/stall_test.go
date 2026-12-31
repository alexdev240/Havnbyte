package google_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/alexdev240/havnbyte/internal/drive/google"
	"github.com/alexdev240/havnbyte/internal/types"
)

// slowReader yields one byte per interval.
type slowReader struct {
	left     int
	interval time.Duration
}

func (r *slowReader) Read(p []byte) (int, error) {
	if r.left == 0 {
		return 0, io.EOF
	}
	time.Sleep(r.interval)
	r.left--
	p[0] = 'x'
	return 1, nil
}

func stallClient(url string) *google.Client {
	return google.NewClient(google.Options{
		BaseURL:       url,
		HTTPClient:    &http.Client{Timeout: 400 * time.Millisecond},
		StallTimeout:  400 * time.Millisecond,
		TokenProvider: func(context.Context) (string, error) { return "tok", nil },
	})
}

// A large or slow transfer may take any amount of time while bytes keep moving.
func TestSlowTransfersOutliveRequestTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			n, _ := io.Copy(io.Discard, r.Body)
			if n != 12 {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.Header().Set("Range", "bytes=0-11")
			w.WriteHeader(http.StatusPermanentRedirect)
			return
		}
		for range 12 {
			_, _ = w.Write([]byte("x"))
			w.(http.Flusher).Flush()
			time.Sleep(100 * time.Millisecond)
		}
	}))
	defer srv.Close()
	c := stallClient(srv.URL)

	rc, _, err := c.Download(context.Background(), "f", -1, -1)
	if err != nil {
		t.Fatalf("Download: %v", err)
	}
	got, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil || !bytes.Equal(got, bytes.Repeat([]byte("x"), 12)) {
		t.Fatalf("slow download was cut off: %d bytes, err=%v", len(got), err)
	}

	res, err := c.UploadChunk(context.Background(), srv.URL+"/session", 0, &slowReader{left: 12, interval: 100 * time.Millisecond}, 12, 100)
	if err != nil || res.Committed != 12 {
		t.Fatalf("slow upload was cut off: %+v err=%v", res, err)
	}
}

// A connection that stops moving must still fail, so the job can retry.
func TestStalledTransfersFail(t *testing.T) {
	stop := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			_, _ = io.Copy(io.Discard, r.Body)
		} else {
			_, _ = w.Write([]byte("x"))
			w.(http.Flusher).Flush()
		}
		<-stop
	}))
	defer srv.Close()
	defer close(stop)
	c := stallClient(srv.URL)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	rc, _, err := c.Download(ctx, "f", -1, -1)
	if err != nil {
		t.Fatalf("Download: %v", err)
	}
	// Time that the reader spends elsewhere is not a stall.
	time.Sleep(600 * time.Millisecond)
	if _, err := io.ReadFull(rc, make([]byte, 1)); err != nil {
		t.Fatalf("a slow consumer was treated as a stall: %v", err)
	}
	if _, err := io.ReadAll(rc); err == nil || ctx.Err() != nil {
		t.Fatalf("stalled download did not fail in time: %v", err)
	}
	_ = rc.Close()

	if _, err := c.UploadChunk(ctx, srv.URL+"/session", 0, bytes.NewReader([]byte("x")), 1, 100); !errors.Is(err, types.ErrDriveUnavailable) || ctx.Err() != nil {
		t.Fatalf("stalled upload: want ErrDriveUnavailable, got %v", err)
	}
}
