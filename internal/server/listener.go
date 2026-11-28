package server

import (
	"context"
	"fmt"
	"net"
	"syscall"
)

// listenDualStack opens separate tcp4 and tcp6 (IPV6_V6ONLY=1) listeners when addr
// uses a wildcard host (e.g. ":8443"), or a single address-family listener for explicit IPs.
func listenDualStack(ctx context.Context, addr string) ([]net.Listener, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("split host port %q: %w", addr, err)
	}

	if host != "" && host != "::" && host != "0.0.0.0" {
		ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", addr)
		if err != nil {
			return nil, fmt.Errorf("listen %q: %w", addr, err)
		}
		return []net.Listener{ln}, nil
	}

	v4Ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp4", net.JoinHostPort("0.0.0.0", port))
	if err != nil {
		return nil, fmt.Errorf("listen tcp4 %q: %w", addr, err)
	}

	// If port was "0" (ephemeral), bind tcp6 to the same assigned port when possible.
	v6Port := port
	if port == "0" {
		if tcpAddr, ok := v4Ln.Addr().(*net.TCPAddr); ok {
			v6Port = fmt.Sprintf("%d", tcpAddr.Port)
		}
	}

	v6Cfg := net.ListenConfig{
		Control: func(_, _ string, c syscall.RawConn) error {
			var sockErr error
			if err := c.Control(func(fd uintptr) {
				sockErr = setIPv6Only(fd)
			}); err != nil {
				return fmt.Errorf("raw conn control: %w", err)
			}
			if sockErr != nil {
				return fmt.Errorf("set IPV6_V6ONLY: %w", sockErr)
			}
			return nil
		},
	}

	v6Ln, err := v6Cfg.Listen(ctx, "tcp6", net.JoinHostPort("::", v6Port))
	if err != nil {
		_ = v4Ln.Close() // why: clean up v4 listener if v6 bind fails
		return nil, fmt.Errorf("listen tcp6 %q: %w", addr, err)
	}

	return []net.Listener{v4Ln, v6Ln}, nil
}
