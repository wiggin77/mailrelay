package main

import (
	"bytes"
	"context"
	"errors"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/phires/go-guerrilla/mail"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testRelayTimeout = time.Second
	timeoutUpperSlop = 4 * time.Second
)

// startSilentServer accepts TCP connections and never writes to them.
func startSilentServer(t *testing.T) int {
	port, _ := startRawServer(t, func(net.Conn) {})
	return port
}

// startTricklingServer sends an SMTP greeting that never ends: a continuation line every interval.
func startTricklingServer(t *testing.T, interval time.Duration) (int, func()) {
	return startRawServer(t, func(c net.Conn) {
		for {
			if _, err := c.Write([]byte("220-still here\r\n")); err != nil {
				return
			}
			time.Sleep(interval)
		}
	})
}

// startRawServer returns the listen port and a func that closes the listener and every connection.
func startRawServer(t *testing.T, serve func(net.Conn)) (int, func()) {
	t.Helper()
	l, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)

	var mu sync.Mutex
	var conns []net.Conn
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, c)
			mu.Unlock()
			go serve(c)
		}
	}()
	closeAll := func() {
		l.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, c := range conns {
			c.Close()
		}
	}
	t.Cleanup(closeAll)
	return l.Addr().(*net.TCPAddr).Port, closeAll
}

func testEnvelope() *mail.Envelope {
	return &mail.Envelope{
		MailFrom: mail.Address{User: "sender", Host: "test.com"},
		RcptTo:   []mail.Address{{User: "recipient", Host: "example.com"}},
		Data:     *bytes.NewBufferString("Subject: Timeout Test\r\n\r\nbody"),
		RemoteIP: "127.0.0.1",
	}
}

// within fails the test instead of hanging if fn does not return within limit.
func within(t *testing.T, limit time.Duration, fn func() error) (time.Duration, error) {
	t.Helper()
	done := make(chan error, 1)
	start := time.Now()
	go func() { done <- fn() }()

	select {
	case err := <-done:
		return time.Since(start), err
	case <-time.After(limit):
		t.Fatalf("did not return within %v", limit)
		return 0, nil
	}
}

func isTimeout(err error) bool {
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

func TestSendMail_UpstreamTimeout(t *testing.T) {
	setupTestLogger(t)
	useSendersFilter(t, allowAllSenders())

	stallingUpstream := func(t *testing.T, implicitTLS bool) int {
		t.Helper()
		server := NewMockSMTPServer(t)
		server.StallCommands["DATA"] = true
		if implicitTLS {
			require.NoError(t, server.StartTLS())
		} else {
			require.NoError(t, server.Start())
		}
		t.Cleanup(server.Stop)
		return server.Port()
	}

	tests := []struct {
		name     string
		starttls bool
		port     func(t *testing.T) int
	}{
		{
			name:     "no greeting",
			starttls: true,
			port:     startSilentServer,
		},
		{
			name:     "TLS handshake never completes",
			starttls: false,
			port:     startSilentServer,
		},
		{
			name:     "stall after STARTTLS upgrade",
			starttls: true,
			port:     func(t *testing.T) int { return stallingUpstream(t, false) },
		},
		{
			name:     "stall over implicit TLS",
			starttls: false,
			port:     func(t *testing.T) int { return stallingUpstream(t, true) },
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config := &relayConfig{
				Server:      "127.0.0.1",
				Port:        tt.port(t),
				STARTTLS:    tt.starttls,
				SkipVerify:  true,
				TimeoutSecs: int(testRelayTimeout / time.Second),
			}

			elapsed, err := within(t, testRelayTimeout+timeoutUpperSlop, func() error {
				return sendMail(testEnvelope(), config)
			})

			require.Error(t, err)
			assert.True(t, isTimeout(err), "expected a timeout error, got %v", err)
			assert.GreaterOrEqual(t, elapsed, testRelayTimeout-100*time.Millisecond)
			assert.Equal(t, replyUpstreamFailed, relayFailureReply(err))
		})
	}
}

func TestSendMail_TimeoutIsPerOperation(t *testing.T) {
	setupTestLogger(t)
	useSendersFilter(t, allowAllSenders())

	server := NewMockSMTPServer(t)
	server.CommandDelay = testRelayTimeout / 3
	require.NoError(t, server.Start())
	t.Cleanup(server.Stop)

	config := &relayConfig{
		Server:      "127.0.0.1",
		Port:        server.Port(),
		STARTTLS:    true,
		SkipVerify:  true,
		TimeoutSecs: int(testRelayTimeout / time.Second),
	}

	elapsed, err := within(t, 10*testRelayTimeout, func() error {
		return sendMail(testEnvelope(), config)
	})
	require.NoError(t, err)
	assert.Greater(t, elapsed, testRelayTimeout, "whole transaction should outlast the per-operation timeout")
}

