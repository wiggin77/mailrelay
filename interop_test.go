//go:build interop

// Interop tests run against Mailpit, a real SMTP server. Run them with `make test-interop`,
// which starts Mailpit in Docker and sets the environment these tests read.

package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/phires/go-guerrilla/mail"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type interopServer struct {
	name     string
	starttls bool
	port     int
	api      string
}

func interopEnv(t *testing.T, key string) string {
	t.Helper()
	v := os.Getenv(key)
	if v == "" {
		t.Skipf("%s is not set; run `make test-interop`", key)
	}
	return v
}

func interopServers(t *testing.T) []interopServer {
	t.Helper()
	port := func(key string) int {
		p, err := strconv.Atoi(interopEnv(t, key))
		require.NoError(t, err)
		return p
	}
	return []interopServer{
		{
			name: "implicit TLS",
			port: port("MAILRELAY_INTEROP_TLS_SMTP_PORT"),
			api:  interopEnv(t, "MAILRELAY_INTEROP_TLS_API"),
		},
		{
			name:     "STARTTLS",
			starttls: true,
			port:     port("MAILRELAY_INTEROP_STARTTLS_SMTP_PORT"),
			api:      interopEnv(t, "MAILRELAY_INTEROP_STARTTLS_API"),
		},
	}
}

// useInteropHost makes the relay reach Mailpit under a non-localhost name and trust its certificate.
func useInteropHost(t *testing.T) string {
	t.Helper()
	host := interopEnv(t, "MAILRELAY_INTEROP_HOST")
	pem, err := os.ReadFile(interopEnv(t, "MAILRELAY_INTEROP_CA"))
	require.NoError(t, err)
	roots := x509.NewCertPool()
	require.True(t, roots.AppendCertsFromPEM(pem))
	reachAs(t, host, "127.0.0.1", roots)
	return host
}

func uniqueSubject(t *testing.T) string {
	t.Helper()
	b := make([]byte, 6)
	_, err := rand.Read(b)
	require.NoError(t, err)
	return "interop " + hex.EncodeToString(b)
}

// mailpitMessage is what Mailpit recorded. It reports the envelope sender as ReturnPath and
// envelope recipients missing from the headers as Bcc.
type mailpitMessage struct {
	Username   string
	ReturnPath string
	Recipients []string
	Raw        string
}

// findMessage returns the message Mailpit received with subject, waiting briefly for it to arrive.
func findMessage(t *testing.T, api, subject string) mailpitMessage {
	t.Helper()
	type address struct{ Address string }
	type summary struct {
		ID       string
		Username string
	}
	var found []summary
	require.Eventually(t, func() bool {
		var result struct{ Messages []summary }
		getJSON(t, api+"/api/v1/search?query="+url.QueryEscape(`subject:"`+subject+`"`), &result)
		found = result.Messages
		return len(found) > 0
	}, upstreamWait, 100*time.Millisecond, "Mailpit never received %q", subject)
	require.Len(t, found, 1)

	var detail struct {
		ReturnPath string
		To, Bcc    []address
	}
	getJSON(t, api+"/api/v1/message/"+found[0].ID, &detail)
	msg := mailpitMessage{
		Username:   found[0].Username,
		ReturnPath: detail.ReturnPath,
		Raw:        string(get(t, api+"/api/v1/message/"+found[0].ID+"/raw")),
	}
	for _, a := range append(detail.To, detail.Bcc...) {
		msg.Recipients = append(msg.Recipients, a.Address)
	}
	return msg
}

func get(t *testing.T, u string) []byte {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, u, nil)
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
	return body
}

func getJSON(t *testing.T, u string, v any) {
	t.Helper()
	require.NoError(t, json.Unmarshal(get(t, u), v))
}

func TestInterop_SendMail(t *testing.T) {
	auths := []struct {
		name  string
		login bool
	}{
		{name: "PLAIN"},
		{name: "LOGIN", login: true},
	}

	for _, srv := range interopServers(t) {
		for _, auth := range auths {
			t.Run(srv.name+"/"+auth.name, func(t *testing.T) {
				setupTestLogger(t)
				useSendersFilter(t, allowAllSenders())
				host := useInteropHost(t)
				subject := uniqueSubject(t)

				config := &relayConfig{
					Server:        host,
					Port:          srv.port,
					STARTTLS:      srv.starttls,
					LoginAuthType: auth.login,
					Username:      "relayuser",
					Password:      "relaypass",
				}
				env := &mail.Envelope{
					MailFrom: mail.Address{User: "scanner", Host: "office.test"},
					RcptTo:   []mail.Address{{User: "owner", Host: "example.com"}},
					Data:     *bytes.NewBufferString("Subject: " + subject + "\r\n\r\ninterop body\r\n"),
					RemoteIP: "192.168.1.20",
				}
				require.NoError(t, sendMail(env, config))

				msg := findMessage(t, srv.api, subject)
				assert.Equal(t, "relayuser", msg.Username)
				assert.Equal(t, "scanner@office.test", msg.ReturnPath)
				assert.Equal(t, []string{"owner@example.com"}, msg.Recipients)
				assert.Contains(t, msg.Raw, "interop body")
			})
		}
	}
}

func TestInterop_Rejections(t *testing.T) {
	tests := []struct {
		name      string
		username  string
		password  string
		wantReply string
	}{
		{
			name:      "wrong password",
			username:  "relayuser",
			password:  "wrong",
			wantReply: replyUpstreamFailed,
		},
		{
			name:      "no credentials",
			wantReply: replyUpstreamRejected,
		},
	}

	for _, srv := range interopServers(t) {
		for _, tt := range tests {
			t.Run(srv.name+"/"+tt.name, func(t *testing.T) {
				setupTestLogger(t)
				useSendersFilter(t, allowAllSenders())
				host := useInteropHost(t)

				config := &relayConfig{
					Server:   host,
					Port:     srv.port,
					STARTTLS: srv.starttls,
					Username: tt.username,
					Password: tt.password,
				}
				env := &mail.Envelope{
					MailFrom: mail.Address{User: "scanner", Host: "office.test"},
					RcptTo:   []mail.Address{{User: "owner", Host: "example.com"}},
					Data:     *bytes.NewBufferString("Subject: " + uniqueSubject(t) + "\r\n\r\nbody\r\n"),
					RemoteIP: "192.168.1.20",
				}
				err := sendMail(env, config)
				require.Error(t, err)
				assert.Equal(t, tt.wantReply, relayFailureReply(err), "error: %v", err)
			})
		}
	}
}

func TestInterop_RelayEndToEnd(t *testing.T) {
	for _, srv := range interopServers(t) {
		t.Run(srv.name, func(t *testing.T) {
			useSendersFilter(t, allowAllSenders())
			host := useInteropHost(t)
			subject := uniqueSubject(t)

			port := startRelay(t, srv.port, func(c *mailRelayConfig) {
				c.SMTPServer = host
				c.SMTPStartTLS = srv.starttls
				c.SkipCertVerify = false
			})
			body := "Subject: " + subject + "\r\n\r\nthrough the relay\r\n"
			require.NoError(t, relayMessage(port, "scanner@office.test", "owner@example.com", body))

			msg := findMessage(t, srv.api, subject)
			assert.Equal(t, "relayuser", msg.Username)
			assert.Equal(t, "scanner@office.test", msg.ReturnPath)
			assert.Equal(t, []string{"owner@example.com"}, msg.Recipients)
			assert.Contains(t, msg.Raw, "through the relay")
		})
	}
}
