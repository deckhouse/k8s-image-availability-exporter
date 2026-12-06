package registry

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/flant/k8s-image-availability-exporter/pkg/store"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/require"
)

type peakCounter struct {
	mu       sync.Mutex
	inFlight int
	peak     int
}

func (c *peakCounter) start() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.inFlight++
	c.peak = max(c.peak, c.inFlight)
}

func (c *peakCounter) done() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.inFlight--
}

func (c *peakCounter) max() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.peak
}

// slowRegistry answers manifest requests after a delay and records the peak of concurrent requests.
func slowRegistry(t *testing.T) (string, *peakCounter) {
	t.Helper()
	counter := &peakCounter{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/" {
			return
		}
		counter.start()
		defer counter.done()
		time.Sleep(50 * time.Millisecond)
		w.Header().Set("Docker-Content-Digest", "sha256:33e0bbc7ca9ecf108140af6288c7c9d1ecc77548cbfd3952fd8466a75edefe57")
		w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
		w.Header().Set("Content-Length", "2")
	}))
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	require.NoError(t, err)
	return u.Host, counter
}

func TestChecksPerRegistryAreLimited(t *testing.T) {
	limited, limitedPeak := slowRegistry(t)
	other, otherPeak := slowRegistry(t)

	logger := logrus.New()
	logger.Out = io.Discard
	rc := &Checker{
		config:            registryCheckerConfig{plainHTTP: true},
		registryTransport: http.DefaultTransport,
		limiter:           newRegistryLimiter(2),
	}

	var wg sync.WaitGroup
	for range 6 {
		for _, host := range []string{limited, other} {
			wg.Go(func() {
				require.Equal(t, store.Available, rc.checkImageAvailability(logrus.NewEntry(logger), host+"/app:1.0", nil))
			})
		}
	}
	wg.Wait()

	require.Equal(t, 2, limitedPeak.max(), "at most 2 concurrent checks per registry")
	require.Equal(t, 2, otherPeak.max(), "registries are limited independently")
}
