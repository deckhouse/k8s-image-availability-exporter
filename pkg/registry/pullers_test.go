package registry

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/flant/k8s-image-availability-exporter/pkg/store"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/require"
)

// bearerRegistry counts "ping", "token" and "head" requests.
type bearerRegistry struct {
	server *httptest.Server

	mu       sync.Mutex
	requests map[string]int
	token    int // the only accepted token is "token-<token>"
	// invalidTokenStatus answers a manifest request with an invalid token instead of a challenge
	invalidTokenStatus int
}

func newBearerRegistry(t *testing.T) *bearerRegistry {
	r := &bearerRegistry{requests: map[string]int{}}
	r.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		defer r.mu.Unlock()

		authorized := req.Header.Get("Authorization") == fmt.Sprintf("Bearer token-%d", r.token)
		challenge := func() {
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm="%s/token",service="registry"`, r.server.URL))
			w.WriteHeader(http.StatusUnauthorized)
		}

		switch {
		case req.URL.Path == "/v2/":
			r.requests["ping"]++
			if !authorized {
				challenge()
			}
		case req.URL.Path == "/token":
			r.requests["token"]++
			fmt.Fprintf(w, `{"token":"token-%d"}`, r.token)
		case strings.Contains(req.URL.Path, "/manifests/"):
			r.requests["head"]++
			if !authorized {
				if r.invalidTokenStatus != 0 && req.Header.Get("Authorization") != "" {
					w.WriteHeader(r.invalidTokenStatus)
					return
				}
				challenge()
				return
			}
			w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
			w.Header().Set("Content-Length", "2")
			w.Header().Set("Docker-Content-Digest", "sha256:33e0bbc7ca9ecf108140af6288c7c9d1ecc77548cbfd3952fd8466a75edefe57")
		}
	}))
	t.Cleanup(r.server.Close)
	return r
}

func (r *bearerRegistry) image(name string) string {
	return strings.TrimPrefix(r.server.URL, "http://") + "/" + name
}

func (r *bearerRegistry) counts() map[string]int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return map[string]int{"ping": r.requests["ping"], "token": r.requests["token"], "head": r.requests["head"]}
}

// expireToken makes the registry reject the tokens issued so far.
func (r *bearerRegistry) expireToken() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.token++
}

func newTestChecker() (*Checker, *logrus.Entry) {
	logger := logrus.New()
	logger.Out = io.Discard
	return &Checker{config: registryCheckerConfig{plainHTTP: true}, registryTransport: http.DefaultTransport}, logrus.NewEntry(logger)
}

func TestPullersReuseAuthentication(t *testing.T) {
	reg := newBearerRegistry(t)
	rc, log := newTestChecker()

	for _, image := range []string{"app:1.0", "app:2.0", "app:1.0"} {
		require.Equal(t, store.Available, rc.checkImageAvailability(log, reg.image(image), nil))
	}

	require.Equal(t, map[string]int{"ping": 1, "token": 1, "head": 3}, reg.counts())
}

func TestPullersRefreshExpiredToken(t *testing.T) {
	reg := newBearerRegistry(t)
	rc, log := newTestChecker()

	require.Equal(t, store.Available, rc.checkImageAvailability(log, reg.image("app:1.0"), nil))
	reg.expireToken()

	require.Equal(t, store.Available, rc.checkImageAvailability(log, reg.image("app:1.0"), nil))
	require.Equal(t, 2, reg.counts()["token"])
}

func TestPullersConcurrentChecks(t *testing.T) {
	reg := newBearerRegistry(t)
	rc, log := newTestChecker()

	var wg sync.WaitGroup
	for i := range 10 {
		wg.Go(func() {
			if mode := rc.checkImageAvailability(log, reg.image(fmt.Sprintf("app:%d", i%3)), nil); mode != store.Available {
				t.Errorf("app:%d is %s", i%3, mode)
			}
		})
	}
	wg.Wait()
}

func TestPullersDropUnused(t *testing.T) {
	reg := newBearerRegistry(t)
	rc, log := newTestChecker()

	require.Equal(t, store.Available, rc.checkImageAvailability(log, reg.image("app:1.0"), nil))
	rc.pullers.dropUnused() // used since the last call: kept
	require.Equal(t, store.Available, rc.checkImageAvailability(log, reg.image("app:1.0"), nil))
	require.Equal(t, 1, reg.counts()["token"])

	rc.pullers.dropUnused()
	rc.pullers.dropUnused() // not used since the last call: dropped
	require.Equal(t, store.Available, rc.checkImageAvailability(log, reg.image("app:1.0"), nil))
	require.Equal(t, 2, reg.counts()["token"])
}

// ECR Public answers an expired token with 400 instead of 401.
func TestPullersRefreshTokenRejectedWithBadRequest(t *testing.T) {
	reg := newBearerRegistry(t)
	reg.invalidTokenStatus = http.StatusBadRequest
	rc, log := newTestChecker()

	require.Equal(t, store.Available, rc.checkImageAvailability(log, reg.image("app:1.0"), nil))
	reg.expireToken()

	require.Equal(t, store.Available, rc.checkImageAvailability(log, reg.image("app:1.0"), nil))
	require.Equal(t, 2, reg.counts()["token"])
}
