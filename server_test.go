package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/smtp"
	"net/textproto"
	"strings"
	"testing"
	"time"

	guerrilla "github.com/phires/go-guerrilla"
	pkgerrors "github.com/pkg/errors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	relayMaxEmailSize = 64 * 1024
	upstreamWait      = 5 * time.Second
	upstreamPoll      = 10 * time.Millisecond
)

func freePort(t *testing.T) int {
	t.Helper()
	l, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	port := l.Addr().(*net.TCPAddr).Port
	require.NoError(t, l.Close())
	return port
}

func testRelayConfig(t *testing.T, upstreamPort int, modify func(*mailRelayConfig)) *mailRelayConfig {
	t.Helper()
	cfg := &mailRelayConfig{}
	configDefaults(cfg)
	cfg.SMTPServer = "127.0.0.1"
	cfg.SMTPPort = upstreamPort
	cfg.SMTPStartTLS = true
	cfg.SkipCertVerify = true
	cfg.SMTPUsername = "relayuser"
	cfg.SMTPPassword = "relaypass"
	cfg.SMTPHelo = "relay.test.com"
	cfg.LocalListenIP = "127.0.0.1"
	cfg.LocalListenPort = freePort(t)
	cfg.AllowedHosts = []string{"example.com"}
	cfg.MaxEmailSize = relayMaxEmailSize
	cfg.TimeoutSecs = 5
	cfg.LogLevel = "error"
	if modify != nil {
		modify(cfg)
	}
	require.NoError(t, validateConfig(cfg))
	return cfg
}

func startDaemon(t *testing.T, d *guerrilla.Daemon) {
	t.Helper()
	setupTestLogger(t)
	require.NoError(t, d.Start())
	t.Cleanup(d.Shutdown)
}

// startRelay runs mailrelay's SMTP server in front of the upstream server and returns its listen port.
func startRelay(t *testing.T, upstreamPort int, modify func(*mailRelayConfig)) int {
	t.Helper()
	cfg := testRelayConfig(t, upstreamPort, modify)
	startDaemon(t, newDaemon(cfg, false))
	return cfg.LocalListenPort
}

func startUpstream(t *testing.T) *MockSMTPServer {
	t.Helper()
	upstream := NewMockSMTPServer(t)
	require.NoError(t, upstream.Start())
	t.Cleanup(upstream.Stop)
	return upstream
}

