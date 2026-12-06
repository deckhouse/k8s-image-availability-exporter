package providers

import (
	"sync"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/sirupsen/logrus"
	corev1 "k8s.io/api/core/v1"

	"github.com/flant/k8s-image-availability-exporter/pkg/providers/amazon"
)

type Provider interface {
	GetName() string
	GetAuthKeychain(image string) (authn.Keychain, error)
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

// fallbackWarnings limits the ECR fallback warning to one per region per hour.
var fallbackWarnings sync.Map

const fallbackWarningPeriod = time.Hour

func warnECRFallback(image, region string, err error) {
	now := time.Now()
	if last, ok := fallbackWarnings.Load(region); ok && now.Sub(last.(time.Time)) < fallbackWarningPeriod {
		logrus.WithField("image_name", image).Debugf("ECR authentication failed, falling back to imagePullSecrets: %v", err)
		return
	}
	fallbackWarnings.Store(region, now)
	logrus.WithField("image_name", image).Warnf("ECR authentication failed for region %q, falling back to imagePullSecrets "+
		"(reported once per hour per region): %v", region, err)
}

// GetAuthKeychain uses ECR authentication for ECR images and imagePullSecrets otherwise or when it fails.
func (p ProviderRegistry) GetAuthKeychain(image string) (authn.Keychain, error) {
	if region, isECR := amazon.RegionFromImage(image); isECR && p["amazon"] != nil {
		keychain, err := p["amazon"].GetAuthKeychain(image)
		if err == nil {
			return keychain, nil
		}
		warnECRFallback(image, region, err)
	}

	return p["k8s"].GetAuthKeychain(image)
}
