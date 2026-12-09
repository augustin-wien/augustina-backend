package database

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"net"
	"syscall"
	"time"

	"entgo.io/ent/dialect"
	"github.com/augustin-wien/augustina-backend/utils"
	"github.com/lib/pq"
)

type DebugDriver struct {
	dialect.Driver
}

func NewDebugDriver(d dialect.Driver) dialect.Driver {
	return &DebugDriver{d}
}

func (d *DebugDriver) Exec(ctx context.Context, query string, args, v any) error {
	start := time.Now()
	err := d.Driver.Exec(ctx, query, args, v)
	logQuery(ctx, "Exec", query, args, time.Since(start), err)
	return err
}

func (d *DebugDriver) Query(ctx context.Context, query string, args, v any) error {
	start := time.Now()
	err := d.Driver.Query(ctx, query, args, v)
	logQuery(ctx, "Query", query, args, time.Since(start), err)
	return err
}

func (d *DebugDriver) Tx(ctx context.Context) (dialect.Tx, error) {
	tx, err := d.Driver.Tx(ctx)
	if err != nil {
		return nil, err
	}
	return &DebugTx{tx}, nil
}

func (d *DebugDriver) BeginTx(ctx context.Context, opts *sql.TxOptions) (dialect.Tx, error) {
	// Check if the underlying driver supports BeginTx
	if starter, ok := d.Driver.(interface {
		BeginTx(context.Context, *sql.TxOptions) (dialect.Tx, error)
	}); ok {
		tx, err := starter.BeginTx(ctx, opts)
		if err != nil {
			return nil, err
		}
		return &DebugTx{tx}, nil
	}
	// Fallback to Tx() if BeginTx is not supported, though opts are ignored
	return d.Tx(ctx)
}

type DebugTx struct {
	dialect.Tx
}

func (d *DebugTx) Exec(ctx context.Context, query string, args, v any) error {
	start := time.Now()
	err := d.Tx.Exec(ctx, query, args, v)
	logQuery(ctx, "Tx.Exec", query, args, time.Since(start), err)
	return err
}

func (d *DebugTx) Query(ctx context.Context, query string, args, v any) error {
	start := time.Now()
	err := d.Tx.Query(ctx, query, args, v)
	logQuery(ctx, "Tx.Query", query, args, time.Since(start), err)
	return err
}

func (d *DebugTx) Commit() error {
	return d.Tx.Commit()
}

func (d *DebugTx) Rollback() error {
	return d.Tx.Rollback()
}

func logQuery(ctx context.Context, op, query string, args any, duration time.Duration, err error) {
	logger := utils.LoggerFromContext(ctx)
	msg := fmt.Sprintf("driver.Query: query=%s args=%v", query, args)
	if isConstraintViolation(err) {
		// Rejected input, e.g. a taken name; the caller decides whether that is an error
		logger.Warnw(msg, "op", op, "duration", duration, "error", err)
	} else if isConnectionError(err) {
		// The caller reports an outage; a single query without a connection is not one
		logger.Warnw(msg, "op", op, "duration", duration, "error", err)
	} else if err != nil {
		logger.Errorw(msg, "op", op, "duration", duration, "error", err)
	} else {
		logger.Debugw(msg, "op", op, "duration", duration)
	}
}

// isConstraintViolation reports whether Postgres rejected a statement for violating a
// constraint (SQLSTATE class 23), e.g. a unique name
func isConstraintViolation(err error) bool {
	var pqErr *pq.Error
	return errors.As(err, &pqErr) && pqErr.Code.Class() == "23"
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