func relayMessage(port int, from, to, body string) error {
	c, err := smtp.Dial(fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return err
	}
	defer c.Close()

	if err := c.Mail(from); err != nil {
		return err
	}
	if err := c.Rcpt(to); err != nil {
		return err
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := io.WriteString(w, body); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return c.Quit()
}

func smtpCode(t *testing.T, err error) int {
	t.Helper()
	var smtpErr *textproto.Error
	require.True(t, errors.As(err, &smtpErr), "expected an SMTP reply, got %v", err)
	return smtpErr.Code
}

func waitForUpstream(t *testing.T, upstream *MockSMTPServer) *MockConnection {
	t.Helper()
	require.Eventually(t, func() bool {
		return upstream.GetLastConnection() != nil
	}, upstreamWait, upstreamPoll, "upstream never received a connection")
	return upstream.GetLastConnection()
}

func TestRelay_EndToEnd(t *testing.T) {
	useSendersFilter(t, senderFilterOf(t, "127.0.0.1", "::1"))
	upstream := startUpstream(t)
	port := startRelay(t, upstream.Port(), nil)

	// sendTest is what `mailrelay -test` runs.
	require.NoError(t, sendTest("sender@test.com", "recipient@example.com", port))

	conn := waitForUpstream(t, upstream)
	assert.Equal(t, "sender@test.com", conn.From)
	assert.Equal(t, []string{"recipient@example.com"}, conn.To)
	assert.Contains(t, conn.Data, "Subject: Test message")
	assert.Contains(t, conn.Data, "This is a test email from mailrelay.")
	assert.Equal(t, "relayuser", conn.AuthUser)
	assert.Equal(t, "relaypass", conn.AuthPass)
	assert.True(t, conn.UsedTLS)
	assert.Contains(t, conn.Commands, "EHLO relay.test.com")
}

func TestRelay_DebugLogHasNoCarriageReturns(t *testing.T) {
	useSendersFilter(t, allowAllSenders())
	upstream := startUpstream(t)
	out := captureLog(t, "debug")
	require.NoError(t, setupLogger(false, "debug"))
	port := startRelay(t, upstream.Port(), func(c *mailRelayConfig) { c.LogLevel = "debug" })

	require.NoError(t, sendTest("sender@test.com", "recipient@example.com", port))

	assert.Contains(t, out.String(), "250 2.1.0 OK")
	assert.NotContains(t, out.String(), "\r")
}

func TestSendTest_ReportsRejection(t *testing.T) {
	useSendersFilter(t, blockAllFilter(t))
	upstream := startUpstream(t)
	port := startRelay(t, upstream.Port(), nil)

	err := sendTest("sender@test.com", "recipient@example.com", port)
	require.Error(t, err)
	assert.Equal(t, 550, smtpCode(t, err))
}

func TestRelay_Rejected(t *testing.T) {
	tests := []struct {
		name     string
		allowed  []string
		rcpt     string
		body     string
		wantCode int
	}{
		{
			name:    "recipient host not in allowed_hosts",
			allowed: nil,
			rcpt:    "recipient@not-allowed.com",
			body:    "Subject: Test\r\n\r\nbody\r\n",
		},
		{
			name:     "sender IP not in allowed_senders",
			allowed:  []string{"192.0.2.1"},
			rcpt:     "recipient@example.com",
			body:     "Subject: Test\r\n\r\nbody\r\n",
			wantCode: 550,
		},
		{
			name:    "message larger than smtp_max_email_size",
			allowed: nil,
			rcpt:    "recipient@example.com",
			body:    "Subject: Big\r\n\r\n" + strings.Repeat(strings.Repeat("x", 76)+"\r\n", 2*relayMaxEmailSize/78),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			filter := allowAllSenders()
			if tt.allowed != nil {
				filter = senderFilterOf(t, tt.allowed...)
			}
			useSendersFilter(t, filter)
			upstream := startUpstream(t)
			port := startRelay(t, upstream.Port(), nil)

			err := relayMessage(port, "sender@test.com", tt.rcpt, tt.body)
			require.Error(t, err)
			if tt.wantCode != 0 {
				assert.Equal(t, tt.wantCode, smtpCode(t, err))
			}

			if conn := upstream.GetLastConnection(); conn != nil {
				assert.Empty(t, conn.To, "nothing should have been relayed upstream")
			}
		})
	}
}

func TestRelay_BlockedSenderRejectedAtRcpt(t *testing.T) {
	useSendersFilter(t, senderFilterOf(t, "192.0.2.1"))
	upstream := startUpstream(t)
	port := startRelay(t, upstream.Port(), nil)

	c := dialRaw(t, port)
	code, _ := c.cmd("EHLO client.test")
	require.Equal(t, 250, code)
	code, _ = c.cmd("MAIL FROM:<sender@test.com>")
	require.Equal(t, 250, code)

	code, msg := c.cmd("RCPT TO:<recipient@example.com>")
	assert.Equal(t, 550, code)
	assert.Contains(t, msg, "sender IP not allowed to relay")

	code, _ = c.cmd("DATA")
	assert.Equal(t, 503, code, "no recipient was accepted, so no message can be sent")
	assert.Nil(t, upstream.GetLastConnection())
}

func TestRelay_SenderCheckedAtRcptOnlyWhenRestricted(t *testing.T) {
	cfg := &mailRelayConfig{}
	configDefaults(cfg)

	useSendersFilter(t, allowAllSenders())
	bcfg := newDaemon(cfg, false).Config.BackendConfig
	assert.NotContains(t, bcfg, "validate_process")

	useSendersFilter(t, senderFilterOf(t, "192.0.2.1"))
	bcfg = newDaemon(cfg, false).Config.BackendConfig
	assert.Equal(t, "SenderFilter", bcfg["validate_process"])
	assert.Equal(t, bcfg[gwSaveTimeoutKey], bcfg[gwValidateRcptTimeoutKey])
}

