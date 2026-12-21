// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package tenancy

import (
	"net"
	"strconv"
	"strings"
)

// normalizeHost returns empty for invalid ASCII hosts and address literals. Unicode
// is explicitly unsupported rather than silently selecting the fallback header.
func normalizeHost(text string) (string, error) {
	for _, c := range text {
		if c > 127 {
			return "", ErrUnsupportedHost
		}
	}
	host := strings.TrimSpace(text)
	host, ok := stripHostPort(host)
	if !ok {
		return "", nil
	}
	host = strings.ToLower(strings.Trim(host, "."))
	if !dnsHost(host) {
		return "", nil
	}
	return host, nil
}

func stripHostPort(host string) (string, bool) {
	if !strings.Contains(host, ":") {
		return host, true
	}
	name, port, err := net.SplitHostPort(host)
	if err != nil || !validHostPort(port) {
		return "", false
	}
	return name, true
}

func validHostPort(port string) bool {
	if port == "" {
		return false
	}
	for _, c := range port {
		if !asciiDigit(c) {
			return false
		}
	}
	_, err := strconv.ParseUint(port, 10, 16)
	return err == nil
}

func dnsHost(host string) bool {
	if net.ParseIP(host) != nil || len(host) > 253 {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if !dnsLabel(label) {
			return false
		}
	}
	return true
}

func dnsLabel(label string) bool {
	if len(label) == 0 || len(label) > 63 {
		return false
	}
	if label[0] == '-' || label[len(label)-1] == '-' {
		return false
	}
	for _, c := range label {
		if !dnsLabelRune(c) {
			return false
		}
	}
	return true
}

func dnsLabelRune(c rune) bool {
	if c >= 'a' && c <= 'z' {
		return true
	}
	return asciiDigit(c) || c == '-'
}
