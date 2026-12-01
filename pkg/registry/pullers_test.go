package registry

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/flant/k8s-image-availability-exporter/pkg/store"
)

const (
	authNone   = "none"
	authBasic  = "basic"
	authBearer = "bearer"
)

// fakeRegistry counts the requests of each kind: "ping", "token" and "head".
type fakeRegistry struct {
	t      *testing.T
	server *httptest.Server
	auth   string

	mu         sync.Mutex
	requests   map[string]int
	tokens     int
	headStatus int
	// rejectStatus is returned instead of an authentication challenge to an unauthorized manifest request.
	rejectStatus int
}

func newFakeRegistry(t *testing.T, auth string) *fakeRegistry {
	r := &fakeRegistry{t: t, auth: auth, requests: make(map[string]int), headStatus: http.StatusOK}
	r.server = httptest.NewServer(http.HandlerFunc(r.serve))
	t.Cleanup(r.server.Close)

	return r
}

func (r *fakeRegistry) host() string {
	return strings.TrimPrefix(r.server.URL, "http://")
}

func (r *fakeRegistry) image(repo, tag string) string {
	return fmt.Sprintf("%s/%s:%s", r.host(), repo, tag)
}

func (r *fakeRegistry) count(kind string) int {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.requests[kind]
}

// expireToken makes the registry reject the tokens it has issued so far.
func (r *fakeRegistry) expireToken() {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.tokens++
}

func (r *fakeRegistry) setRejectStatus(status int) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.rejectStatus = status
}

func (r *fakeRegistry) setHeadStatus(status int) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.headStatus = status
}

func (r *fakeRegistry) authorized(req *http.Request) bool {
	switch r.auth {
	case authBasic:
		_, password, ok := req.BasicAuth()
		return ok && password == "secret"
	case authBearer:
		return req.Header.Get("Authorization") == fmt.Sprintf("Bearer token-%d", r.tokens)
	default:
		return true
	}
}

