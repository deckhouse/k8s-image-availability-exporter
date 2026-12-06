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
	// Checked images only have metrics
	Checked bool
}

type ImageStore struct {
	lock sync.RWMutex

	imageSet map[string]ImageInfo
	queue    *deque.Deque[string]
	errQueue *deque.Deque[string]
	// tracked images are queued or being checked: an image added back is not queued twice
	tracked map[string]struct{}

	check checkFunc

	normalBatchSize int
	failedBatchSize int
}

// PassPlan is one pass over all queued images split into batches.
type PassPlan struct {
	Batches int
	Normal  int
	Failed  int
}

// Batch returns the number of images to check in the i-th batch; the batches add up to Normal and Failed.
func (p PassPlan) Batch(i int) (normal, failed int) {
	share := func(total int) int {
		return total*(i+1)/p.Batches - total*i/p.Batches
	}
	return share(p.Normal), share(p.Failed)
}

type checkFunc func(imageName string) AvailabilityMode
type gcFunc func(image string) []ContainerInfo

func newQueue(baseCap int) *deque.Deque[string] {
	q := &deque.Deque[string]{}
	q.SetBaseCap(baseCap)
	return q
}

func NewImageStore(check checkFunc, normalBatchSize, failedBatchSize int) *ImageStore {
	return &ImageStore{
		imageSet: make(map[string]ImageInfo),
		queue:    newQueue(2048),
		errQueue: newQueue(512),
		tracked:  make(map[string]struct{}),

		check: check,

		normalBatchSize: normalBatchSize,
		failedBatchSize: failedBatchSize,
	}
}

func (s *ImageStore) RunGC(gc gcFunc) {
	go wait.Forever(func() {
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

	}, 5*time.Minute)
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

// StartPass plans a pass over the queued images. The queues are sorted, so the images of a repository
// are checked together and share the authentication.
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
	if b <= 0 {
		return 0
	}
	return (a + b - 1) / b
}

// Check concurrently checks a batch of failed and normal images.
func (s *ImageStore) Check(normal, failed int) {
	s.lock.Lock()
	images := append(s.pop(s.errQueue, failed), s.pop(s.queue, normal)...)
	s.lock.Unlock()

	results := make([]AvailabilityMode, len(images))
	var wg sync.WaitGroup
	for i, image := range images {
		wg.Go(func() { results[i] = s.check(image) })
	}
	wg.Wait()

	s.lock.Lock()
	defer s.lock.Unlock()
	for i, image := range images {
		imageInfo, ok := s.imageSet[image]
		if !ok {
			delete(s.tracked, image)
			continue
		}
		imageInfo.AvailMode = results[i]
		imageInfo.Checked = true
		s.imageSet[image] = imageInfo

		if results[i] == Available {
			s.queue.PushBack(image)
		} else {
			s.errQueue.PushBack(image)
		}
	}
}

// pop takes up to n images that are still used. s.lock must be held.
func (s *ImageStore) pop(queue *deque.Deque[string], n int) (images []string) {
	for len(images) < n && queue.Len() > 0 {
		image := queue.PopFront()
		if _, ok := s.imageSet[image]; !ok {
			delete(s.tracked, image)
			continue
		}
		images = append(images, image)
	}
	return images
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
