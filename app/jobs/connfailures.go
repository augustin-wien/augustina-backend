package jobs

import (
	"database/sql/driver"
	"errors"
	"io"
	"net"
	"sync"
	"syscall"
	"time"
)

// connOutageGrace is how long the database connection of a job may keep failing before
// the failures are logged as errors. Shorter interruptions, such as a restart of the
// database proxy, are logged as warnings.
const connOutageGrace = 2 * time.Minute

// clock is replaced in tests
var clock = time.Now

// connFailures tracks the consecutive database connection failures of one job
type connFailures struct {
	mu    sync.Mutex
	since time.Time
}

// report logs a connection error as a warning until connection errors have lasted
// connOutageGrace, and every other error as an error.
func (c *connFailures) report(msg string, err error, keysAndValues ...any) {
	kv := append(keysAndValues, "error", err)
	if !isConnectionError(err) {
		log.Errorw(msg, kv...)
		return
	}

	c.mu.Lock()
	now := clock()
	if c.since.IsZero() {
		c.since = now
	}
	failingFor := now.Sub(c.since)
	c.mu.Unlock()

	kv = append(kv, "failing_for", failingFor.Round(time.Second).String())
	if failingFor < connOutageGrace {
		log.Warnw(msg, kv...)
		return
	}
	log.Errorw(msg, kv...)
}

// ok marks the connection as working again
func (c *connFailures) ok() {
	c.mu.Lock()
	c.since = time.Time{}
	c.mu.Unlock()
}

// isConnectionError reports whether err means the database could not be reached or
// dropped the connection, as opposed to a failing query
func isConnectionError(err error) bool {
	var opErr *net.OpError
	return errors.As(err, &opErr) ||
		errors.Is(err, driver.ErrBadConn) ||
		errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, syscall.ECONNREFUSED)
}