func (r *fakeRegistry) challenge(w http.ResponseWriter) {
	if r.auth == authBasic {
		w.Header().Set("WWW-Authenticate", `Basic realm="registry"`)
	} else {
		w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm="%s/token",service="registry"`, r.server.URL))
	}

	w.WriteHeader(http.StatusUnauthorized)
}

func (r *fakeRegistry) serve(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()

	switch {
	case req.URL.Path == "/v2/":
		r.requests["ping"]++

		if !r.authorized(req) {
			r.challenge(w)
		}
	case req.URL.Path == "/token":
		r.requests["token"]++
		r.tokens++
		fmt.Fprintf(w, `{"token":"token-%d"}`, r.tokens)
	case req.Method == http.MethodHead && strings.Contains(req.URL.Path, "/manifests/"):
		r.requests["head"]++

		if !r.authorized(req) {
			if r.rejectStatus != 0 {
				w.WriteHeader(r.rejectStatus)
			} else {
				r.challenge(w)
			}

			return
		}

		w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
		w.Header().Set("Content-Length", "2")
		w.Header().Set("Docker-Content-Digest", "sha256:33e0bbc7ca9ecf108140af6288c7c9d1ecc77548cbfd3952fd8466a75edefe57")
		w.WriteHeader(r.headStatus)
	default:
		r.t.Errorf("unexpected request: %s %s", req.Method, req.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}
}

type staticKeychain struct {
	username, password string
}

func (k staticKeychain) Resolve(authn.Resource) (authn.Authenticator, error) {
	return authn.FromConfig(authn.AuthConfig{Username: k.username, Password: k.password}), nil
}

func checkImage(t *testing.T, rc *Checker, image string, kc authn.Keychain) store.AvailabilityMode {
	ref, err := parseImageName(image, "", false)
	require.NoError(t, err)

	mode, _ := rc.check(ref, kc)

	return mode
}

func newTestChecker() *Checker {
	return &Checker{registryTransport: http.DefaultTransport}
}

func TestCheck_ReusesAuthentication(t *testing.T) {
	tests := []struct {
		auth     string
		keychain authn.Keychain
		tokens   int
	}{
		{auth: authNone},
		{auth: authBasic, keychain: staticKeychain{"user", "secret"}},
		{auth: authBearer, keychain: staticKeychain{"user", "secret"}, tokens: 1},
	}

	for _, tt := range tests {
		t.Run(tt.auth, func(t *testing.T) {
			registry := newFakeRegistry(t, tt.auth)
			rc := newTestChecker()

			for range 2 {
				for _, tag := range []string{"v1", "v2", "v3"} {
					require.Equal(t, store.Available, checkImage(t, rc, registry.image("app", tag), tt.keychain))
				}
			}

			assert.Equal(t, 1, registry.count("ping"))
			assert.Equal(t, tt.tokens, registry.count("token"))
			assert.Equal(t, 6, registry.count("head"))
		})
	}
}

func TestCheck_AuthenticatesPerRepositoryAndCredentials(t *testing.T) {
	registry := newFakeRegistry(t, authBasic)
	rc := newTestChecker()

	require.Equal(t, store.Available, checkImage(t, rc, registry.image("app", "v1"), staticKeychain{"user", "secret"}))
	require.Equal(t, store.Available, checkImage(t, rc, registry.image("other", "v1"), staticKeychain{"user", "secret"}))
	require.Equal(t, store.Available, checkImage(t, rc, registry.image("app", "v1"), staticKeychain{"another", "secret"}))

	assert.Equal(t, 3, registry.count("ping"))
	assert.Len(t, rc.pullers.entries, 3)
}

func TestCheck_RefreshesExpiredToken(t *testing.T) {
	registry := newFakeRegistry(t, authBearer)
	rc := newTestChecker()
	kc := staticKeychain{"user", "secret"}

	require.Equal(t, store.Available, checkImage(t, rc, registry.image("app", "v1"), kc))

	registry.expireToken()

	require.Equal(t, store.Available, checkImage(t, rc, registry.image("app", "v1"), kc))
	require.Equal(t, store.Available, checkImage(t, rc, registry.image("app", "v2"), kc))

	assert.Equal(t, 1, registry.count("ping"))
	assert.Equal(t, 2, registry.count("token"))
	// The check with the expired token repeats its request.
	assert.Equal(t, 4, registry.count("head"))
}

func TestCheck_FailureDropsAuthentication(t *testing.T) {
	tests := []struct {
		status int
		mode   store.AvailabilityMode
		pings  int
	}{
		{status: http.StatusNotFound, mode: store.Absent, pings: 1},
		{status: http.StatusForbidden, mode: store.AuthzFailure, pings: 2},
		{status: http.StatusBadRequest, mode: store.UnknownError, pings: 2},
		// A status the library does not retry, to keep the test fast.
		{status: http.StatusNotImplemented, mode: store.RegistryUnavailable, pings: 2},
	}

	for _, tt := range tests {
		t.Run(tt.mode.String(), func(t *testing.T) {
			registry := newFakeRegistry(t, authNone)
			rc := newTestChecker()

			registry.setHeadStatus(tt.status)
			require.Equal(t, tt.mode, checkImage(t, rc, registry.image("app", "v1"), nil))

			registry.setHeadStatus(http.StatusOK)
			require.Equal(t, store.Available, checkImage(t, rc, registry.image("app", "v1"), nil))

			assert.Equal(t, tt.pings, registry.count("ping"))
		})
	}
}

func TestCheck_WrongCredentials(t *testing.T) {
	registry := newFakeRegistry(t, authBasic)
	rc := newTestChecker()

	require.Equal(t, store.AuthnFailure, checkImage(t, rc, registry.image("app", "v1"), staticKeychain{"user", "wrong"}))
	assert.Empty(t, rc.pullers.entries)
	assert.Equal(t, 1, registry.count("head"), "a failure of the first authentication is not checked again")
}

func TestCheck_AuthFailureOfReusedAuthenticationIsCheckedFromScratch(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			registry := newFakeRegistry(t, authBearer)
			rc := newTestChecker()
			kc := staticKeychain{"user", "secret"}

			require.Equal(t, store.Available, checkImage(t, rc, registry.image("app", "v1"), kc))

			// The registry rejects the token without asking to authenticate again.
			registry.setRejectStatus(status)
			registry.expireToken()

			require.Equal(t, store.Available, checkImage(t, rc, registry.image("app", "v1"), kc))

			assert.Equal(t, 2, registry.count("ping"))
			assert.Equal(t, 2, registry.count("token"))
			assert.Equal(t, 3, registry.count("head"))
			assert.Len(t, rc.pullers.entries, 1)
		})
	}
}

func TestPullerCache_DropUnused(t *testing.T) {
	registry := newFakeRegistry(t, authNone)
	rc := newTestChecker()

	require.Equal(t, store.Available, checkImage(t, rc, registry.image("app", "v1"), nil))
	require.Equal(t, store.Available, checkImage(t, rc, registry.image("gone", "v1"), nil))

	// A pass in which only one of the repositories is still used.
	rc.pullers.dropUnused()
	require.Equal(t, store.Available, checkImage(t, rc, registry.image("app", "v1"), nil))
	rc.pullers.dropUnused()

	assert.Len(t, rc.pullers.entries, 1)
	assert.Equal(t, 2, registry.count("ping"))

	require.Equal(t, store.Available, checkImage(t, rc, registry.image("app", "v1"), nil))
	assert.Equal(t, 2, registry.count("ping"))
}

func TestCheck_UnreachableRegistry(t *testing.T) {
	registry := newFakeRegistry(t, authNone)
	rc := newTestChecker()

	require.Equal(t, store.Available, checkImage(t, rc, registry.image("app", "v1"), nil))

	registry.server.Close()

	// Both the saved authentication and a new one fail to connect.
	require.Equal(t, store.RegistryUnavailable, checkImage(t, rc, registry.image("app", "v1"), nil))
	require.Equal(t, store.RegistryUnavailable, checkImage(t, rc, registry.image("app", "v1"), nil))
}

func TestIsRegistryUnavailable(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "no error", err: nil, want: false},
		{name: "timeout", err: fmt.Errorf("checking: %w", context.DeadlineExceeded), want: true},
		{name: "dns", err: &url.Error{Op: "Get", URL: "https://registry", Err: &net.DNSError{Name: "registry", IsNotFound: true}}, want: true},
		{name: "connection refused", err: &url.Error{Op: "Head", URL: "https://registry", Err: &net.OpError{Op: "dial", Err: errors.New("connection refused")}}, want: true},
		{name: "untrusted certificate", err: &url.Error{Op: "Get", URL: "https://registry", Err: &tls.CertificateVerificationError{Err: errors.New("unknown authority")}}, want: false},
		{name: "500", err: &transport.Error{StatusCode: http.StatusInternalServerError}, want: true},
		{name: "503", err: &transport.Error{StatusCode: http.StatusServiceUnavailable}, want: true},
		{name: "404", err: &transport.Error{StatusCode: http.StatusNotFound}, want: false},
		{name: "429", err: &transport.Error{StatusCode: http.StatusTooManyRequests}, want: false},
		{name: "other", err: errors.New("resolving credentials"), want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, IsRegistryUnavailable(tt.err))
		})
	}
}
