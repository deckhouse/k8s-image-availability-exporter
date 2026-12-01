package store

import (
	"fmt"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func insertImagesIntoStore(t *testing.T, store *ImageStore, successfulChecks, failedChecks int, info []ContainerInfo) {
	t.Helper()

	for i := 0; i < successfulChecks; i++ {
		store.ReconcileImage(fmt.Sprintf("test_%d", i), info)
	}
	for i := 0; i < failedChecks; i++ {
		store.ReconcileImage(fmt.Sprintf("fail_%d", i), info)
	}
}

func TestImageStore_AddOrUpdateImage(t *testing.T) {
	store := NewImageStore(reconcile(t), 2, 3)

	info := []ContainerInfo{
		{
			Namespace:      "test",
			ControllerKind: "Deployment",
			ControllerName: "test",
			Container:      "test",
		},
		{
			Namespace:      "test",
			ControllerKind: "StatefulSet",
			ControllerName: "test",
			Container:      "test",
		},
	}

	insertImagesIntoStore(t, store, 3, 2, info)

	store.Check(2, 3)

	// Only the two images checked by the batch are exposed: 2 images * 2 containers * 7 metrics.
	metrics := store.ExtractMetrics()
	require.Len(t, metrics, 28)
}

func reconcile(t *testing.T) func(imageName string) AvailabilityMode {
	t.Helper()

	return func(imageName string) AvailabilityMode {
		if strings.HasPrefix(imageName, "fail_") {
			return UnknownError
		}

		return Available
	}
}

func TestImageStore_ExtractMetrics(t *testing.T) {
	t.Parallel()

	t.Run("no images", func(t *testing.T) {
		t.Parallel()

		store := NewImageStore(reconcile(t), 2, 3)
		insertImagesIntoStore(t, store, 0, 0, nil)
		store.Check(2, 3)

		metrics := store.ExtractMetrics()
		assert.Empty(t, metrics)
	})

	t.Run("one container", func(t *testing.T) {
		t.Parallel()

		store := NewImageStore(reconcile(t), 2, 3)

		info := []ContainerInfo{
			{
				Namespace:      "test_ns",
				ControllerKind: "Deployment",
				ControllerName: "test_name",
				Container:      "test_container",
			},
		}

		expectedMetrics := []*prometheus.Desc{
			prometheus.NewDesc(
				"k8s_image_availability_exporter_registry_unavailable",
				"",
				nil,
				prometheus.Labels{
					"container": "test_container",
					"image":     "test_0",
					"kind":      "deployment",
					"name":      "test_name",
					"namespace": "test_ns",
				},
			),
			prometheus.NewDesc(
				"k8s_image_availability_exporter_authentication_failure",
				"",
				nil,
				prometheus.Labels{
					"container": "test_container",
					"image":     "test_0",
					"kind":      "deployment",
					"name":      "test_name",
					"namespace": "test_ns",
				},
			),
			prometheus.NewDesc(
				"k8s_image_availability_exporter_authorization_failure",
				"",
				nil,
				prometheus.Labels{
					"container": "test_container",
					"image":     "test_0",
					"kind":      "deployment",
					"name":      "test_name",
					"namespace": "test_ns",
				},
			),
			prometheus.NewDesc(
				"k8s_image_availability_exporter_unknown_error",
				"",
				nil,
				prometheus.Labels{
					"container": "test_container",
					"image":     "test_0",
					"kind":      "deployment",
					"name":      "test_name",
					"namespace": "test_ns",
				},
			),
			prometheus.NewDesc(
				"k8s_image_availability_exporter_available",
				"",
				nil,
				prometheus.Labels{
					"container": "test_container",
					"image":     "test_0",
					"kind":      "deployment",
					"name":      "test_name",
					"namespace": "test_ns",
				},
			),
			prometheus.NewDesc(
				"k8s_image_availability_exporter_absent",
				"",
				nil,
				prometheus.Labels{
					"container": "test_container",
					"image":     "test_0",
					"kind":      "deployment",
					"name":      "test_name",
					"namespace": "test_ns",
				},
			),
			prometheus.NewDesc(
				"k8s_image_availability_exporter_bad_image_format",
				"",
				nil,
				prometheus.Labels{
					"container": "test_container",
					"image":     "test_0",
					"kind":      "deployment",
					"name":      "test_name",
					"namespace": "test_ns",
				},
			),
		}

		insertImagesIntoStore(t, store, 1, 0, info)
		store.Check(2, 3)

		metrics := store.ExtractMetrics()
		require.Len(t, metrics, len(expectedMetrics))

		expectedMetricsStr := make([]string, 0, len(expectedMetrics))
		for _, em := range expectedMetrics {
			expectedMetricsStr = append(expectedMetricsStr, em.String())
		}

		returnedMetricsStr := make([]string, 0, len(metrics))
		for _, m := range metrics {
			returnedMetricsStr = append(returnedMetricsStr, m.Desc().String())
		}

		assert.ElementsMatch(t, expectedMetricsStr, returnedMetricsStr)
	})

	t.Run("two containers, different kind", func(t *testing.T) {
		t.Parallel()

		store := NewImageStore(reconcile(t), 2, 3)

		info := []ContainerInfo{
			{
				Namespace:      "test_ns",
				ControllerKind: "Deployment",
				ControllerName: "test_name",
				Container:      "test_container",
			},
			{
				Namespace:      "test_ns2",
				ControllerKind: "StatefulSet",
				ControllerName: "test_name2",
				Container:      "test_container2",
			},
		}

		expectedMetrics := []*prometheus.Desc{
			prometheus.NewDesc(
				"k8s_image_availability_exporter_registry_unavailable",
				"",
				nil,
				prometheus.Labels{
					"container": "test_container",
					"image":     "test_0",
					"kind":      "deployment",
					"name":      "test_name",
					"namespace": "test_ns",
				},
			),
			prometheus.NewDesc(
				"k8s_image_availability_exporter_authentication_failure",
				"",
				nil,
				prometheus.Labels{
					"container": "test_container",
					"image":     "test_0",
					"kind":      "deployment",
					"name":      "test_name",
					"namespace": "test_ns",
				},
			),
			prometheus.NewDesc(
				"k8s_image_availability_exporter_authorization_failure",
				"",
				nil,
				prometheus.Labels{
					"container": "test_container",
					"image":     "test_0",
					"kind":      "deployment",
					"name":      "test_name",
					"namespace": "test_ns",
				},
			),
			prometheus.NewDesc(
				"k8s_image_availability_exporter_unknown_error",
				"",
				nil,
				prometheus.Labels{
					"container": "test_container",
					"image":     "test_0",
					"kind":      "deployment",
					"name":      "test_name",
					"namespace": "test_ns",
				},
			),
			prometheus.NewDesc(
				"k8s_image_availability_exporter_available",
				"",
				nil,
				prometheus.Labels{
					"container": "test_container",
					"image":     "test_0",
					"kind":      "deployment",
					"name":      "test_name",
					"namespace": "test_ns",
				},
			),
			prometheus.NewDesc(
				"k8s_image_availability_exporter_absent",
				"",
				nil,
				prometheus.Labels{
					"container": "test_container",
					"image":     "test_0",
					"kind":      "deployment",
					"name":      "test_name",
					"namespace": "test_ns",
				},
			),
			prometheus.NewDesc(
				"k8s_image_availability_exporter_bad_image_format",
				"",
				nil,
				prometheus.Labels{
					"container": "test_container",
					"image":     "test_0",
					"kind":      "deployment",
					"name":      "test_name",
					"namespace": "test_ns",
				},
			),
			prometheus.NewDesc(
				"k8s_image_availability_exporter_registry_unavailable",
				"",
				nil,
				prometheus.Labels{
					"container": "test_container2",
					"image":     "test_0",
					"kind":      "statefulset",
					"name":      "test_name2",
					"namespace": "test_ns2",
				},
			),
			prometheus.NewDesc(
				"k8s_image_availability_exporter_authentication_failure",
				"",
				nil,
				prometheus.Labels{
					"container": "test_container2",
					"image":     "test_0",
					"kind":      "statefulset",
					"name":      "test_name2",
					"namespace": "test_ns2",
				},
			),
			prometheus.NewDesc(
				"k8s_image_availability_exporter_authorization_failure",
				"",
				nil,
				prometheus.Labels{
					"container": "test_container2",
					"image":     "test_0",
					"kind":      "statefulset",
					"name":      "test_name2",
					"namespace": "test_ns2",
				},
			),
			prometheus.NewDesc(
				"k8s_image_availability_exporter_unknown_error",
				"",
				nil,
				prometheus.Labels{
					"container": "test_container2",
					"image":     "test_0",
					"kind":      "statefulset",
					"name":      "test_name2",
					"namespace": "test_ns2",
				},
			),
			prometheus.NewDesc(
				"k8s_image_availability_exporter_available",
				"",
				nil,
				prometheus.Labels{
					"container": "test_container2",
					"image":     "test_0",
					"kind":      "statefulset",
					"name":      "test_name2",
					"namespace": "test_ns2",
				},
			),
			prometheus.NewDesc(
				"k8s_image_availability_exporter_absent",
				"",
				nil,
				prometheus.Labels{
					"container": "test_container2",
					"image":     "test_0",
					"kind":      "statefulset",
					"name":      "test_name2",
					"namespace": "test_ns2",
				},
			),
			prometheus.NewDesc(
				"k8s_image_availability_exporter_bad_image_format",
				"",
				nil,
				prometheus.Labels{
					"container": "test_container2",
					"image":     "test_0",
					"kind":      "statefulset",
					"name":      "test_name2",
					"namespace": "test_ns2",
				},
			),
		}

		insertImagesIntoStore(t, store, 1, 0, info)
		store.Check(2, 3)

		metrics := store.ExtractMetrics()
		require.Len(t, metrics, len(expectedMetrics))

		expectedMetricsStr := make([]string, 0, len(expectedMetrics))
		for _, em := range expectedMetrics {
			expectedMetricsStr = append(expectedMetricsStr, em.String())
		}

		returnedMetricsStr := make([]string, 0, len(metrics))
		for _, m := range metrics {
			returnedMetricsStr = append(returnedMetricsStr, m.Desc().String())
		}

		assert.ElementsMatch(t, expectedMetricsStr, returnedMetricsStr)
	})
}

var testContainer = []ContainerInfo{{
	Namespace:      "test_ns",
	ControllerKind: "Deployment",
	ControllerName: "test_name",
	Container:      "test_container",
}}

// metricValues returns the values of the metrics of the image keyed by the availability mode name.
func metricValues(t *testing.T, store *ImageStore, image string) map[string]float64 {
	t.Helper()

	values := make(map[string]float64)

	for _, m := range store.ExtractMetrics() {
		var metric dto.Metric
		require.NoError(t, m.Write(&metric))

		var metricImage string
		for _, label := range metric.GetLabel() {
			if label.GetName() == "image" {
				metricImage = label.GetValue()
			}
		}
		if metricImage != image {
			continue
		}

		desc := m.Desc().String()
		for _, mode := range AvailabilityModeDescMap {
			if strings.Contains(desc, `"k8s_image_availability_exporter_`+mode+`"`) {
				values[mode] = metric.GetGauge().GetValue()
			}
		}
	}

	return values
}

// countingCheck returns a check function that counts its calls per image.
func countingCheck(calls map[string]int) func(string) AvailabilityMode {
	return func(imageName string) AvailabilityMode {
		calls[imageName]++

		if strings.HasPrefix(imageName, "fail_") {
			return UnknownError
		}

		return Available
	}
}

// runPass checks all the batches of one pass.
func runPass(store *ImageStore) PassPlan {
	plan := store.StartPass()
	for i := range plan.Batches {
		store.Check(plan.Batch(i))
	}

	return plan
}

func TestImageStore_MetricsOnlyForCheckedImages(t *testing.T) {
	store := NewImageStore(reconcile(t), 50, 20)
	insertImagesIntoStore(t, store, 1, 1, testContainer)

	assert.Empty(t, store.ExtractMetrics(), "an image that has not been checked yet has no metrics")

	store.Check(50, 20)

	assert.Equal(t, map[string]float64{
		"available": 1, "absent": 0, "bad_image_format": 0, "registry_unavailable": 0,
		"authentication_failure": 0, "authorization_failure": 0, "unknown_error": 0,
	}, metricValues(t, store, "test_0"))

	assert.Equal(t, map[string]float64{
		"available": 0, "absent": 0, "bad_image_format": 0, "registry_unavailable": 0,
		"authentication_failure": 0, "authorization_failure": 0, "unknown_error": 1,
	}, metricValues(t, store, "fail_0"))

	// A new image does not get metrics until it is checked, the checked ones keep theirs.
	store.ReconcileImage("test_new", testContainer)

	assert.Empty(t, metricValues(t, store, "test_new"))
	assert.NotEmpty(t, metricValues(t, store, "test_0"))
}

func TestImageStore_StartPass(t *testing.T) {
	tests := []struct {
		name           string
		normal, failed int
		expected       PassPlan
	}{
		{name: "no images", expected: PassPlan{Batches: 1}},
		{name: "one full batch", normal: 50, expected: PassPlan{Batches: 1, Normal: 50}},
		{name: "one image over a batch", normal: 51, expected: PassPlan{Batches: 2, Normal: 51}},
		{name: "few failed images", normal: 1000, failed: 10, expected: PassPlan{Batches: 20, Normal: 1000, Failed: 10}},
		{name: "failed images define the batches", normal: 100, failed: 100, expected: PassPlan{Batches: 5, Normal: 100, Failed: 100}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := NewImageStore(reconcile(t), 50, 20)
			insertImagesIntoStore(t, store, tt.normal, tt.failed, testContainer)

			// The first pass moves the failed images to the queue of failed images.
			runPass(store)

			assert.Equal(t, tt.expected, store.StartPass())
		})
	}
}

