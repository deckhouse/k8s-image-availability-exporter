package registry

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/utils/ptr"
)

type testRegistry struct {
	host     string
	mu       sync.Mutex
	requests map[string]int // "repo:tag" -> manifest requests
}

// newTestRegistry serves the manifests of the given images ("app:1.0"), anything else is 404.
func newTestRegistry(t *testing.T, manifests ...string) *testRegistry {
	return newAuthTestRegistry(t, "", "", manifests...)
}

func newAuthTestRegistry(t *testing.T, username, password string, manifests ...string) *testRegistry {
	t.Helper()
	reg := &testRegistry{requests: map[string]int{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if username != "" {
			if u, p, ok := r.BasicAuth(); !ok || u != username || p != password {
				w.Header().Set("WWW-Authenticate", `Basic realm="test"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
		}
		repo, tag, ok := strings.Cut(strings.TrimPrefix(r.URL.Path, "/v2/"), "/manifests/")
		if !ok {
			return
		}
		reg.mu.Lock()
		reg.requests[repo+":"+tag]++
		reg.mu.Unlock()
		for _, m := range manifests {
			if m == repo+":"+tag {
				w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
				w.Header().Set("Docker-Content-Digest", "sha256:33e0bbc7ca9ecf108140af6288c7c9d1ecc77548cbfd3952fd8466a75edefe57")
				w.Header().Set("Content-Length", "2")
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	require.NoError(t, err)
	reg.host = u.Host
	return reg
}

func (r *testRegistry) image(name string) string { return r.host + "/" + name }

func (r *testRegistry) requested(name string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.requests[name]
}

func deployment(name string, replicas int32, images ...string) *appsv1.Deployment {
	var containers []corev1.Container
	for i, image := range images {
		containers = append(containers, corev1.Container{Name: "c" + string(rune('0'+i)), Image: image})
	}
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: "app", Name: name},
		Spec: appsv1.DeploymentSpec{
			Replicas: ptr.To(replicas),
			Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: containers}},
		},
	}
}

func startChecker(t *testing.T, ignored, allowed []regexp.Regexp, deployments ...*appsv1.Deployment) *Checker {
	t.Helper()
	objects := []runtime.Object{&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "app"}}}
	for _, d := range deployments {
		objects = append(objects, d)
	}
	stopCh := make(chan struct{})
	t.Cleanup(func() { close(stopCh) })

	rc := NewChecker(stopCh, fake.NewClientset(objects...), false, true, nil, nil, ignored, allowed, "", "", nil, nil, 5)
	checkAll(rc)
	return rc
}

func checkAll(rc *Checker) {
	rc.runPass(nil, 0, func() {})
}

// availability returns image -> availability mode from the metrics.
func availability(t *testing.T, rc *Checker) map[string]string {
	t.Helper()
	reg := prometheus.NewRegistry()
	require.NoError(t, reg.Register(rc))
	families, err := reg.Gather()
	require.NoError(t, err)

	result := map[string]string{}
	for _, family := range families {
		mode := strings.TrimPrefix(family.GetName(), "k8s_image_availability_exporter_")
		for _, m := range family.GetMetric() {
			if m.GetGauge().GetValue() != 1 {
				continue
			}
			for _, l := range m.GetLabel() {
				if l.GetName() == "image" {
					result[l.GetValue()] = mode
				}
			}
		}
	}
	return result
}

func TestChecker(t *testing.T) {
	reg := newTestRegistry(t, "app:1.0")

	rc := startChecker(t, []regexp.Regexp{*regexp.MustCompile("/ignored:")}, nil,
		deployment("web", 1, reg.image("app:1.0"), reg.image("app:missing")),
		deployment("batch", 1, reg.image("ignored:1.0")),
		deployment("scaled-down", 0, reg.image("stopped:1.0")),
	)

	require.Equal(t, map[string]string{
		reg.image("app:1.0"):     "available",
		reg.image("app:missing"): "absent",
	}, availability(t, rc))

	require.Positive(t, reg.requested("app:1.0"))
	require.Positive(t, reg.requested("app:missing"))
	require.Zero(t, reg.requested("ignored:1.0"), "ignored images are not checked")
	require.Zero(t, reg.requested("stopped:1.0"), "images of scaled down deployments are not checked")
}

func TestCheckerAllowedImages(t *testing.T) {
	reg := newTestRegistry(t, "app:1.0", "other:1.0")

	rc := startChecker(t, nil, []regexp.Regexp{*regexp.MustCompile("/app:")},
		deployment("web", 1, reg.image("app:1.0"), reg.image("other:1.0")),
	)

	require.Equal(t, map[string]string{reg.image("app:1.0"): "available"}, availability(t, rc))
	require.Zero(t, reg.requested("other:1.0"))
}

func TestCheckerNamespaceLabeledLater(t *testing.T) {
	reg := newTestRegistry(t, "app:1.0")
	client := fake.NewClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "app"}},
		deployment("web", 1, reg.image("app:1.0")),
	)
	stopCh := make(chan struct{})
	t.Cleanup(func() { close(stopCh) })

	rc := NewChecker(stopCh, client, false, true, nil, nil, nil, nil, "", "monitored", nil, nil, 5)
	checkAll(rc)
	require.Empty(t, availability(t, rc), "the namespace is not labeled yet")

	_, err := client.CoreV1().Namespaces().Update(t.Context(), &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{Name: "app", Labels: map[string]string{"monitored": "true"}},
	}, metav1.UpdateOptions{})
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		checkAll(rc)
		return reg.requested("app:1.0") > 0
	}, 5*time.Second, 50*time.Millisecond)
	require.Equal(t, map[string]string{reg.image("app:1.0"): "available"}, availability(t, rc))
}

func TestCheckerPullSecret(t *testing.T) {
	reg := newAuthTestRegistry(t, "user", "pass", "app:1.0", "other:1.0")

	withSecret := deployment("with-secret", 1, reg.image("app:1.0"))
	withSecret.Spec.Template.Spec.ImagePullSecrets = []corev1.LocalObjectReference{{Name: "registry"}}
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: "app", Name: "registry"},
		Type:       corev1.SecretTypeDockerConfigJson,
		Data: map[string][]byte{corev1.DockerConfigJsonKey: []byte(
			`{"auths":{"` + reg.host + `":{"username":"user","password":"pass"}}}`)},
	}

	client := fake.NewClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "app"}},
		secret,
		withSecret,
		deployment("without-secret", 1, reg.image("other:1.0")),
	)
	stopCh := make(chan struct{})
	t.Cleanup(func() { close(stopCh) })

	rc := NewChecker(stopCh, client, false, true, nil, nil, nil, nil, "", "", nil, nil, 5)
	checkAll(rc)

	require.Equal(t, map[string]string{
		reg.image("app:1.0"):   "available",
		reg.image("other:1.0"): "authentication_failure",
	}, availability(t, rc))
}
