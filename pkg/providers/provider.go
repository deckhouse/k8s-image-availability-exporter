package providers

import (
	corev1 "k8s.io/api/core/v1"

	"github.com/flant/k8s-image-availability-exporter/pkg/providers/amazon"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/sirupsen/logrus"
)

type Provider interface {
	GetName() string
	GetAuthKeychain(registry string) (authn.Keychain, error)
}

type ProviderRegistry map[string]Provider

func NewProviderChain(providers ...Provider) ProviderRegistry {
	p := make(ProviderRegistry)

	for _, provider := range providers {
		p[provider.GetName()] = provider
	}

	return p
}

type ImagePullSecretsFunc func(image string) []corev1.Secret

func (p ProviderRegistry) GetAuthKeychain(image string) (authn.Keychain, error) {
	if _, isECR := amazon.RegionFromImage(image); isECR {
		keychain, err := p["amazon"].GetAuthKeychain(image)
		if err == nil {
			return keychain, nil
		}

		// The ECR registry may still be accessible with imagePullSecrets.
		logrus.WithField("image_name", image).Warnf("ECR authentication failed, falling back to imagePullSecrets: %v", err)
	}

	return p["k8s"].GetAuthKeychain(image)
}