func TestPassPlan_Batch(t *testing.T) {
	tests := []struct {
		plan           PassPlan
		normal, failed []int
	}{
		{plan: PassPlan{Batches: 1}, normal: []int{0}, failed: []int{0}},
		{plan: PassPlan{Batches: 2, Normal: 51}, normal: []int{25, 26}, failed: []int{0, 0}},
		{plan: PassPlan{Batches: 5, Normal: 100, Failed: 100}, normal: []int{20, 20, 20, 20, 20}, failed: []int{20, 20, 20, 20, 20}},
		{plan: PassPlan{Batches: 4, Normal: 200, Failed: 2}, normal: []int{50, 50, 50, 50}, failed: []int{0, 1, 0, 1}},
	}

	for _, tt := range tests {
		var normal, failed []int
		for i := range tt.plan.Batches {
			n, f := tt.plan.Batch(i)
			normal, failed = append(normal, n), append(failed, f)
		}

		assert.Equal(t, tt.normal, normal, "%+v", tt.plan)
		assert.Equal(t, tt.failed, failed, "%+v", tt.plan)
	}
}

func TestImageStore_PassChecksEveryImageOnce(t *testing.T) {
	calls := make(map[string]int)
	store := NewImageStore(countingCheck(calls), 50, 20)
	insertImagesIntoStore(t, store, 1000, 10, testContainer)

	for pass := 1; pass <= 3; pass++ {
		runPass(store)

		require.Len(t, calls, 1010)
		for image, count := range calls {
			require.Equal(t, pass, count, "image %s after pass %d", image, pass)
		}
	}

	assert.Len(t, store.ExtractMetrics(), 1010*7)
}

