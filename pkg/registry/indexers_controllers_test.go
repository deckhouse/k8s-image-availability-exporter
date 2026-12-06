package registry

import (
	"testing"

	"github.com/flant/k8s-image-availability-exporter/pkg/store"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/cache"
	"k8s.io/utils/ptr"
)

var testPodSpec = corev1.PodSpec{
	Containers: []corev1.Container{
		{Name: "app", Image: "registry.example.com/app:1.0"},
		{Name: "sidecar", Image: "registry.example.com/sidecar:2.0"},
	},
	ImagePullSecrets:   []corev1.LocalObjectReference{{Name: "registry"}},
	ServiceAccountName: "app",
}

func TestGetImagesFromControllers(t *testing.T) {
	meta := metav1.ObjectMeta{Namespace: "ns", Name: "app"}
	template := corev1.PodTemplateSpec{Spec: testPodSpec}

	tests := []struct {
		name      string
		transform func(interface{}) (interface{}, error)
		obj       interface{}
		kind      string
		enabled   bool
	}{
		{"deployment", getImagesFromDeployment,
			&appsv1.Deployment{ObjectMeta: meta, Spec: appsv1.DeploymentSpec{Replicas: ptr.To[int32](2), Template: template}}, "Deployment", true},
		{"deployment scaled to zero", getImagesFromDeployment,
			&appsv1.Deployment{ObjectMeta: meta, Spec: appsv1.DeploymentSpec{Replicas: ptr.To[int32](0), Template: template}}, "Deployment", false},
		{"statefulset", getImagesFromStatefulSet,
			&appsv1.StatefulSet{ObjectMeta: meta, Spec: appsv1.StatefulSetSpec{Replicas: ptr.To[int32](1), Template: template}}, "StatefulSet", true},
		{"statefulset scaled to zero", getImagesFromStatefulSet,
			&appsv1.StatefulSet{ObjectMeta: meta, Spec: appsv1.StatefulSetSpec{Replicas: ptr.To[int32](0), Template: template}}, "StatefulSet", false},
		{"daemonset", getImagesFromDaemonSet,
			&appsv1.DaemonSet{ObjectMeta: meta, Spec: appsv1.DaemonSetSpec{Template: template}, Status: appsv1.DaemonSetStatus{CurrentNumberScheduled: 3}}, "DaemonSet", true},
		{"daemonset not scheduled", getImagesFromDaemonSet,
			&appsv1.DaemonSet{ObjectMeta: meta, Spec: appsv1.DaemonSetSpec{Template: template}}, "DaemonSet", false},
		{"cronjob", getImagesFromCronJob,
			&batchv1.CronJob{ObjectMeta: meta, Spec: batchv1.CronJobSpec{Suspend: ptr.To(false), JobTemplate: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Template: template}}}}, "CronJob", true},
		{"cronjob suspended", getImagesFromCronJob,
			&batchv1.CronJob{ObjectMeta: meta, Spec: batchv1.CronJobSpec{Suspend: ptr.To(true), JobTemplate: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Template: template}}}}, "CronJob", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, err := tt.transform(tt.obj)
			require.NoError(t, err)
			cis := out.(*controllerWithContainerInfos)
			require.Equal(t, tt.kind, cis.controllerKind)
			require.Equal(t, tt.enabled, cis.enabled)
			require.Equal(t, "ns", cis.Namespace)
			require.Equal(t, map[string]string{
				"app":     "registry.example.com/app:1.0",
				"sidecar": "registry.example.com/sidecar:2.0",
			}, cis.containerToImages)
			require.Equal(t, testPodSpec.ImagePullSecrets, cis.pullSecretReferences)
			require.Equal(t, "app", cis.serviceAccountName)

			// already transformed objects are passed through
			again, err := tt.transform(cis)
			require.NoError(t, err)
			require.Same(t, cis, again)
		})
	}
}

