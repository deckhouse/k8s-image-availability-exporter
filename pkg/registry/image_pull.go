package registry

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"

	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
)

func IsAbsent(err error) bool {
	var transpErr *transport.Error
	errors.As(err, &transpErr)

	if transpErr == nil {
		return false
	}

	return transpErr.StatusCode == http.StatusNotFound
}

func IsAuthnFail(err error) bool {
	var transpErr *transport.Error
	errors.As(err, &transpErr)

	if transpErr == nil {
		return false
	}

	return transpErr.StatusCode == http.StatusUnauthorized
}

func IsAuthzFail(err error) bool {
	var transpErr *transport.Error
	errors.As(err, &transpErr)

	if transpErr == nil {
		return false
	}

	return transpErr.StatusCode == http.StatusForbidden
}

// IsRegistryUnavailable reports 429, 5xx and network errors, but not certificate errors.
func IsRegistryUnavailable(err error) bool {
	var transpErr *transport.Error
	if errors.As(err, &transpErr) {
		return transpErr.StatusCode == http.StatusTooManyRequests || transpErr.StatusCode >= http.StatusInternalServerError
	}

	var certErr *tls.CertificateVerificationError
	if errors.As(err, &certErr) {
		return false
	}

	// *url.Error also implements net.Error, so look for the concrete network errors.
	var opErr *net.OpError
	var dnsErr *net.DNSError
	var netErr net.Error
	return errors.As(err, &opErr) || errors.As(err, &dnsErr) ||
		(errors.As(err, &netErr) && netErr.Timeout()) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

func IsOldRegistry(err error) bool {
	return errors.Is(err, remote.ErrSchema1)
}