func TestImageStore_RemovedImageIsNotQueuedTwice(t *testing.T) {
	calls := make(map[string]int)
	store := NewImageStore(countingCheck(calls), 50, 20)
	insertImagesIntoStore(t, store, 2, 0, testContainer)
	runPass(store)

	// test_0 is removed and added back while its queue entry is still there.
	store.collectGarbage(func(image string) []ContainerInfo {
		if image == "test_0" {
			return nil
		}

		return testContainer
	})
	assert.Empty(t, metricValues(t, store, "test_0"))

	store.ReconcileImage("test_0", testContainer)
	assert.Empty(t, metricValues(t, store, "test_0"), "an image that is added back has to be checked again")

	plan := runPass(store)
	assert.Equal(t, PassPlan{Batches: 1, Normal: 2}, plan)
	assert.Equal(t, map[string]int{"test_0": 2, "test_1": 2}, calls)
	assert.NotEmpty(t, metricValues(t, store, "test_0"))
}

func TestImageStore_ImageRemovedDuringItsCheck(t *testing.T) {
	var (
		store *ImageStore
		calls int
	)

	store = NewImageStore(func(string) AvailabilityMode {
		calls++

		if calls == 1 {
			// The image is removed while it is being checked.
			store.collectGarbage(func(string) []ContainerInfo { return nil })
		}

		return Available
	}, 50, 20)

	store.ReconcileImage("test_0", testContainer)
	runPass(store)
	assert.Empty(t, store.ExtractMetrics())

	// The image is added back: it has to be queued and checked again.
	store.ReconcileImage("test_0", testContainer)
	runPass(store)

	assert.Equal(t, 2, calls)
	assert.NotEmpty(t, metricValues(t, store, "test_0"))
}

