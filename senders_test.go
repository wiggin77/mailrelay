package main

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSenderFilter_Blocked(t *testing.T) {
	filter := senderFilterOf(t,
		"192.168.1.0/24",
		"10.0.0.0/8",
		"127.0.0.1",
		"172.16.5.5/16", // not canonical; treated as 172.16.0.0/16
		"2001:db8::/32",
		"::1",
		"fe80::/10",
		"::ffff:203.0.113.0/120", // IPv4-mapped form of 203.0.113.0/24
	)

	tests := []struct {
		ip      string
		blocked bool
	}{
		{"192.168.1.50", false},
		{"192.168.2.1", true},
		{"10.255.255.255", false},
		{"11.0.0.1", true},
		{"127.0.0.1", false},
		{"127.0.0.2", true},
		{"172.16.200.1", false},
		{"172.17.0.1", true},
		{"2001:db8::1", false},
		{"2001:db9::1", true},
		{"::1", false},
		{"::2", true},
		{"fe80::1", false},
		{"fe80::1%eth0", false},
		{"::ffff:192.168.1.50", false},
		{"::ffff:8.8.8.8", true},
		{"203.0.113.9", false},
		{"::ffff:203.0.113.9", false},
		{"0.0.0.0", true},
		{"::", true},
		{"", true},
		{"garbage", true},
		{"1.2.3", true},
		{"127.0.0.1:2525", true},
		{"[::1]", true},
		{" 127.0.0.1", true},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.blocked, filter.Blocked(tt.ip), "ip %q", tt.ip)
	}
}

func TestSenderFilter_AllowAll(t *testing.T) {
	filter := allowAllSenders()
	for _, ip := range []string{"8.8.8.8", "127.0.0.1", "2001:db8::1", "fe80::1%eth0"} {
		assert.False(t, filter.Blocked(ip), "ip %q", ip)
	}
	for _, ip := range []string{"", "garbage", "127.0.0.1:2525"} {
		assert.True(t, filter.Blocked(ip), "unparsable ip %q", ip)
	}
}

func TestSenderFilter_EmptyListBlocksEveryone(t *testing.T) {
	filter := senderFilterOf(t, "# nobody yet", "")
	for _, ip := range []string{"127.0.0.1", "8.8.8.8", "::1"} {
		assert.True(t, filter.Blocked(ip), "ip %q", ip)
	}
}

func TestReadSenderFilter_Comments(t *testing.T) {
	filter, err := readSenderFilter(strings.NewReader("# office printers\n192.168.1.0/24\n  # scanner\n10.0.0.5\n"))
	require.NoError(t, err)
	assert.False(t, filter.Blocked("192.168.1.9"))
	assert.False(t, filter.Blocked("10.0.0.5"))
	assert.True(t, filter.Blocked("10.0.0.6"))
}

func TestReadSenderFilter_InvalidEntry(t *testing.T) {
	tests := []struct {
		name    string
		content string
		wantErr string
	}{
		{"not an address", "192.168.1.0/24\nprinter\n", `line 2: invalid IP address "printer"`},
		{"trailing note", "192.168.1.5 printer\n", `line 1: invalid IP address "192.168.1.5 printer"`},
		{"prefix too long", "\n\n10.0.0.0/33\n", `line 3: invalid CIDR range "10.0.0.0/33"`},
		{"bad CIDR address", "10.0.0/8\n", `line 1: invalid CIDR range "10.0.0/8"`},
		{"IPv4-mapped prefix too short", "::ffff:0:0/90\n", `line 1: invalid CIDR range "::ffff:0:0/90"`},
		{"hostname", "printer.local\n", `line 1: invalid IP address "printer.local"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := readSenderFilter(strings.NewReader(tt.content))
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}
