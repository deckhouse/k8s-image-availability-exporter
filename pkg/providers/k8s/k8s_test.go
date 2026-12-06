package k8s

import (
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func dockerConfigJSONSecret(config string) corev1.Secret {
	return corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: "app", Name: "registry"},
		Type:       corev1.SecretTypeDockerConfigJson,
		Data:       map[string][]byte{corev1.DockerConfigJsonKey: []byte(config)},
	}
}

func resolve(t *testing.T, p *Provider, registry string) (string, string) {
	t.Helper()
	kc, err := p.GetAuthKeychain(registry + "/app:1.0")
	require.NoError(t, err)
	reg, err := name.NewRegistry(registry)
	require.NoError(t, err)
	auth, err := kc.Resolve(reg)
	require.NoError(t, err)
	cfg, err := auth.Authorization()
	require.NoError(t, err)
	return cfg.Username, cfg.Password
}

func TestGetAuthKeychain(t *testing.T) {
	tests := []struct {
		name     string
		secret   corev1.Secret
		registry string
		username string
	}{
		{
			name:     "private registry",
			secret:   dockerConfigJSONSecret(`{"auths":{"registry.example.com":{"username":"user","password":"pass"}}}`),
			registry: "registry.example.com",
			username: "user",
		},
		{
			name:     "docker.io key is normalized to index.docker.io",
			secret:   dockerConfigJSONSecret(`{"auths":{"https://docker.io/v1/":{"username":"user","password":"pass"}}}`),
			registry: name.DefaultRegistry,
			username: "user",
		},
		{
			name: "legacy dockercfg format",
			secret: corev1.Secret{
				Type: corev1.SecretTypeDockercfg,
				Data: map[string][]byte{corev1.DockerConfigKey: []byte(`{"docker.io":{"username":"user","password":"pass"}}`)},
			},
			registry: name.DefaultRegistry,
			username: "user",
		},
		{
			name: "secrets of other types are ignored",
			secret: corev1.Secret{
				Type: corev1.SecretTypeOpaque,
				Data: map[string][]byte{corev1.DockerConfigJsonKey: []byte(`{"auths":{"registry.example.com":{"username":"user","password":"pass"}}}`)},
			},
			registry: "registry.example.com",
			username: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := NewProvider(func(string) []corev1.Secret { return []corev1.Secret{tt.secret} })
			username, _ := resolve(t, p, tt.registry)
			require.Equal(t, tt.username, username)
		})
	}
}

func TestGetAuthKeychainInvalidConfig(t *testing.T) {
	p := NewProvider(func(string) []corev1.Secret { return []corev1.Secret{dockerConfigJSONSecret(`not json`)} })
	_, err := p.GetAuthKeychain("registry.example.com/app:1.0")
	require.Error(t, err)
}

// The secrets come from the informer cache: the provider must not modify them.
func TestGetAuthKeychainDoesNotModifyCachedSecrets(t *testing.T) {
	cached := dockerConfigJSONSecret(`{"auths":{"https://docker.io/v1/":{"username":"user","password":"pass"}}}`)
	original := string(cached.Data[corev1.DockerConfigJsonKey])
	p := NewProvider(func(string) []corev1.Secret { return []corev1.Secret{cached} })

	_, err := p.GetAuthKeychain("app:1.0")
	require.NoError(t, err)
	require.Equal(t, original, string(cached.Data[corev1.DockerConfigJsonKey]))
}