func TestImageStore_CheckWithShrunkQueue(t *testing.T) {
	store := NewImageStore(reconcile(t), 50, 20)
	insertImagesIntoStore(t, store, 1, 0, testContainer)

	// The queues may get shorter than planned during a pass.
	assert.NotPanics(t, func() { store.Check(10, 10) })
}

func TestImageStore_StartPassSortsQueues(t *testing.T) {
	var checked []string
	store := NewImageStore(func(image string) AvailabilityMode {
		checked = append(checked, image)

		if strings.HasPrefix(image, "registry.b/") {
			return Absent
		}

		return Available
	}, 50, 20)

	images := []string{
		"registry.b/app:v2", "registry.a/web:v1", "registry.b/app:v1",
		"registry.a/api:v1", "registry.a/web:v2", "registry.a/api@sha256:abc",
	}
	for _, image := range images {
		store.ReconcileImage(image, testContainer)
	}

	runPass(store)
	assert.Equal(t, []string{
		"registry.a/api:v1", "registry.a/api@sha256:abc", "registry.a/web:v1", "registry.a/web:v2",
		"registry.b/app:v1", "registry.b/app:v2",
	}, checked)

	// An image added later takes its place in the next pass; failed images are still checked first.
	store.ReconcileImage("registry.a/api:v0", testContainer)
	store.ReconcileImage("registry.b/app:v0", testContainer)

	checked = nil
	runPass(store)
	assert.Equal(t, []string{
		"registry.b/app:v1", "registry.b/app:v2",
		"registry.a/api:v0", "registry.a/api:v1", "registry.a/api@sha256:abc", "registry.a/web:v1", "registry.a/web:v2",
		"registry.b/app:v0",
	}, checked)
}
