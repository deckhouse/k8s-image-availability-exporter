package providers

import (
	"errors"
	"github.com/sirupsen/logrus"
	logrustest "github.com/sirupsen/logrus/hooks/test"
	"testing"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/stretchr/testify/require"
)

type fakeProvider struct {
	name string
	got  *string
	err  error
}

func (p fakeProvider) GetName() string { return p.name }

func (p fakeProvider) GetAuthKeychain(_ string) (authn.Keychain, error) {
	*p.got = p.name
	if p.err != nil {
		return nil, p.err
	}
	return authn.DefaultKeychain, nil
}

func TestGetAuthKeychainRouting(t *testing.T) {
	tests := []struct {
		image string
		want  string
	}{
		{image: "123456789012.dkr.ecr.eu-central-1.amazonaws.com/app:1.0", want: "amazon"},
		{image: "123456789012.dkr.ecr.cn-north-1.amazonaws.com.cn/app:1.0", want: "amazon"},
		{image: "123456789012.dkr.ecr.eu-central-1.amazonaws.com/app@sha256:abc", want: "amazon"},
		{image: "registry.example.com/app:1.0", want: "k8s"},
		{image: "nginx:1.27", want: "k8s"},
	}

	for _, tt := range tests {
		t.Run(tt.image, func(t *testing.T) {
			var got string
			registry := NewProviderChain(fakeProvider{name: "amazon", got: &got}, fakeProvider{name: "k8s", got: &got})
			_, err := registry.GetAuthKeychain(tt.image)
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}
}

func TestGetAuthKeychainWithoutAmazonProvider(t *testing.T) {
	var got string
	registry := NewProviderChain(fakeProvider{name: "k8s", got: &got})
	_, err := registry.GetAuthKeychain("123456789012.dkr.ecr.eu-central-1.amazonaws.com/app:1.0")
	require.NoError(t, err)
	require.Equal(t, "k8s", got)
}

func TestGetAuthKeychainFallsBackWhenECRFails(t *testing.T) {
	var got string
	registry := NewProviderChain(
		fakeProvider{name: "amazon", got: &got, err: errors.New("no AWS credentials")},
		fakeProvider{name: "k8s", got: &got},
	)
	kc, err := registry.GetAuthKeychain("123456789012.dkr.ecr.eu-central-1.amazonaws.com/app:1.0")
	require.NoError(t, err)
	require.NotNil(t, kc)
	require.Equal(t, "k8s", got, "imagePullSecrets are used when ECR authentication fails")
}

func TestECRFallbackWarningOncePerRegion(t *testing.T) {
	fallbackWarnings.Clear()
	t.Cleanup(fallbackWarnings.Clear)
	hook := logrustest.NewGlobal()
	var got string
	registry := NewProviderChain(
		fakeProvider{name: "amazon", got: &got, err: errors.New("no AWS credentials")},
		fakeProvider{name: "k8s", got: &got},
	)

	for range 3 {
		_, _ = registry.GetAuthKeychain("123456789012.dkr.ecr.ap-south-2.amazonaws.com/app:1.0")
	}
	_, _ = registry.GetAuthKeychain("123456789012.dkr.ecr.ap-east-2.amazonaws.com/app:1.0")

	warnings := 0
	for _, e := range hook.AllEntries() {
		if e.Level == logrus.WarnLevel {
			warnings++
		}
	}
	require.Equal(t, 2, warnings, "one warning per region")
}
