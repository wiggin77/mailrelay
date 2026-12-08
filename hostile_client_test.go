package main

import (
	"context"
	"fmt"
	"net"
	"net/textproto"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const rawReplyTimeout = 3 * time.Second

// rawSMTP is a client that sends exactly the lines it is given, for input net/smtp refuses to send.
type rawSMTP struct {
	t    *testing.T
	conn net.Conn
	text *textproto.Conn
}

func dialRaw(t *testing.T, port int) *rawSMTP {
	t.Helper()
	conn, err := (&net.Dialer{}).DialContext(context.Background(), "tcp", fmt.Sprintf("127.0.0.1:%d", port))
	require.NoError(t, err)
	t.Cleanup(func() { conn.Close() })

	c := &rawSMTP{t: t, conn: conn, text: textproto.NewConn(conn)}
	code, _ := c.read()
	require.Equal(t, 220, code)
	return c
}

func (c *rawSMTP) read() (int, string) {
	c.t.Helper()
	require.NoError(c.t, c.conn.SetDeadline(time.Now().Add(rawReplyTimeout)))
	code, msg, err := c.text.ReadResponse(0)
	if err != nil {
		c.t.Fatalf("no SMTP reply within %v: %v", rawReplyTimeout, err)
	}
	return code, msg
}

func (c *rawSMTP) cmd(line string) (int, string) {
	c.t.Helper()
	require.NoError(c.t, c.conn.SetDeadline(time.Now().Add(rawReplyTimeout)))
	require.NoError(c.t, c.text.PrintfLine("%s", line))
	return c.read()
}

func (c *rawSMTP) data(body string) (int, string) {
	c.t.Helper()
	code, _ := c.cmd("DATA")
	require.Equal(c.t, 354, code)
	w := c.text.DotWriter()
	_, err := w.Write([]byte(body))
	require.NoError(c.t, err)
	require.NoError(c.t, w.Close())
	return c.read()
}

func assertRelayStillServing(t *testing.T, port int) {
	t.Helper()
	code, _ := dialRaw(t, port).cmd("EHLO client.test")
	assert.Equal(t, 250, code, "relay should still accept new connections")
}

// mailrelay never enables go-guerrilla's xclient_on. These pin that down: with it on, any client
// could set the address that allowed_senders checks, and older releases crash on a bare XCLIENT.
func TestRelay_XClientIsRefused(t *testing.T) {
	useSendersFilter(t, senderFilterOf(t, "192.0.2.50"))
	upstream := startUpstream(t)
	port := startRelay(t, upstream.Port(), nil)

	t.Run("ADDR cannot spoof the sender IP", func(t *testing.T) {
		c := dialRaw(t, port)
		code, _ := c.cmd("EHLO client.test")
		require.Equal(t, 250, code)

		code, _ = c.cmd("XCLIENT ADDR=192.0.2.50")
		assert.GreaterOrEqual(t, code, 500, "XCLIENT should be rejected")

		code, _ = c.cmd("MAIL FROM:<sender@test.com>")
		require.Equal(t, 250, code)
		code, _ = c.cmd("RCPT TO:<recipient@example.com>")
		require.Equal(t, 250, code)
		code, _ = c.data("Subject: Test\r\n\r\nbody\r\n")
		assert.Equal(t, 550, code, "the real client IP (127.0.0.1) is not allowed")
		assert.Nil(t, upstream.GetLastConnection())
	})

	t.Run("bare XCLIENT", func(t *testing.T) {
		c := dialRaw(t, port)
		code, _ := c.cmd("EHLO client.test")
		require.Equal(t, 250, code)
		code, _ = c.cmd("XCLIENT")
		assert.GreaterOrEqual(t, code, 500)
		assertRelayStillServing(t, port)
	})
}

func TestRelay_MalformedInputGetsPromptReply(t *testing.T) {
	useSendersFilter(t, allowAllSenders())
	upstream := startUpstream(t)
	port := startRelay(t, upstream.Port(), nil)

	commands := []string{
		"MAIL FROM:<hello",
		"MAIL FROM:hello ",
		"MAIL FROM:<test@tdomain.com> ",
		"MAIL FROM:<\t",
		"MAIL FROM:",
		"RCPT TO:<recipient@example.com",
		"RCPT TO:",
		"PROXY TCP4",
		"PROXY",
	}
	for _, line := range commands {
		t.Run(line, func(t *testing.T) {
			c := dialRaw(t, port)
			code, _ := c.cmd("EHLO client.test")
			require.Equal(t, 250, code)
			code, _ = c.cmd(line)
			assert.NotZero(t, code)
			assertRelayStillServing(t, port)
		})
	}

	// Header values that sent go-guerrilla's RFC 5322 address parser into an endless loop.
	headers := []string{
		"From: hello",
		"From: hello ",
		"To: a\t",
		"To: Mike Jones <test@tdomain.com",
		"Reply-To: A Group:Ed Jones <c@a.test>,joe@where.test",
	}
	for _, header := range headers {
		t.Run(header, func(t *testing.T) {
			c := dialRaw(t, port)
			code, _ := c.cmd("EHLO client.test")
			require.Equal(t, 250, code)
			code, _ = c.cmd("MAIL FROM:<sender@test.com>")
			require.Equal(t, 250, code)
			code, _ = c.cmd("RCPT TO:<recipient@example.com>")
			require.Equal(t, 250, code)
			code, _ = c.data(header + "\r\nSubject: Test\r\n\r\nbody\r\n")
			assert.Equal(t, 250, code)
		})
	}
}
