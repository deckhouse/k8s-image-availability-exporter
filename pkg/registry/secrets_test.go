package registry

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	k8sapierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/cache"
)

func Test_newSecretIndexer(t *testing.T) {
	secretsResource := schema.GroupResource{Resource: "secrets"}
	pullSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: "app", Name: "registry"},
		Type:       corev1.SecretTypeDockerConfigJson,
		Data:       map[string][]byte{corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`)},
	}
	otherSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: "app", Name: "database"},
		Type:       corev1.SecretTypeOpaque,
		Data:       map[string][]byte{"password": []byte("secret")},
	}

	tests := []struct {
		name        string
		listErr     error
		wantIndexer bool
		wantErr     bool
	}{
		{name: "allowed", wantIndexer: true},
		{name: "forbidden", listErr: k8sapierrors.NewForbidden(secretsResource, "", errors.New("RBAC: access denied"))},
		{name: "unauthorized", listErr: k8sapierrors.NewUnauthorized("unauthorized")},
		{name: "other API error", listErr: k8sapierrors.NewInternalError(errors.New("etcd is down"))},
		{name: "not an API error", listErr: errors.New("connection refused"), wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := fake.NewClientset(pullSecret, otherSecret)
			if tt.listErr != nil {
				client.PrependReactor("list", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
					return true, nil, tt.listErr
				})
				client.PrependWatchReactor("secrets", func(k8stesting.Action) (bool, watch.Interface, error) {
					return true, nil, tt.listErr
				})
			}

			factory := informers.NewSharedInformerFactory(client, time.Hour)

			indexer, err := newSecretIndexer(context.Background(), client, factory.Core().V1().Secrets())
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)

			// Upstream issue #343: startup must not hang.
			stopCh := make(chan struct{})
			timeout := time.AfterFunc(10*time.Second, func() { close(stopCh) })
			factory.Start(stopCh)
			syncResult := factory.WaitForCacheSync(stopCh)
			if timeout.Stop() {
				close(stopCh)
			}
			for informerType, synced := range syncResult {
				require.True(t, synced, "informer %v did not sync within 10s", informerType)
			}

			if !tt.wantIndexer {
				require.Nil(t, indexer)
				return
			}
			require.NotNil(t, indexer)
			obj, exists, err := indexer.GetByKey("app/registry")
			require.NoError(t, err)
			require.True(t, exists)
			require.Equal(t, pullSecret.Data, obj.(*corev1.Secret).Data)

			obj, exists, err = indexer.GetByKey("app/database")
			require.NoError(t, err)
			require.True(t, exists)
			require.Empty(t, obj.(*corev1.Secret).Data, "only image pull secrets keep their data in the cache")
		})
	}
}

func Test_GetImagePullSecrets(t *testing.T) {
	const image = "registry.example.com/app:1.0"

	newControllerIndexers := func(secretIndexer cache.Indexer) ControllerIndexers {
		newIndexer := func() cache.Indexer { return cache.NewIndexer(cache.MetaNamespaceKeyFunc, imageIndexers) }
		ci := ControllerIndexers{
			serviceAccountIndexer: cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{}),
			deploymentIndexer:     newIndexer(),
			statefulSetIndexer:    newIndexer(),
			daemonSetIndexer:      newIndexer(),
			cronJobIndexer:        newIndexer(),
			secretIndexer:         secretIndexer,
		}
		require.NoError(t, ci.deploymentIndexer.Add(&controllerWithContainerInfos{
			ObjectMeta:           metav1.ObjectMeta{Namespace: "app", Name: "web"},
			controllerKind:       "Deployment",
			containerToImages:    map[string]string{"web": image},
			pullSecretReferences: []corev1.LocalObjectReference{{Name: "registry"}},
			enabled:              true,
		}))
		return ci
	}

	t.Run("without access to secrets", func(t *testing.T) {
		ci := newControllerIndexers(nil)
		require.NotPanics(t, func() {
			require.Nil(t, ci.GetImagePullSecrets(image))
		})
	})

	t.Run("with access to secrets", func(t *testing.T) {
		secrets := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{})
		require.NoError(t, secrets.Add(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "app", Name: "registry"}}))

		got := newControllerIndexers(secrets).GetImagePullSecrets(image)
		require.Len(t, got, 1)
		require.Equal(t, "registry", got[0].Name)
	})
}
