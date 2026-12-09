package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/smtp"
	"net/textproto"
	"strconv"
	"time"

	"github.com/phires/go-guerrilla/mail"
	"github.com/pkg/errors"
)

// relayAttemptFactor caps a whole relay attempt at this many idle timeouts.
const relayAttemptFactor = 5

var errSenderNotAllowed = errors.New("not allowed to send email")

// Tests replace these to reach local servers under a non-localhost name, because net/smtp
// relaxes its TLS checks for localhost.
var (
	upstreamDialAddr = func(addr string) string { return addr }
	upstreamRootCAs  *x509.CertPool
)

// messageError marks an upstream failure for this message, not for the relay's own setup.
type messageError struct {
	err error
}

func (e *messageError) Error() string { return e.err.Error() }

func (e *messageError) Unwrap() error { return e.err }

type idleTimeoutConn struct {
	net.Conn
	timeout      time.Duration
	hardDeadline time.Time
}

func (c *idleTimeoutConn) refreshDeadline() error {
	d := time.Now().Add(c.timeout)
	if !c.hardDeadline.IsZero() && c.hardDeadline.Before(d) {
		d = c.hardDeadline
	}
	return c.SetDeadline(d)
}

func (c *idleTimeoutConn) Read(b []byte) (int, error) {
	if err := c.refreshDeadline(); err != nil {
		return 0, err
	}
	return c.Conn.Read(b)
}

func (c *idleTimeoutConn) Write(b []byte) (int, error) {
	if err := c.refreshDeadline(); err != nil {
		return 0, err
	}
	return c.Conn.Write(b)
}

func relayIdleTimeout(timeoutSecs int) time.Duration {
	if timeoutSecs <= 0 {
		return DefaultSMTPTimeoutSecs * time.Second
	}
	return time.Duration(timeoutSecs) * time.Second
}

func relayAttemptTimeout(timeoutSecs int) time.Duration {
	return relayAttemptFactor * relayIdleTimeout(timeoutSecs)
}

type closeable interface {
	Close() error
}

// sendMail sends the contents of the envelope to a SMTP server.
func sendMail(e *mail.Envelope, config *relayConfig) error {
	server := net.JoinHostPort(config.Server, strconv.Itoa(config.Port))
	to := getTo(e)

	var msg bytes.Buffer
	msg.Write(e.Data.Bytes())
	msg.WriteString("\r\n")

	Logger.Infof("starting email send -- from:%s, starttls:%t", e.MailFrom.String(), config.STARTTLS)
	Logger.Infof("Client Remote IP: %s", e.RemoteIP)

	var err error
	var client *smtp.Client

	if AllowedSendersFilter.Blocked(e.RemoteIP) {
		Logger.Info("Remote IP of " + e.RemoteIP + " not allowed to send email.")
		return errors.Wrapf(errSenderNotAllowed, "remote IP %s", e.RemoteIP)
	}

	tlsconfig := &tls.Config{
		// InsecureSkipVerify is configurable to support legacy SMTP servers with
		// self-signed certificates or hostname mismatches. This should only be
		// enabled in trusted network environments.
		InsecureSkipVerify: config.SkipVerify,
		ServerName:         config.Server,
		RootCAs:            upstreamRootCAs,
	}

	conn, err := dialUpstream(server, config, tlsconfig)
	if err != nil {
		return err
	}

	// NewClient closes conn itself when it fails.
	if client, err = smtp.NewClient(conn, config.Server); err != nil {
		return errors.Wrap(err, "newclient error")
	}
	shouldCloseClient := true
	defer func(shouldClose *bool) {
		if *shouldClose {
			closeConn(client, "client")
		}
	}(&shouldCloseClient)

	if err = handshake(client, config, tlsconfig); err != nil {
		return err
	}

	if err = transmit(client, e.MailFrom.String(), to, msg.Bytes()); err != nil {
		return &messageError{err: err}
	}

	// The upstream has accepted the message, so a failed QUIT must not make the client resend it.
	if err = client.Quit(); isQuitError(err) {
		Logger.Warnf("email sent, but quit failed: %v", err)
		return nil
	}
	shouldCloseClient = false
	Logger.Info("email sent with no errors.")
	return nil
}

func transmit(client *smtp.Client, from string, to []string, msg []byte) error {
	if err := client.Mail(from); err != nil {
		return errors.Wrap(err, "mail error")
	}

	for _, addy := range to {
		if err := client.Rcpt(addy); err != nil {
			return errors.Wrap(err, "rcpt error")
		}
	}

	writer, err := client.Data()
	if err != nil {
		return errors.Wrap(err, "data error")
	}
	if _, err = writer.Write(msg); err != nil {
		closeConn(writer, "writer")
		return errors.Wrap(err, "write error")
	}
	if err = writer.Close(); err != nil {
		return errors.Wrap(err, "data close error")
	}
	return nil
}

func dialUpstream(server string, config *relayConfig, tlsconfig *tls.Config) (net.Conn, error) {
	timeout := relayIdleTimeout(config.TimeoutSecs)
	hardDeadline := time.Now().Add(relayAttemptTimeout(config.TimeoutSecs))
	ctx, cancel := context.WithDeadline(context.Background(), hardDeadline)
	defer cancel()

	dialer := &net.Dialer{Timeout: timeout}
	rawConn, err := dialer.DialContext(ctx, "tcp", upstreamDialAddr(server))
	if err != nil {
		return nil, errors.Wrap(err, "dial error")
	}
	conn := &idleTimeoutConn{Conn: rawConn, timeout: timeout, hardDeadline: hardDeadline}
	if config.STARTTLS {
		return conn, nil
	}

	// net/smtp sends PLAIN credentials only over a *tls.Conn, so TLS must wrap the timeout conn.
	tlsConn := tls.Client(conn, tlsconfig)
	if err := tlsConn.HandshakeContext(ctx); err != nil {
		_ = tlsConn.Close()
		return nil, errors.Wrap(err, "TLS handshake error")
	}
	return tlsConn, nil
}

func handshake(client *smtp.Client, config *relayConfig, tlsConfig *tls.Config) error {
	if config.HeloHost != "" {
		if err := client.Hello(config.HeloHost); err != nil {
			return errors.Wrap(err, "HELO error")
		}
	}

	if config.STARTTLS {
		if err := client.StartTLS(tlsConfig); err != nil {
			return errors.Wrap(err, "starttls error")
		}
	}

	if config.Username == "" {
		return nil
	}
	auth := smtp.PlainAuth("", config.Username, config.Password, config.Server)
	if config.LoginAuthType {
		auth = LoginAuth(config.Username, config.Password)
	}
	if err := client.Auth(auth); err != nil {
		return errors.Wrap(err, "auth error")
	}
	return nil
}

func closeConn(c closeable, what string) {
	err := c.Close()
	if err != nil && !errors.Is(err, net.ErrClosed) {
		Logger.Warnf("error closing %s: %v", what, err)
	}
}

func isQuitError(err error) bool {
	if err == nil {
		return false
	}
	var e *textproto.Error
	ok := errors.As(err, &e)
	if ok {
		// SMTP codes 221 or 250 are acceptable here
		if e.Code == 221 || e.Code == 250 {
			return false
		}
	}
	return true
}

// getTo returns the array of email addresses in the envelope.
func getTo(e *mail.Envelope) []string {
	if len(e.RcptTo) == 0 {
		return nil
	}
	ret := make([]string, 0, len(e.RcptTo))
	for i := range e.RcptTo {
		ret = append(ret, e.RcptTo[i].String())
	}
	return ret
}
