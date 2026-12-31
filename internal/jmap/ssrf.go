package jmap

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// ValidateExternalURL parses and normalizes an HTTP/HTTPS URL, rejecting credentials, fragments, and invalid ports.
func ValidateExternalURL(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, errors.New("empty URL")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid URL: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return nil, fmt.Errorf("unsupported URL scheme %q: must be http or https", u.Scheme)
	}
	if u.Host == "" || u.Hostname() == "" {
		return nil, errors.New("URL host is required")
	}
	if u.User != nil {
		return nil, errors.New("URL must not contain embedded userinfo")
	}
	if u.Fragment != "" {
		return nil, errors.New("URL must not contain a fragment")
	}
	if portStr := u.Port(); portStr != "" {
		p, err := strconv.Atoi(portStr)
		if err != nil || p < 1 || p > 65535 {
			return nil, fmt.Errorf("invalid URL port %q", portStr)
		}
	}
	return &url.URL{
		Scheme:   scheme,
		Host:     u.Host,
		Path:     u.Path,
		RawQuery: u.RawQuery,
	}, nil
}

func newHardenedDialer() *net.Dialer {
	return &net.Dialer{
		Timeout:   15 * time.Second,
		KeepAlive: 30 * time.Second,
		Control: func(_, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil {
				return fmt.Errorf("invalid remote address %q: %w", address, err)
			}
			addr := ap.Addr().Unmap()
			if addr.IsLinkLocalUnicast() ||
				addr.IsLinkLocalMulticast() ||
				addr.IsInterfaceLocalMulticast() ||
				addr.IsMulticast() ||
				addr.IsUnspecified() {
				return fmt.Errorf("blocked connection to disallowed address %s", addr)
			}
			return nil
		},
	}
}
