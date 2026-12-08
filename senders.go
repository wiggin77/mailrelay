package main

import (
	"bufio"
	"fmt"
	"io"
	"net/netip"
	"strings"
)

// ipv4MappedBits is the length of the ::ffff:0:0/96 prefix that IPv4-mapped IPv6 addresses share.
const ipv4MappedBits = 96

type senderFilter struct {
	restrict bool
	allowed  []netip.Prefix
}

func allowAllSenders() *senderFilter {
	return &senderFilter{}
}

// readSenderFilter reads one IP address or CIDR range per line. Blank lines and lines starting
// with # are skipped.
func readSenderFilter(r io.Reader) (*senderFilter, error) {
	f := &senderFilter{restrict: true}
	scanner := bufio.NewScanner(r)
	for lineNum := 1; scanner.Scan(); lineNum++ {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		prefix, err := parseSenderEntry(line)
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", lineNum, err)
		}
		f.allowed = append(f.allowed, prefix)
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return f, nil
}

func parseSenderEntry(entry string) (netip.Prefix, error) {
	if strings.Contains(entry, "/") {
		prefix, err := netip.ParsePrefix(entry)
		if err != nil {
			return netip.Prefix{}, fmt.Errorf("invalid CIDR range %q: %w", entry, err)
		}
		if prefix.Addr().Is4In6() {
			bits := prefix.Bits() - ipv4MappedBits
			if bits < 0 {
				return netip.Prefix{}, fmt.Errorf("invalid CIDR range %q: IPv4-mapped prefix shorter than /96", entry)
			}
			prefix = netip.PrefixFrom(prefix.Addr().Unmap(), bits)
		}
		return prefix, nil
	}

	addr, err := netip.ParseAddr(entry)
	if err != nil {
		return netip.Prefix{}, fmt.Errorf("invalid IP address %q: %w", entry, err)
	}
	addr = normalizeAddr(addr)
	return netip.PrefixFrom(addr, addr.BitLen()), nil
}

// normalizeAddr makes IPv4-mapped IPv6 addresses (from dual-stack listeners) match IPv4 entries.
func normalizeAddr(addr netip.Addr) netip.Addr {
	return addr.Unmap().WithZone("")
}

// Blocked reports whether ip may not relay mail. An unparsable ip is always blocked.
func (f *senderFilter) Blocked(ip string) bool {
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return true
	}
	if !f.restrict {
		return false
	}
	addr = normalizeAddr(addr)
	for _, prefix := range f.allowed {
		if prefix.Contains(addr) {
			return false
		}
	}
	return true
}
