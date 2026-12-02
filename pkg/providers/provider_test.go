package providers

import (
	"errors"
	"testing"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeProvider struct {
	name     string
	keychain authn.Keychain
	err      error
	images   []string
}

func (f *fakeProvider) GetName() string { return f.name }

func (f *fakeProvider) GetAuthKeychain(image string) (authn.Keychain, error) {
	f.images = append(f.images, image)

	return f.keychain, f.err
}

func TestProviderRegistry_GetAuthKeychain(t *testing.T) {
	const (
		ecrImage   = "123456789012.dkr.ecr.eu-central-1.amazonaws.com/team/app:v1"
		otherImage = "registry.example.com/team/app:v1"
	)

	amazonKeychain := authn.NewMultiKeychain()
	k8sKeychain := authn.NewMultiKeychain()

	t.Run("ECR image is authenticated by AWS", func(t *testing.T) {
		amazon := &fakeProvider{name: "amazon", keychain: amazonKeychain}
		k8s := &fakeProvider{name: "k8s", keychain: k8sKeychain}

		keychain, err := NewProviderChain(amazon, k8s).GetAuthKeychain(ecrImage)
		require.NoError(t, err)
		assert.Same(t, amazonKeychain, keychain)
		assert.Empty(t, k8s.images)
	})

	t.Run("ECR image falls back to imagePullSecrets when AWS fails", func(t *testing.T) {
		amazon := &fakeProvider{name: "amazon", err: errors.New("no credentials")}
		k8s := &fakeProvider{name: "k8s", keychain: k8sKeychain}

		keychain, err := NewProviderChain(amazon, k8s).GetAuthKeychain(ecrImage)
		require.NoError(t, err)
		assert.Same(t, k8sKeychain, keychain)
		assert.Equal(t, []string{ecrImage}, k8s.images)
	})

	t.Run("other image is authenticated by imagePullSecrets", func(t *testing.T) {
		amazon := &fakeProvider{name: "amazon", keychain: amazonKeychain}
		k8s := &fakeProvider{name: "k8s", keychain: k8sKeychain}

		keychain, err := NewProviderChain(amazon, k8s).GetAuthKeychain(otherImage)
		require.NoError(t, err)
		assert.Same(t, k8sKeychain, keychain)
		assert.Empty(t, amazon.images)
	})
}
