package mailer

import (
	"errors"
	"net"
	"testing"
	"time"

	"github.com/augustin-wien/augustina-backend/config"
	"github.com/stretchr/testify/require"
)

func checkStep(t *testing.T, err error) string {
	t.Helper()
	var checkErr *CheckError
	require.ErrorAs(t, err, &checkErr)
	require.Contains(t, checkErr.Error(), checkErr.Step+": ")
	require.NotNil(t, errors.Unwrap(err))
	return checkErr.Step
}

func TestCheckServerAnswers(t *testing.T) {
	cases := []struct {
		name     string
		server   fakeSMTP
		username string
		step     string
	}{
		{"no auth configured", fakeSMTP{}, "", ""},
		{"auth plain", fakeSMTP{authMech: "PLAIN"}, "user", ""},
		{"auth login", fakeSMTP{authMech: "LOGIN"}, "user", ""},
		{"unknown mechanism falls back to plain", fakeSMTP{authMech: "CRAM-MD5"}, "user", ""},
		{"xoauth2 only", fakeSMTP{authMech: "XOAUTH2"}, "user", CheckStepAuth},
		{"auth rejected", fakeSMTP{authMech: "PLAIN", failAt: "AUTH"}, "user", CheckStepAuth},
		{"sender rejected", fakeSMTP{failAt: "MAIL"}, "", CheckStepSender},
		{"quit fails", fakeSMTP{failAt: "QUIT"}, "", CheckStepShutdown},
	}
	for _, useTLS := range []bool{false, true} {
		for _, tc := range cases {
			name := tc.name
			if useTLS {
				name = "tls/" + name
			}
			t.Run(name, func(t *testing.T) {
				startFakeSMTP(t, tc.server, useTLS, tc.username)
				res, err := Check()
				require.Equal(t, "localhost:"+config.Config.SMTPPort, res.Address)
				if tc.step != "" {
					require.Equal(t, tc.step, checkStep(t, err))
					return
				}
				require.NoError(t, err)
				require.Equal(t, tc.username != "", res.Authenticated)
				if useTLS {
					require.Equal(t, EncryptionTLS, res.Encryption)
				} else {
					require.Equal(t, EncryptionNone, res.Encryption)
				}
			})
		}
	}
}

func TestCheckMissingConfig(t *testing.T) {
	origConfig := config.Config
	t.Cleanup(func() { config.Config = origConfig })
	config.Config.SMTPServer = ""
	config.Config.SMTPPort = ""
	config.Config.SMTPSenderAddress = ""

	_, err := Check()
	require.Equal(t, CheckStepConfig, checkStep(t, err))
	require.Contains(t, err.Error(), "SMTP_SERVER, SMTP_PORT, SMTP_SENDER_ADDRESS")
}

func TestCheckUnreachableServer(t *testing.T) {
	origConfig := config.Config
	t.Cleanup(func() { config.Config = origConfig })
	config.Config.SMTPServer = "127.0.0.1"
	config.Config.SMTPPort = "1"
	config.Config.SMTPSenderAddress = "sender@test.local"

	for _, ssl := range []bool{false, true} {
		config.Config.SMTPSsl = ssl
		_, err := Check()
		require.Equal(t, CheckStepConnect, checkStep(t, err))
	}
}

// A server that accepts the connection but never greets is given up on
func TestCheckSilentServer(t *testing.T) {
	origTimeout := checkTimeout
	checkTimeout = 200 * time.Millisecond
	t.Cleanup(func() { checkTimeout = origTimeout })

	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { _ = conn.Close() })
		}
	}()

	origConfig := config.Config
	t.Cleanup(func() { config.Config = origConfig })
	_, port, _ := net.SplitHostPort(l.Addr().String())
	config.Config.SMTPServer = "127.0.0.1"
	config.Config.SMTPPort = port
	config.Config.SMTPSenderAddress = "sender@test.local"
	config.Config.SMTPSsl = false

	_, err = Check()
	require.Equal(t, CheckStepConnect, checkStep(t, err))
}

// STARTTLS that the server offers but cannot complete fails the TLS step
func TestCheckStartTLSFails(t *testing.T) {
	startFakeSMTP(t, fakeSMTP{startTLS: true}, false, "")
	_, err := Check()
	require.Equal(t, CheckStepTLS, checkStep(t, err))
}