func TestRelay_UpstreamTimeoutReturnedToClient(t *testing.T) {
	useSendersFilter(t, allowAllSenders())
	upstream := NewMockSMTPServer(t)
	upstream.StallCommands["DATA"] = true
	require.NoError(t, upstream.Start())
	port := startRelay(t, upstream.Port(), func(cfg *mailRelayConfig) {
		cfg.SMTPTimeoutSecs = int(testRelayTimeout / time.Second)
	})
	// Registered after startRelay so it runs first: the relay's shutdown waits for a stuck delivery.
	t.Cleanup(upstream.Stop)

	_, err := within(t, testRelayTimeout+timeoutUpperSlop, func() error {
		return relayMessage(port, "sender@test.com", "recipient@example.com", "Subject: Test\r\n\r\nbody\r\n")
	})
	require.Error(t, err)
	assert.Equal(t, 451, smtpCode(t, err))
}

func TestIdleTimeoutConn(t *testing.T) {
	const (
		timeout = 200 * time.Millisecond
		step    = timeout / 2
		steps   = 6
	)

	newPipe := func(t *testing.T) (*idleTimeoutConn, net.Conn) {
		t.Helper()
		local, peer := net.Pipe()
		t.Cleanup(func() {
			local.Close()
			peer.Close()
		})
		return &idleTimeoutConn{Conn: local, timeout: timeout}, peer
	}

	t.Run("reads that keep making progress outlast the timeout", func(t *testing.T) {
		conn, peer := newPipe(t)
		go func() {
			for range steps {
				time.Sleep(step)
				_, _ = peer.Write([]byte("x"))
			}
		}()

		buf := make([]byte, 1)
		for range steps {
			_, err := conn.Read(buf)
			require.NoError(t, err)
		}
	})

	t.Run("writes that keep making progress outlast the timeout", func(t *testing.T) {
		conn, peer := newPipe(t)
		go func() {
			_, _ = peer.Write([]byte("x"))
			buf := make([]byte, 1)
			for range steps {
				time.Sleep(step)
				_, _ = peer.Read(buf)
			}
		}()

		// A read first, so a stale deadline from it would expire mid-way through the writes.
		_, err := conn.Read(make([]byte, 1))
		require.NoError(t, err)
		for range steps {
			_, err := conn.Write([]byte("x"))
			require.NoError(t, err)
		}
	})

	t.Run("hard deadline ends a transfer that keeps making progress", func(t *testing.T) {
		conn, peer := newPipe(t)
		conn.hardDeadline = time.Now().Add(3 * step)
		go func() {
			for {
				time.Sleep(step / 2)
				if _, err := peer.Write([]byte("x")); err != nil {
					return
				}
			}
		}()

		elapsed, err := within(t, 10*timeout, func() error {
			buf := make([]byte, 1)
			for {
				if _, err := conn.Read(buf); err != nil {
					return err
				}
			}
		})
		assert.True(t, isTimeout(err), "expected a timeout error, got %v", err)
		assert.Less(t, elapsed, 3*step+timeout)
	})

	t.Run("stalled read times out", func(t *testing.T) {
		conn, _ := newPipe(t)
		_, err := within(t, 10*timeout, func() error {
			_, err := conn.Read(make([]byte, 1))
			return err
		})
		assert.True(t, isTimeout(err), "expected a timeout error, got %v", err)
	})

	t.Run("stalled write times out", func(t *testing.T) {
		conn, _ := newPipe(t)
		_, err := within(t, 10*timeout, func() error {
			_, err := conn.Write([]byte("x"))
			return err
		})
		assert.True(t, isTimeout(err), "expected a timeout error, got %v", err)
	})
}

func TestGatewaySaveTimeout(t *testing.T) {
	tests := []struct {
		smtpTimeoutSecs int
		want            string
	}{
		{1, "20s"},
		{DefaultSMTPTimeoutSecs, "10m10s"},
		{MaxTimeoutSecs, "10h0m10s"},
	}
	for _, tt := range tests {
		t.Run(tt.want, func(t *testing.T) {
			cfg := &mailRelayConfig{}
			configDefaults(cfg)
			cfg.SMTPTimeoutSecs = tt.smtpTimeoutSecs

			d := newDaemon(cfg, false)
			assert.Equal(t, tt.want, d.Config.BackendConfig[gwSaveTimeoutKey])
			assert.Greater(t, gatewaySaveTimeout(tt.smtpTimeoutSecs), 2*relayAttemptTimeout(tt.smtpTimeoutSecs))
		})
	}
}

