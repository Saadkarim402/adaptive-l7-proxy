package server

import (
	"crypto/tls"
	"errors"
	"fmt"
	"sync/atomic"
)

// ErrNoCertificate is returned when no TLS certificate has been loaded.
var ErrNoCertificate = errors.New("no TLS certificate loaded")

// CertReloader provides lock-free hot-reloading of TLS certificates via atomic.Pointer.
type CertReloader struct {
	certFile string
	keyFile  string
	cert     atomic.Pointer[tls.Certificate]
}

// NewCertReloader loads the initial TLS keypair from disk and returns a CertReloader.
func NewCertReloader(certFile, keyFile string) (*CertReloader, error) {
	r := &CertReloader{
		certFile: certFile,
		keyFile:  keyFile,
	}
	if err := r.Reload(); err != nil {
		return nil, err
	}
	return r, nil
}

// Reload reads the certificate and key files from disk and atomically swaps them in.
// Active connections continue using their negotiated session without interruption.
func (r *CertReloader) Reload() error {
	loaded, err := tls.LoadX509KeyPair(r.certFile, r.keyFile)
	if err != nil {
		return fmt.Errorf("load TLS keypair: %w", err)
	}
	r.cert.Store(&loaded)
	return nil
}

// GetCertificate implements the tls.Config.GetCertificate hook for dynamic cert lookup.
func (r *CertReloader) GetCertificate(_ *tls.ClientHelloInfo) (*tls.Certificate, error) {
	c := r.cert.Load()
	if c == nil {
		return nil, ErrNoCertificate
	}
	return c, nil
}

// NewTLSConfig builds a hardened TLS config (min TLS 1.2, AEAD suites only, ALPN h2 + http/1.1).
func NewTLSConfig(minVersion string, reloader *CertReloader) (*tls.Config, error) {
	if reloader == nil {
		return nil, ErrNoCertificate
	}

	var minVer uint16
	switch minVersion {
	case "", "1.2":
		minVer = tls.VersionTLS12
	case "1.3":
		minVer = tls.VersionTLS13
	default:
		return nil, fmt.Errorf("unsupported tls min_version %q", minVersion)
	}

	return &tls.Config{
		MinVersion:     minVer,
		GetCertificate: reloader.GetCertificate,
		NextProtos:     []string{"h2", "http/1.1"},
		// TLS 1.2 AEAD cipher suites only (TLS 1.3 suites are fixed and AEAD-only in Go stdlib).
		CipherSuites: []uint16{
			tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256,
			tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256,
			tls.TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384,
			tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,
			tls.TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305_SHA256,
			tls.TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305_SHA256,
		},
	}, nil
}
