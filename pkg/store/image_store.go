package store

import (
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gammazero/deque"
	"github.com/prometheus/client_golang/prometheus"
	"k8s.io/apimachinery/pkg/util/wait"
)

type AvailabilityMode int

const (
	Available AvailabilityMode = iota
	Absent
	BadImageName
	RegistryUnavailable
	AuthnFailure
	AuthzFailure
	UnknownError
)

var AvailabilityModeDescMap = map[AvailabilityMode]string{
	Available:           "available",
	Absent:              "absent",
	BadImageName:        "bad_image_format",
	RegistryUnavailable: "registry_unavailable",
	AuthnFailure:        "authentication_failure",
	AuthzFailure:        "authorization_failure",
	UnknownError:        "unknown_error",
}

func (a AvailabilityMode) String() string {
	return AvailabilityModeDescMap[a]
}

type ContainerInfo struct {
	Namespace      string
	ControllerKind string
	ControllerName string
	Container      string
}

type ImageInfo struct {
	ContainerInfo map[ContainerInfo]struct{}
	AvailMode     AvailabilityMode
	// Checked is false until the first check of the image completes.
	// Metrics are only exposed for checked images.
	Checked bool
}

type ImageStore struct {
	lock sync.RWMutex

	imageSet map[string]ImageInfo
	queue    *deque.Deque[string]
	errQueue *deque.Deque[string]
	// tracked holds the images that are in one of the queues or are being checked right now.
	// It keeps an image that is removed and added back from getting a second queue entry.
	tracked map[string]struct{}

	check checkFunc

	normalBatchSize int
	failedBatchSize int
}

// PassPlan describes one pass over all images: how many images of each queue it checks
// and the number of batches the checks are split into.
type PassPlan struct {
	Batches int
	Normal  int
	Failed  int
}

// Batch returns the number of images of each queue to check in the i-th batch (starting from 0).
// The images are spread evenly, and the batches add up to exactly Normal and Failed images,
// so that every image is checked once per pass.
func (p PassPlan) Batch(i int) (normal, failed int) {
	share := func(total int) int {
		return total*(i+1)/p.Batches - total*i/p.Batches
	}

	return share(p.Normal), share(p.Failed)
}

type checkFunc func(imageName string) AvailabilityMode
type gcFunc func(image string) []ContainerInfo

// NewImageStore creates a store that checks at most normalBatchSize available (or not yet checked) images
// and at most failedBatchSize failed images per batch.
func NewImageStore(check checkFunc, normalBatchSize, failedBatchSize int) *ImageStore {
	return &ImageStore{
		imageSet: make(map[string]ImageInfo),
		queue:    deque.New[string](2048, 2048),
		errQueue: deque.New[string](512, 512),
		tracked:  make(map[string]struct{}),

		check: check,

		normalBatchSize: normalBatchSize,
		failedBatchSize: failedBatchSize,
	}
}

func (s *ImageStore) RunGC(gc gcFunc) {
	go wait.Forever(func() { s.collectGarbage(gc) }, 5*time.Minute)
}

// collectGarbage refreshes the containers of every image and drops the images that are no longer used.
// The queue entry of a dropped image stays until it is popped.
func (s *ImageStore) collectGarbage(gc gcFunc) {
	s.lock.Lock()
	defer s.lock.Unlock()

	for image, imgInfo := range s.imageSet {
		ci := gc(image)

		if len(ci) == 0 {
			delete(s.imageSet, image)

			continue
		}

		imgInfo.ContainerInfo = containerInfoSliceToSet(ci)
		s.imageSet[image] = imgInfo
	}
}

func (s *ImageStore) ExtractMetrics() (ret []prometheus.Metric) {
	s.lock.RLock()
	defer s.lock.RUnlock()

	for imageName, info := range s.imageSet {
		if !info.Checked {
			continue
		}

		for containerInfo := range info.ContainerInfo {
			ret = append(ret, newNamedConstMetrics(containerInfo.ControllerKind, containerInfo.ControllerName,
				containerInfo.Namespace, containerInfo.Container, imageName, info.AvailMode)...)
		}
	}

	return
}

