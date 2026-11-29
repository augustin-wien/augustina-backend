package keycloak

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

// TestLogActionMailError checks that a failed action mail is only reported as an
// error when no mail queue retries it and logs the final failure itself
func TestLogActionMailError(t *testing.T) {
	origLog, origSender := log, ActionMailSender
	t.Cleanup(func() { log, ActionMailSender = origLog, origSender })

	obsCore, logs := observer.New(zap.DebugLevel)
	log = zap.New(obsCore).Sugar()
	sendErr := errors.New("500 Internal Server Error: Failed to send execute actions email")

	ActionMailSender = nil
	logActionMailError("GetOrCreateUser: Error sending password reset email ", sendErr)

	ActionMailSender = func(ActionMail) error { return sendErr }
	logActionMailError("GetOrCreateUser: Error sending password reset email ", sendErr)

	entries := logs.All()
	require.Len(t, entries, 2)
	require.Equal(t, zapcore.ErrorLevel, entries[0].Level)
	require.Equal(t, zapcore.WarnLevel, entries[1].Level)
}
