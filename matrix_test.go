package main

import (
	"bytes"
	"crypto/x509"
	"net"
	"testing"
	"time"

	"github.com/phires/go-guerrilla/mail"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type upstreamMode int

const (
	implicitTLS upstreamMode = iota
	startTLS
	noStartTLS
)

func (m upstreamMode) String() string {
	return [...]string{"implicit TLS", "STARTTLS", "no STARTTLS"}[m]
}

func startModeUpstream(t *testing.T, mode upstreamMode) *MockSMTPServer {
	t.Helper()
	server := NewMockSMTPServer(t)
	server.RequireAuth = true
	server.SupportLoginAuth = true
	switch mode {
	case implicitTLS:
		require.NoError(t, server.StartTLS())
	case startTLS:
		server.RequireSTARTTLS = true
		require.NoError(t, server.Start())
	case noStartTLS:
		server.NoSTARTTLS = true
		require.NoError(t, server.Start())
	}
	t.Cleanup(server.Stop)
	return server
}

// reachAs makes the relay reach server when it dials host, and trust roots.
func reachAs(t *testing.T, host, target string, roots *x509.CertPool) {
	t.Helper()
	prevDial, prevRoots := upstreamDialAddr, upstreamRootCAs
	t.Cleanup(func() { upstreamDialAddr, upstreamRootCAs = prevDial, prevRoots })
	upstreamDialAddr = func(addr string) string {
		if h, port, err := net.SplitHostPort(addr); err == nil && h == host {
			return net.JoinHostPort(target, port)
		}
		return addr
	}
	upstreamRootCAs = roots
}

func matrixEnvelope(subject string) *mail.Envelope {
	return &mail.Envelope{
		MailFrom: mail.Address{User: "scanner", Host: "office.test"},
		RcptTo:   []mail.Address{{User: "owner", Host: "example.com"}},
		Data:     *bytes.NewBufferString("Subject: " + subject + "\r\n\r\nmatrix body\r\n"),
		RemoteIP: "192.168.1.20",
	}
}

func TestSendMail_TLSAuthMatrix(t *testing.T) {
	auths := []struct {
		name     string
		username string
		login    bool
	}{
		{name: "no auth"},
		{name: "PLAIN", username: "relayuser"},
		{name: "LOGIN", username: "relayuser", login: true},
		{name: "LOGIN without username", login: true},
	}

	for _, mode := range []upstreamMode{implicitTLS, startTLS} {
		for _, auth := range auths {
			t.Run(mode.String()+"/"+auth.name, func(t *testing.T) {
				setupTestLogger(t)
				useSendersFilter(t, allowAllSenders())
				server := startModeUpstream(t, mode)
				reachAs(t, testUpstreamHost, server.Address(), server.CertPool())

				config := &relayConfig{
					Server:        testUpstreamHost,
					Port:          server.Port(),
					STARTTLS:      mode == startTLS,
					LoginAuthType: auth.login,
					Username:      auth.username,
					Password:      "relaypass",
				}
				require.NoError(t, sendMail(matrixEnvelope("matrix"), config))

				conn := waitForUpstream(t, server)
				assert.True(t, conn.UsedTLS)
				assert.Equal(t, "scanner@office.test", conn.From)
				assert.Equal(t, []string{"owner@example.com"}, conn.To)
				assert.Contains(t, conn.Data, "matrix body")
				if auth.username == "" {
					assert.Empty(t, conn.AuthUser)
					assert.NotContains(t, commandNames(conn), "AUTH")
					return
				}
				assert.True(t, conn.AuthOverTLS, "credentials sent before TLS")
				assert.Equal(t, auth.username, conn.AuthUser)
				assert.Equal(t, "relaypass", conn.AuthPass)
			})
		}
	}
}

func TestSendMail_TLSMisconfiguration(t *testing.T) {
	tests := []struct {
		name     string
		mode     upstreamMode
		starttls bool
		host     string
		skip     bool
		wantErr  string
	}{
		{
			name:    "implicit TLS against a STARTTLS port",
			mode:    startTLS,
			wantErr: "TLS handshake error",
		},
		{
			name:     "STARTTLS against an implicit TLS port",
			mode:     implicitTLS,
			starttls: true,
			wantErr:  "timeout",
		},
		{
			name:     "STARTTLS not offered",
			mode:     noStartTLS,
			starttls: true,
			wantErr:  "starttls error",
		},
		{
			name:    "certificate for another name",
			mode:    implicitTLS,
			host:    "other.test",
			wantErr: "certificate",
		},
		{
			name:     "certificate for another name over STARTTLS",
			mode:     startTLS,
			starttls: true,
			host:     "other.test",
			wantErr:  "certificate",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupTestLogger(t)
			useSendersFilter(t, allowAllSenders())
			server := startModeUpstream(t, tt.mode)
			host := testUpstreamHost
			if tt.host != "" {
				host = tt.host
			}
			reachAs(t, host, server.Address(), server.CertPool())

			config := &relayConfig{
				Server:      host,
				Port:        server.Port(),
				STARTTLS:    tt.starttls,
				Username:    "relayuser",
				Password:    "relaypass",
				TimeoutSecs: 1,
			}
			_, err := within(t, 10*time.Second, func() error {
				return sendMail(matrixEnvelope("misconfigured"), config)
			})
			require.ErrorContains(t, err, tt.wantErr)
			assert.Equal(t, replyUpstreamFailed, relayFailureReply(err))

			waitForUpstream(t, server)
			for _, conn := range server.AllConnections() {
				assert.Empty(t, conn.AuthPass, "credentials reached the server")
				assert.Empty(t, conn.From, "message reached the server")
			}
		})
	}
}

func TestSendMail_SkipCertVerifyAcceptsWrongName(t *testing.T) {
	setupTestLogger(t)
	useSendersFilter(t, allowAllSenders())
	server := startModeUpstream(t, implicitTLS)
	reachAs(t, "other.test", server.Address(), server.CertPool())

	config := &relayConfig{
		Server:     "other.test",
		Port:       server.Port(),
		Username:   "relayuser",
		Password:   "relaypass",
		SkipVerify: true,
	}
	require.NoError(t, sendMail(matrixEnvelope("skip verify"), config))
	assert.Equal(t, "relayuser", waitForUpstream(t, server).AuthUser)
}

func commandNames(conn *MockConnection) []string {
	names := make([]string, 0, len(conn.Commands))
	for _, c := range conn.Commands {
		if f := bytes.Fields([]byte(c)); len(f) > 0 {
			names = append(names, string(f[0]))
		}
	}
	return names
}