func (s *ImageStore) ReconcileImage(imageName string, containerInfos []ContainerInfo) {
	s.lock.Lock()
	defer s.lock.Unlock()

	if len(containerInfos) == 0 {
		return
	}

	imageInfo, ok := s.imageSet[imageName]
	if !ok {
		containerInfoMap := containerInfoSliceToSet(containerInfos)

		s.imageSet[imageName] = ImageInfo{ContainerInfo: containerInfoMap}

		if _, ok := s.tracked[imageName]; !ok {
			s.tracked[imageName] = struct{}{}
			s.queue.PushBack(imageName)
		}

		return
	}

	for _, ci := range containerInfos {
		imageInfo.ContainerInfo[ci] = struct{}{}
	}

	s.imageSet[imageName] = imageInfo
}

// StartPass plans a pass over all the images that are queued now. The pass is split into the least number
// of batches that keeps a batch within normalBatchSize and failedBatchSize images.
//
// The queues are sorted by image name, so that the images of a repository are checked in a row
// and share the registry authentication.
func (s *ImageStore) StartPass() PassPlan {
	s.lock.Lock()
	defer s.lock.Unlock()

	sortQueue(s.queue)
	sortQueue(s.errQueue)

	normal, failed := s.queue.Len(), s.errQueue.Len()

	return PassPlan{
		Batches: max(1, ceilDiv(normal, s.normalBatchSize), ceilDiv(failed, s.failedBatchSize)),
		Normal:  normal,
		Failed:  failed,
	}
}

func sortQueue(queue *deque.Deque[string]) {
	images := make([]string, queue.Len())
	for i := range images {
		images[i] = queue.At(i)
	}

	slices.Sort(images)

	for i, image := range images {
		queue.Set(i, image)
	}
}

func ceilDiv(a, b int) int {
	return (a + b - 1) / b
}

// Check checks one batch: up to failed images that failed their last check and up to normal other images.
func (s *ImageStore) Check(normal, failed int) {
	s.popCheckPush(s.errQueue, failed)
	s.popCheckPush(s.queue, normal)
}

func (s *ImageStore) popCheckPush(queue *deque.Deque[string], count int) {
	for range count {
		s.lock.Lock()

		if queue.Len() == 0 {
			s.lock.Unlock()
			return
		}

		image := queue.PopFront()

		if _, ok := s.imageSet[image]; !ok {
			delete(s.tracked, image)
			s.lock.Unlock()
			continue
		}
		s.lock.Unlock()

		availMode := s.check(image)

		s.lock.Lock()

		imageInfo, ok := s.imageSet[image]
		if !ok {
			delete(s.tracked, image)
			s.lock.Unlock()
			continue
		}
		imageInfo.AvailMode = availMode
		imageInfo.Checked = true
		s.imageSet[image] = imageInfo

		if availMode == Available {
			s.queue.PushBack(image)
		} else {
			s.errQueue.PushBack(image)
		}

		s.lock.Unlock()
	}
}

func containerInfoSliceToSet(containerInfos []ContainerInfo) map[ContainerInfo]struct{} {
	var containerInfoMap = make(map[ContainerInfo]struct{})
	for _, ci := range containerInfos {
		containerInfoMap[ci] = struct{}{}
	}

	return containerInfoMap
}

func newNamedConstMetrics(ownerKind, ownerName, namespace, container, image string, avalMode AvailabilityMode) (ret []prometheus.Metric) {
	labels := map[string]string{
		"namespace": namespace,
		"container": container,
		"image":     image,
		"kind":      strings.ToLower(ownerKind),
		"name":      ownerName,
	}

	return getMetric(labels, avalMode)
}

func getMetric(labels map[string]string, mode AvailabilityMode) (ret []prometheus.Metric) {
	for availMode, desc := range AvailabilityModeDescMap {
		var value float64
		if availMode == mode {
			value = 1
		}

		ret = append(ret, prometheus.MustNewConstMetric(
			prometheus.NewDesc("k8s_image_availability_exporter_"+desc, "", nil, labels),
			prometheus.GaugeValue,
			value,
		))
	}

	return
}
