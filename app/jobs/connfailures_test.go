package jobs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/augustin-wien/augustina-backend/database"
	"github.com/augustin-wien/augustina-backend/ent"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

// observeLogs routes the job log into an observer for the duration of the test
func observeLogs(t *testing.T) *observer.ObservedLogs {
	t.Helper()
	core, logs := observer.New(zapcore.DebugLevel)
	orig := log
	log = zap.New(core).Sugar()
	t.Cleanup(func() { log = orig })
	return logs
}

// fakeClock makes clock return a time the test moves forward
func fakeClock(t *testing.T) *time.Time {
	t.Helper()
	now := time.Date(2026, 12, 6, 9, 52, 0, 0, time.UTC)
	orig := clock
	clock = func() time.Time { return now }
	t.Cleanup(func() { clock = orig })
	return &now
}

// resettingListener accepts connections and resets them right away, like a restarting proxy
func resettingListener(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_ = c.(*net.TCPConn).SetLinger(0)
			_ = c.Close()
		}
	}()
	return l.Addr().String()
}

// closedPort returns an address nothing listens on
func closedPort(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := l.Addr().String()
	require.NoError(t, l.Close())
	return addr
}

// databaseAt returns a database whose connections go to addr
func databaseAt(t *testing.T, addr string) database.Database {
	t.Helper()
	pdb, err := sql.Open("postgres", fmt.Sprintf("postgres://user:pw@%s/db?sslmode=disable&connect_timeout=2", addr))
	require.NoError(t, err)
	client := ent.NewClient(ent.Driver(entsql.OpenDB(dialect.Postgres, pdb)))
	t.Cleanup(func() { _ = client.Close() })
	return database.Database{EntClient: client, DB: pdb}
}

// useDatabase replaces the global database for the duration of the test
func useDatabase(t *testing.T, db database.Database) {
	t.Helper()
	orig := database.Db
	database.Db = db
	t.Cleanup(func() { database.Db = orig })
}

func levels(logs *observer.ObservedLogs) []zapcore.Level {
	var l []zapcore.Level
	for _, e := range logs.TakeAll() {
		l = append(l, e.Level)
	}
	return l
}

func TestIsConnectionError(t *testing.T) {
	for name, addr := range map[string]string{
		"reset":   resettingListener(t),
		"refused": closedPort(t),
	} {
		t.Run(name, func(t *testing.T) {
			db := databaseAt(t, addr)
			_, err := db.ProcessDueMailTasks(10)
			require.Error(t, err)
			require.True(t, isConnectionError(err), "%v", err)
		})
	}

	_, err := database.Db.EntClient.MailTask.Get(context.Background(), -1)
	require.Error(t, err)
	require.False(t, isConnectionError(err), "a failing query is no connection error")
	require.False(t, isConnectionError(errors.New("mail was not sent")))
}

func TestConnFailuresReport(t *testing.T) {
	logs := observeLogs(t)
	now := fakeClock(t)
	connErr := &net.OpError{Op: "read", Net: "tcp", Err: errors.New("connection reset by peer")}
	var c connFailures

	c.report("job failed", connErr)
	*now = now.Add(connOutageGrace - time.Second)
	c.report("job failed", connErr)
	require.Equal(t, []zapcore.Level{zapcore.WarnLevel, zapcore.WarnLevel}, levels(logs), "a short interruption is a warning")

	*now = now.Add(time.Second)
	c.report("job failed", connErr)
	require.Equal(t, []zapcore.Level{zapcore.ErrorLevel}, levels(logs), "an outage is an error")

	c.ok()
	*now = now.Add(time.Hour)
	c.report("job failed", connErr)
	require.Equal(t, []zapcore.Level{zapcore.WarnLevel}, levels(logs), "a working connection starts over")

	c.report("job failed", errors.New("query failed"))
	require.Equal(t, []zapcore.Level{zapcore.ErrorLevel}, levels(logs), "other errors are always errors")
}

func TestMailQueueToleratesShortDatabaseInterruption(t *testing.T) {
	require.NoError(t, database.Db.InitEmptyTestDb())
	logs := observeLogs(t)
	now := fakeClock(t)
	mailQueueFailures.ok()
	t.Cleanup(mailQueueFailures.ok)

	working := database.Db
	useDatabase(t, databaseAt(t, resettingListener(t)))

	processMailQueue()
	*now = now.Add(mailQueueInterval)
	processMailQueue()
	require.Equal(t, []zapcore.Level{zapcore.WarnLevel, zapcore.WarnLevel}, levels(logs))

	database.Db = working
	processMailQueue()
	require.Empty(t, levels(logs))

	database.Db = databaseAt(t, closedPort(t))
	for i := 0; i < 4; i++ {
		*now = now.Add(mailQueueInterval)
		processMailQueue()
	}
	require.Equal(t, []zapcore.Level{zapcore.WarnLevel, zapcore.WarnLevel, zapcore.WarnLevel, zapcore.WarnLevel}, levels(logs),
		"the failures before the connection worked again do not count")

	*now = now.Add(mailQueueInterval)
	processMailQueue()
	require.Equal(t, []zapcore.Level{zapcore.ErrorLevel}, levels(logs), "an outage of the mail queue is reported")
}

func TestReconciliationToleratesShortDatabaseInterruption(t *testing.T) {
	logs := observeLogs(t)
	now := fakeClock(t)
	reconcileFailures.ok()
	t.Cleanup(reconcileFailures.ok)
	useDatabase(t, databaseAt(t, resettingListener(t)))

	reconcileUnverifiedOrders()
	require.Equal(t, []zapcore.Level{zapcore.WarnLevel}, levels(logs))

	*now = now.Add(connOutageGrace)
	reconcileUnverifiedOrders()
	require.Equal(t, []zapcore.Level{zapcore.ErrorLevel}, levels(logs))
}