func newTestIndexers(t *testing.T, nsLabel string, namespaces ...*corev1.Namespace) ControllerIndexers {
	t.Helper()
	newIndexer := func() cache.Indexer { return cache.NewIndexer(cache.MetaNamespaceKeyFunc, imageIndexers) }
	ci := ControllerIndexers{
		namespaceIndexer:      cache.NewIndexer(cache.MetaNamespaceKeyFunc, namespaceIndexers(nsLabel)),
		serviceAccountIndexer: cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{}),
		deploymentIndexer:     newIndexer(),
		statefulSetIndexer:    newIndexer(),
		daemonSetIndexer:      newIndexer(),
		cronJobIndexer:        newIndexer(),
	}
	for _, ns := range namespaces {
		require.NoError(t, ci.namespaceIndexer.Add(ns))
	}
	return ci
}

func TestGetContainerInfosForImage(t *testing.T) {
	const image = "registry.example.com/app:1.0"
	add := func(t *testing.T, ci ControllerIndexers, ns, name, kind string, enabled bool) {
		require.NoError(t, ci.deploymentIndexer.Add(&controllerWithContainerInfos{
			ObjectMeta:        metav1.ObjectMeta{Namespace: ns, Name: name},
			controllerKind:    kind,
			containerToImages: map[string]string{"app": image, "other": "registry.example.com/other:1.0"},
			enabled:           enabled,
		}))
	}
	ns := func(name string, labels map[string]string) *corev1.Namespace {
		return &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: labels}}
	}

	t.Run("enabled controllers in watched namespaces", func(t *testing.T) {
		ci := newTestIndexers(t, "", ns("a", nil))
		add(t, ci, "a", "web", "Deployment", true)
		add(t, ci, "a", "stopped", "Deployment", false)
		add(t, ci, "unknown", "web", "Deployment", true)

		require.Equal(t, []store.ContainerInfo{
			{Namespace: "a", ControllerKind: "Deployment", ControllerName: "web", Container: "app"},
		}, ci.GetContainerInfosForImage(image))
	})

	t.Run("force check of disabled controllers", func(t *testing.T) {
		ci := newTestIndexers(t, "", ns("a", nil))
		ci.forceCheckDisabledControllerKinds = []string{"deployment"}
		add(t, ci, "a", "stopped", "Deployment", false)

		require.Len(t, ci.GetContainerInfosForImage(image), 1)
	})

	t.Run("namespace label", func(t *testing.T) {
		ci := newTestIndexers(t, "monitored", ns("on", map[string]string{"monitored": "true"}), ns("off", nil))
		add(t, ci, "on", "web", "Deployment", true)
		add(t, ci, "off", "web", "Deployment", true)

		infos := ci.GetContainerInfosForImage(image)
		require.Len(t, infos, 1)
		require.Equal(t, "on", infos[0].Namespace)
	})
}

func TestExtractPullSecretRefs(t *testing.T) {
	ci := newTestIndexers(t, "")
	require.NoError(t, ci.serviceAccountIndexer.Add(&corev1.ServiceAccount{
		ObjectMeta:       metav1.ObjectMeta{Namespace: "ns", Name: "default"},
		ImagePullSecrets: []corev1.LocalObjectReference{{Name: "default-secret"}},
	}))
	require.NoError(t, ci.serviceAccountIndexer.Add(&corev1.ServiceAccount{
		ObjectMeta:       metav1.ObjectMeta{Namespace: "ns", Name: "app"},
		ImagePullSecrets: []corev1.LocalObjectReference{{Name: "sa-secret"}},
	}))

	tests := []struct {
		name string
		cis  *controllerWithContainerInfos
		want []string
	}{
		{"pod secrets take precedence over the service account",
			&controllerWithContainerInfos{ObjectMeta: metav1.ObjectMeta{Namespace: "ns"}, serviceAccountName: "app",
				pullSecretReferences: []corev1.LocalObjectReference{{Name: "pod-secret"}}},
			[]string{"ns/pod-secret"}},
		{"secrets of the service account",
			&controllerWithContainerInfos{ObjectMeta: metav1.ObjectMeta{Namespace: "ns"}, serviceAccountName: "app"},
			[]string{"ns/sa-secret"}},
		{"default service account",
			&controllerWithContainerInfos{ObjectMeta: metav1.ObjectMeta{Namespace: "ns"}},
			[]string{"ns/default-secret"}},
		{"missing service account",
			&controllerWithContainerInfos{ObjectMeta: metav1.ObjectMeta{Namespace: "ns"}, serviceAccountName: "missing"},
			nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, ci.ExtractPullSecretRefs(tt.cis))
		})
	}
}
