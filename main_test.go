package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	log "github.com/phires/go-guerrilla/log"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func useSendersFilter(t *testing.T, f *senderFilter) {
	t.Helper()
	prev := AllowedSendersFilter
	AllowedSendersFilter = f
	t.Cleanup(func() { AllowedSendersFilter = prev })
}

func senderFilterOf(t *testing.T, entries ...string) *senderFilter {
	t.Helper()
	f, err := readSenderFilter(strings.NewReader(strings.Join(entries, "\n")))
	require.NoError(t, err)
	return f
}

func blockAllFilter(t *testing.T) *senderFilter {
	t.Helper()
	return senderFilterOf(t)
}

func TestSetupIPFilter_File(t *testing.T) {
	tests := []struct {
		ip      string
		blocked bool
	}{
		{"192.168.1.50", false},
		{"10.20.30.40", false},
		{"127.0.0.1", false},
		{"2001:db8::1", false},
		{"192.168.2.1", true},
		{"8.8.8.8", true},
		{"127.0.0.2", true},
		{"2001:db9::1", true},
		{"", true},
	}

	files := map[string]string{
		"testdata":               "testdata/allowed_ips.txt",
		"crlf":                   writeTempFile(t, "192.168.1.0/24\r\n10.0.0.0/8\r\n\r\n127.0.0.1\r\n2001:db8::/32\r\n"),
		"no final newline":       writeTempFile(t, "192.168.1.0/24\n10.0.0.0/8\n127.0.0.1\n2001:db8::/32"),
		"surrounding whitespace": writeTempFile(t, "  192.168.1.0/24  \n\t10.0.0.0/8\t\n   \n 127.0.0.1\n2001:db8::/32 \n"),
	}

	for name, path := range files {
		t.Run(name, func(t *testing.T) {
			useSendersFilter(t, blockAllFilter(t))
			require.NoError(t, setupIPFilter(&mailRelayConfig{AllowedSenders: path}))

			for _, tt := range tests {
				assert.Equal(t, tt.blocked, AllowedSendersFilter.Blocked(tt.ip), "ip %q", tt.ip)
			}
		})
	}
}

func TestSetupIPFilter_Wildcard(t *testing.T) {
	useSendersFilter(t, blockAllFilter(t))
	require.NoError(t, setupIPFilter(&mailRelayConfig{AllowedSenders: "*"}))

	for _, ip := range []string{"127.0.0.1", "8.8.8.8", "2001:db8::1"} {
		assert.False(t, AllowedSendersFilter.Blocked(ip), "ip %q", ip)
	}
}

func TestSetupIPFilter_MissingFile(t *testing.T) {
	useSendersFilter(t, blockAllFilter(t))
	err := setupIPFilter(&mailRelayConfig{AllowedSenders: filepath.Join(t.TempDir(), "missing.txt")})
	assert.Error(t, err)
}

func TestSetupIPFilter_InvalidEntry(t *testing.T) {
	useSendersFilter(t, blockAllFilter(t))
	path := writeTempFile(t, "192.168.1.0/24\nprinter\n")
	err := setupIPFilter(&mailRelayConfig{AllowedSenders: path})
	require.Error(t, err)
	assert.Contains(t, err.Error(), path)
	assert.Contains(t, err.Error(), "line 2")
}

func TestRunIPCheck(t *testing.T) {
	useSendersFilter(t, senderFilterOf(t, "192.168.1.0/24"))

	tests := []struct {
		ip   string
		want string
	}{
		{"192.168.1.10", "IP address 192.168.1.10 is allowed to send email\n"},
		{"8.8.8.8", "IP address 8.8.8.8 is NOT allowed to send email\n"},
	}
	for _, tt := range tests {
		t.Run(tt.ip, func(t *testing.T) {
			var out bytes.Buffer
			require.NoError(t, runIPCheck(&out, tt.ip))
			assert.Equal(t, tt.want, out.String())
		})
	}

	t.Run("missing ip", func(t *testing.T) {
		var out bytes.Buffer
		assert.Error(t, runIPCheck(&out, ""))
		assert.Empty(t, out.String())
	})
}

func TestSetupLogger(t *testing.T) {
	tests := []struct {
		level   string
		verbose bool
		want    string
	}{
		{"trace", false, "trace"},
		{"debug", false, "debug"},
		{"info", false, "info"},
		{"warn", false, "warning"},
		{"warning", false, "warning"},
		{"error", false, "error"},
		{"error", true, "debug"},
	}
	for _, tt := range tests {
		t.Run(tt.level, func(t *testing.T) {
			require.NoError(t, setupLogger(tt.verbose, tt.level))
			assert.Equal(t, tt.want, Logger.GetLevel())
		})
	}

	t.Run("unknown level", func(t *testing.T) {
		assert.Error(t, setupLogger(false, "loud"))
	})
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// captureLog redirects the cached stdout logger for level, which go-guerrilla shares, into a buffer.
// It formats as logrus does on a terminal, which prints messages unquoted.
func captureLog(t *testing.T, level string) *lockedBuffer {
	t.Helper()
	l, err := log.GetLogger("stdout", level)
	require.NoError(t, err)
	hl, ok := l.(*log.HookedLogger)
	require.True(t, ok)
	out := &lockedBuffer{}
	prevOut, prevFormatter := hl.Out, hl.Formatter
	hl.Out, hl.Formatter = out, &logrus.TextFormatter{ForceColors: true}
	t.Cleanup(func() { hl.Out, hl.Formatter = prevOut, prevFormatter })
	return out
}

func TestSetupLogger_StripsCarriageReturns(t *testing.T) {
	tests := []struct {
		level     string
		canonical string
	}{
		{"debug", "debug"},
		{"warn", "warning"},
	}
	for _, tt := range tests {
		t.Run(tt.level, func(t *testing.T) {
			require.NoError(t, setupLogger(false, tt.level))
			for _, name := range []string{tt.level, tt.canonical} {
				out := captureLog(t, name)
				l, err := log.GetLogger("stdout", name)
				require.NoError(t, err)
				l.Warn("Writing response to client: \n250 2.1.0 OK\r\n")
				assert.Contains(t, out.String(), "250 2.1.0 OK", "logger %q", name)
				assert.NotContains(t, out.String(), "\r", "logger %q", name)
			}
		})
	}
}

func writeTempFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "allowed_ips.txt")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}