func TestRelay_UpstreamFailureReturnedToClient(t *testing.T) {
	useSendersFilter(t, allowAllSenders())
	upstream := NewMockSMTPServer(t)
	upstream.FailCommands["RCPT"] = true
	require.NoError(t, upstream.Start())
	t.Cleanup(upstream.Stop)
	port := startRelay(t, upstream.Port(), nil)

	err := relayMessage(port, "sender@test.com", "recipient@example.com", "Subject: Test\r\n\r\nbody\r\n")
	require.Error(t, err)
	assert.Equal(t, 554, smtpCode(t, err))

	conn := waitForUpstream(t, upstream)
	assert.Empty(t, conn.Data)
}

func TestRelay_UpstreamAuthFailureIsTransient(t *testing.T) {
	useSendersFilter(t, allowAllSenders())
	upstream := NewMockSMTPServer(t)
	upstream.CustomResponses["AUTH"] = "535 5.7.8 Authentication failed"
	require.NoError(t, upstream.Start())
	t.Cleanup(upstream.Stop)
	port := startRelay(t, upstream.Port(), nil)

	err := relayMessage(port, "sender@test.com", "recipient@example.com", "Subject: Test\r\n\r\nbody\r\n")
	require.Error(t, err)
	assert.Equal(t, 451, smtpCode(t, err))
}

func TestRelay_UpstreamRejectsAtEndOfData(t *testing.T) {
	useSendersFilter(t, allowAllSenders())
	upstream := NewMockSMTPServer(t)
	upstream.DataEndResponse = "554 5.7.1 Message rejected as spam"
	require.NoError(t, upstream.Start())
	t.Cleanup(upstream.Stop)
	port := startRelay(t, upstream.Port(), nil)

	err := relayMessage(port, "sender@test.com", "recipient@example.com", "Subject: Test\r\n\r\nbody\r\n")
	require.Error(t, err)
	assert.Equal(t, 554, smtpCode(t, err))
}

func TestRelay_QuitFailureAfterDeliveryIsSuccess(t *testing.T) {
	useSendersFilter(t, allowAllSenders())
	upstream := NewMockSMTPServer(t)
	upstream.FailCommands["QUIT"] = true
	require.NoError(t, upstream.Start())
	t.Cleanup(upstream.Stop)
	port := startRelay(t, upstream.Port(), nil)

	require.NoError(t, relayMessage(port, "sender@test.com", "recipient@example.com", "Subject: Test\r\n\r\nbody\r\n"))
	conn := waitForUpstream(t, upstream)
	assert.Contains(t, conn.Data, "body")
}

func TestRelay_UpstreamUnreachable(t *testing.T) {
	useSendersFilter(t, allowAllSenders())
	port := startRelay(t, freePort(t), nil)

	err := relayMessage(port, "sender@test.com", "recipient@example.com", "Subject: Test\r\n\r\nbody\r\n")
	require.Error(t, err)
	assert.Equal(t, 451, smtpCode(t, err))
}

func TestRelayFailureReply(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{
			name: "sender not allowed",
			err:  pkgerrors.Wrapf(errSenderNotAllowed, "remote IP %s", "192.0.2.1"),
			want: replySenderNotAllowed,
		},
		{
			name: "upstream permanent rejection",
			err:  &messageError{err: pkgerrors.Wrap(&textproto.Error{Code: 550, Msg: "mailbox unavailable"}, "rcpt error")},
			want: replyUpstreamRejected,
		},
		{
			name: "upstream transient rejection",
			err:  &messageError{err: pkgerrors.Wrap(&textproto.Error{Code: 421, Msg: "try later"}, "mail error")},
			want: replyUpstreamFailed,
		},
		{
			name: "upstream permanent auth failure",
			err:  pkgerrors.Wrap(&textproto.Error{Code: 535, Msg: "authentication failed"}, "auth error"),
			want: replyUpstreamFailed,
		},
		{
			name: "network error",
			err:  pkgerrors.Wrap(&net.OpError{Op: "dial", Err: errors.New("connection refused")}, "dial error"),
			want: replyUpstreamFailed,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := relayFailureReply(tt.err)
			assert.Equal(t, tt.want, got)

			code, _, found := strings.Cut(got, " ")
			require.True(t, found)
			assert.Len(t, code, 3)
		})
	}
}
