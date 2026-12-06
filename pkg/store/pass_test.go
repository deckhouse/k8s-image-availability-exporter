package store

import (
	"fmt"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

func addImages(s *ImageStore, images ...string) {
	for _, image := range images {
		s.ReconcileImage(image, []ContainerInfo{{Namespace: "ns", ControllerKind: "Deployment", ControllerName: "app", Container: image}})
	}
}

func TestPassPlanBatches(t *testing.T) {
	for _, tt := range []struct{ normal, failed, normalBatch, failedBatch int }{
		{0, 0, 50, 20}, {7, 0, 3, 2}, {10, 5, 3, 2}, {1, 9, 50, 2}, {101, 41, 50, 20},
	} {
		t.Run(fmt.Sprintf("%d+%d", tt.normal, tt.failed), func(t *testing.T) {
			s := NewImageStore(nil, tt.normalBatch, tt.failedBatch)
			for i := range tt.normal {
				s.queue.PushBack(fmt.Sprintf("n%d", i))
			}
			for i := range tt.failed {
				s.errQueue.PushBack(fmt.Sprintf("f%d", i))
			}

			plan := s.StartPass()
			var normal, failed int
			for i := range plan.Batches {
				n, f := plan.Batch(i)
				require.LessOrEqual(t, n, tt.normalBatch)
				require.LessOrEqual(t, f, tt.failedBatch)
				normal, failed = normal+n, failed+f
			}
			require.Equal(t, tt.normal, normal, "every image is checked once per pass")
			require.Equal(t, tt.failed, failed)
		})
	}
}

func TestStartPassSortsQueues(t *testing.T) {
	s := NewImageStore(nil, 10, 10)
	addImages(s, "b/app:1", "a/app:2", "b/app:0", "a/app:1")
	s.StartPass()

	var order []string
	for i := range s.queue.Len() {
		order = append(order, s.queue.At(i))
	}
	require.Equal(t, []string{"a/app:1", "a/app:2", "b/app:0", "b/app:1"}, order)
}

func TestMetricsOnlyAfterFirstCheck(t *testing.T) {
	s := NewImageStore(func(string) AvailabilityMode { return Absent }, 10, 10)
	addImages(s, "app:1")
	require.Empty(t, s.ExtractMetrics(), "an unchecked image has no metrics")

	checkAll(s)
	require.Len(t, s.ExtractMetrics(), len(AvailabilityModeDescMap))
}

func TestImageReAddedWhileQueuedIsCheckedOnce(t *testing.T) {
	var mu sync.Mutex
	checks := map[string]int{}
	s := NewImageStore(func(image string) AvailabilityMode {
		mu.Lock()
		defer mu.Unlock()
		checks[image]++
		return Available
	}, 10, 10)

	addImages(s, "app:1")
	s.lock.Lock()
	delete(s.imageSet, "app:1") // removed by the garbage collector while queued
	s.lock.Unlock()
	addImages(s, "app:1")

	checkAll(s)
	require.Equal(t, 1, checks["app:1"])
	require.Equal(t, 1, s.queue.Len()+s.errQueue.Len())
}
