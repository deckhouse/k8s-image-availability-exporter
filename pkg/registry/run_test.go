package registry

import (
	"fmt"
	"testing"
	"time"

	"github.com/flant/k8s-image-availability-exporter/pkg/store"
	"github.com/stretchr/testify/require"
)

func TestRunSpreadsBatchesOverInterval(t *testing.T) {
	const interval = 3 * time.Hour

	var waits []time.Duration
	stop := make(chan struct{})
	rc := &Checker{
		imageStore: store.NewImageStore(func(string) store.AvailabilityMode { return store.Available }, 1, 1),
		after: func(d time.Duration) <-chan time.Time {
			waits = append(waits, d)
			if len(waits) == 4 { // the first batch of the second pass
				close(stop)
			}
			ch := make(chan time.Time, 1)
			ch <- time.Now()
			return ch
		},
	}
	for i := range 3 {
		rc.imageStore.ReconcileImage(fmt.Sprintf("app:%d", i), []store.ContainerInfo{{Namespace: "ns", Container: "c"}})
	}

	batches := 0
	rc.Run(stop, interval, func() { batches++ })

	require.GreaterOrEqual(t, batches, 4)
	for i, d := range waits[:4] {
		require.InDelta(t, float64(interval/3), float64(d), float64(time.Second), "wait %d", i)
	}
}
