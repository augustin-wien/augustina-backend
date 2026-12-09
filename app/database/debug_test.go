package database

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"net"
	"syscall"
	"testing"
	"time"

	"github.com/augustin-wien/augustina-backend/utils"
	"github.com/lib/pq"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

func observedQueryLog(t *testing.T, err error) []observer.LoggedEntry {
	t.Helper()
	core, logs := observer.New(zapcore.DebugLevel)
	ctx := utils.WithLogger(context.Background(), zap.New(core).Sugar())
	logQuery(ctx, "Query", `SELECT COUNT("settings"."id") FROM "settings"`, []any{}, time.Millisecond, err)
	return logs.All()
}

func TestLogQueryLevels(t *testing.T) {
	refused := &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
	tests := []struct {
		name  string
		err   error
		level zapcore.Level
	}{
		{"success", nil, zapcore.DebugLevel},
		{"constraint violation", &pq.Error{Code: "23505"}, zapcore.WarnLevel},
		{"connection refused", refused, zapcore.WarnLevel},
		{"wrapped connection refused", fmt.Errorf("query: %w", refused), zapcore.WarnLevel},
		{"connection reset", syscall.ECONNRESET, zapcore.WarnLevel},
		{"bad connection", driver.ErrBadConn, zapcore.WarnLevel},
		{"unexpected EOF", io.ErrUnexpectedEOF, zapcore.WarnLevel},
		{"EOF", io.EOF, zapcore.WarnLevel},
		{"syntax error", &pq.Error{Code: "42601"}, zapcore.ErrorLevel},
		{"other error", errors.New("boom"), zapcore.ErrorLevel},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			entries := observedQueryLog(t, tt.err)
			if len(entries) != 1 {
				t.Fatalf("got %d log entries, want 1", len(entries))
			}
			if entries[0].Level != tt.level {
				t.Errorf("level = %v, want %v", entries[0].Level, tt.level)
			}
		})
	}
}

func TestIsConnectionError(t *testing.T) {
	if isConnectionError(nil) {
		t.Error("nil must not be a connection error")
	}
	if isConnectionError(&pq.Error{Code: "57014"}) {
		t.Error("a cancelled query must not be a connection error")
	}
	if !isConnectionError(&net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}) {
		t.Error("a reset connection must be a connection error")
	}
}