// go-guerrilla must honor gw_save_timeout, or its 30s default can fire before sendMail gives up.
func TestRelay_GatewayHonorsSaveTimeout(t *testing.T) {
	useSendersFilter(t, allowAllSenders())
	upstream := NewMockSMTPServer(t)
	upstream.StallCommands["DATA"] = true
	require.NoError(t, upstream.Start())

	cfg := testRelayConfig(t, upstream.Port(), func(cfg *mailRelayConfig) {
		cfg.SMTPTimeoutSecs = 3
	})
	d := newDaemon(cfg, false)
	d.Config.BackendConfig[gwSaveTimeoutKey] = "1s"
	startDaemon(t, d)
	t.Cleanup(upstream.Stop)

	// go-guerrilla holds its 554 until the stuck delivery ends, so the reply code (not timing) shows
	// which timeout fired: if gw_save_timeout were ignored, sendMail's 451 would win.
	_, err := within(t, 10*time.Second, func() error {
		return relayMessage(cfg.LocalListenPort, "sender@test.com", "recipient@example.com", "Subject: Test\r\n\r\nbody\r\n")
	})
	require.Error(t, err)
	assert.Equal(t, 554, smtpCode(t, err))
}

func TestRelay_NeverEndingUpstreamGets451BeforeGatewayTimeout(t *testing.T) {
	useSendersFilter(t, allowAllSenders())
	const smtpTimeoutSecs = 1
	upstreamPort, stopUpstream := startTricklingServer(t, 200*time.Millisecond)
	port := startRelay(t, upstreamPort, func(cfg *mailRelayConfig) {
		cfg.SMTPTimeoutSecs = smtpTimeoutSecs
	})
	// Registered after startRelay so it runs first: the relay's shutdown waits for a stuck delivery.
	t.Cleanup(stopUpstream)

	elapsed, err := within(t, gatewaySaveTimeout(smtpTimeoutSecs)+timeoutUpperSlop, func() error {
		return relayMessage(port, "sender@test.com", "recipient@example.com", "Subject: Test\r\n\r\nbody\r\n")
	})
	require.Error(t, err)
	assert.Equal(t, 451, smtpCode(t, err))
	assert.GreaterOrEqual(t, elapsed, relayAttemptTimeout(smtpTimeoutSecs)-100*time.Millisecond)
	assert.Less(t, elapsed, gatewaySaveTimeout(smtpTimeoutSecs))
}

func TestRelay_RcptCheckWaitsForBusyWorkers(t *testing.T) {
	const goGuerrillaRcptTimeout = 5 * time.Second
	const smtpTimeoutSecs = 7
	useSendersFilter(t, senderFilterOf(t, "127.0.0.1"))
	upstream := NewMockSMTPServer(t)
	upstream.StallCommands["DATA"] = true
	require.NoError(t, upstream.Start())
	port := startRelay(t, upstream.Port(), func(cfg *mailRelayConfig) {
		cfg.SMTPTimeoutSecs = smtpTimeoutSecs
	})
	// Registered after startRelay so it runs first: the relay's shutdown waits for a stuck delivery.
	t.Cleanup(upstream.Stop)

	for range saveWorkersSize {
		go func() {
			_ = relayMessage(port, "busy@test.com", "recipient@example.com", "Subject: Busy\r\n\r\nbody\r\n")
		}()
	}
	require.Eventually(t, func() bool {
		upstream.mu.Lock()
		defer upstream.mu.Unlock()
		return len(upstream.open) == saveWorkersSize
	}, upstreamWait, upstreamPoll, "every save worker should be stuck on the upstream")

	c := dialRaw(t, port)
	code, _ := c.cmd("EHLO client.test")
	require.Equal(t, 250, code)
	code, _ = c.cmd("MAIL FROM:<sender@test.com>")
	require.Equal(t, 250, code)

	start := time.Now()
	require.NoError(t, c.conn.SetDeadline(start.Add(3*smtpTimeoutSecs*time.Second)))
	require.NoError(t, c.text.PrintfLine("RCPT TO:<recipient@example.com>"))
	code, msg, err := c.text.ReadResponse(0)
	require.NoError(t, err)
	assert.Equal(t, 250, code, msg)
	assert.Greater(t, time.Since(start), goGuerrillaRcptTimeout, "the check should have waited for a free worker")
}
