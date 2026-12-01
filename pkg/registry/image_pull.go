package registry

import (
	"context"
	"crypto/tls"
	"errors"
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

// IsRegistryUnavailable reports whether the registry could not be reached or failed to serve the request.
// A certificate the exporter does not trust is not counted: it is a matter of configuration.
func IsRegistryUnavailable(err error) bool {
	var transpErr *transport.Error
	if errors.As(err, &transpErr) {
		return transpErr.StatusCode >= http.StatusInternalServerError
	}

	var certErr *tls.CertificateVerificationError
	if errors.As(err, &certErr) {
		return false
	}

	var netErr net.Error

	return errors.As(err, &netErr) || errors.Is(err, context.DeadlineExceeded)
}

func IsOldRegistry(err error) bool {
	return errors.Is(err, remote.ErrSchema1)
}
