package mailer

import (
	"crypto/tls"
	"errors"
	"net"
	"net/smtp"
	"strings"
	"time"

	"github.com/augustin-wien/augustina-backend/config"
)

// checkTimeout limits the whole connection check
var checkTimeout = 15 * time.Second

// Steps of the connection check
const (
	CheckStepConfig   = "config"
	CheckStepConnect  = "connect"
	CheckStepTLS      = "tls"
	CheckStepAuth     = "auth"
	CheckStepSender   = "sender"
	CheckStepShutdown = "shutdown"
)

// Encryption of the connection to the SMTP server
const (
	EncryptionNone     = "none"
	EncryptionSTARTTLS = "starttls"
	EncryptionTLS      = "tls"
)

// CheckError tells at which step the connection check failed
type CheckError struct {
	Step string
	Err  error
}

func (e *CheckError) Error() string { return e.Step + ": " + e.Err.Error() }
func (e *CheckError) Unwrap() error { return e.Err }

// CheckResult describes the connection to the SMTP server
type CheckResult struct {
	Address       string
	Encryption    string
	Authenticated bool
}

// Check connects to the configured SMTP server the way SendEmail does, logs in and
// has the sender address accepted, then ends the session without sending a mail.
func Check() (CheckResult, error) {
	cfg := config.Config
	res := CheckResult{Address: net.JoinHostPort(cfg.SMTPServer, cfg.SMTPPort)}
	var missing []string
	if cfg.SMTPServer == "" {
		missing = append(missing, "SMTP_SERVER")
	}
	if cfg.SMTPPort == "" {
		missing = append(missing, "SMTP_PORT")
	}
	if cfg.SMTPSenderAddress == "" {
		missing = append(missing, "SMTP_SENDER_ADDRESS")
	}
	if len(missing) > 0 {
		return res, &CheckError{CheckStepConfig, errors.New("not set: " + strings.Join(missing, ", "))}
	}

	tlsConfig := &tls.Config{ServerName: cfg.SMTPServer, InsecureSkipVerify: cfg.SMTPInsecureSkipVerify}
	implicitTLS := cfg.SMTPSsl && cfg.SMTPPort != "587"
	dialer := &net.Dialer{Timeout: checkTimeout}
	var conn net.Conn
	var err error
	if implicitTLS {
		conn, err = tls.DialWithDialer(dialer, "tcp", res.Address, tlsConfig)
	} else {
		conn, err = dialer.Dial("tcp", res.Address)
	}
	if err != nil {
		return res, &CheckError{CheckStepConnect, err}
	}
	_ = conn.SetDeadline(time.Now().Add(checkTimeout))
	c, err := smtp.NewClient(conn, cfg.SMTPServer)
	if err != nil {
		_ = conn.Close()
		return res, &CheckError{CheckStepConnect, err}
	}
	defer func() { _ = c.Close() }()

	if implicitTLS {
		res.Encryption = EncryptionTLS
	} else if ok, _ := c.Extension("STARTTLS"); ok {
		if err = c.StartTLS(tlsConfig); err != nil {
			return res, &CheckError{CheckStepTLS, err}
		}
		res.Encryption = EncryptionSTARTTLS
	} else {
		res.Encryption = EncryptionNone
	}

	if cfg.SMTPUsername != "" {
		var a smtp.Auth = smtp.PlainAuth("", cfg.SMTPUsername, cfg.SMTPPassword, cfg.SMTPServer)
		if ok, mech := c.Extension("AUTH"); ok {
			m := strings.ToUpper(mech)
			switch {
			case strings.Contains(m, "PLAIN"):
			case strings.Contains(m, "LOGIN"):
				a = LoginAuth(cfg.SMTPUsername, cfg.SMTPPassword)
			case strings.Contains(m, "XOAUTH2"):
				return res, &CheckError{CheckStepAuth, errors.New("server requires XOAUTH2 authentication")}
			}
		}
		if err = c.Auth(a); err != nil {
			return res, &CheckError{CheckStepAuth, err}
		}
		res.Authenticated = true
	}

	if err = c.Mail(cfg.SMTPSenderAddress); err != nil {
		return res, &CheckError{CheckStepSender, err}
	}
	if err = c.Reset(); err != nil {
		return res, &CheckError{CheckStepShutdown, err}
	}
	if err = c.Quit(); err != nil {
		return res, &CheckError{CheckStepShutdown, err}
	}
	return res, nil
}
