//go:build !windows

package server

import "syscall"

// setIPv6Only enables IPV6_V6ONLY on a Unix socket fd so tcp6 binds only IPv6.
func setIPv6Only(fd uintptr) error {
	return syscall.SetsockoptInt(int(fd), syscall.IPPROTO_IPV6, syscall.IPV6_V6ONLY, 1)
}
