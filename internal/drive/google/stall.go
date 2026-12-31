package google

import (
	"context"
	"errors"
	"io"
	"time"
)

var errStalled = errors.New("transfer stalled: no data moved in time")

// stallGuard cancels a request that stops making progress. A fixed request timeout would also
// end a large or slow transfer that is still moving.
type stallGuard struct {
	timer   *time.Timer
	timeout time.Duration
	cancel  context.CancelCauseFunc
}

func newStallGuard(parent context.Context, timeout time.Duration) (context.Context, *stallGuard) {
	ctx, cancel := context.WithCancelCause(parent)
	g := &stallGuard{timeout: timeout, cancel: cancel}
	g.timer = time.AfterFunc(timeout, func() { cancel(errStalled) })
	return ctx, g
}

func (g *stallGuard) close() {
	g.timer.Stop()
	g.cancel(nil)
}

// guardedUpload restarts the timer whenever the transport takes more of the request body.
type guardedUpload struct {
	r io.Reader
	g *stallGuard
}

func (u *guardedUpload) Read(p []byte) (int, error) {
	n, err := u.r.Read(p)
	u.g.timer.Reset(u.g.timeout)
	return n, err
}

// guardedDownload runs the timer only while waiting for Drive, not while the reader is busy elsewhere.
type guardedDownload struct {
	rc  io.ReadCloser
	g   *stallGuard
	ctx context.Context
}

func (d *guardedDownload) Read(p []byte) (int, error) {
	d.g.timer.Reset(d.g.timeout)
	n, err := d.rc.Read(p)
	d.g.timer.Stop()
	if err != nil && errors.Is(context.Cause(d.ctx), errStalled) {
		err = errStalled
	}
	return n, err
}

func (d *guardedDownload) Close() error {
	err := d.rc.Close()
	d.g.close()
	return err
}
