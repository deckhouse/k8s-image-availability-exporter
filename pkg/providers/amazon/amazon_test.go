// Tests from upstream PR deckhouse/k8s-image-availability-exporter#421.

package amazon

import (
	"context"
	"encoding/base64"
	"errors"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/ecr"
	"github.com/aws/aws-sdk-go-v2/service/ecr/types"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testImage = "123456789012.dkr.ecr.eu-central-1.amazonaws.com/team/app:v1"

func TestRegionFromImage(t *testing.T) {
	tests := []struct {
		image  string
		region string
		isECR  bool
	}{
		{image: testImage, region: "eu-central-1", isECR: true},
		{image: "123456789012.dkr.ecr.cn-north-1.amazonaws.com.cn/app:v1", region: "cn-north-1", isECR: true},
		{image: "123456789012.dkr.ecr.us-east-1.amazonaws.com/app@sha256:abc", region: "us-east-1", isECR: true},
		{image: "123456789012.dkr.ecr.us-east-1.amazonaws.com/app", region: "us-east-1", isECR: true},
		{image: "123456789012.dkr.ecr.us-east-1.amazonaws.com.evil.example.com/app:v1"},
		{image: "registry.example.com/team/app:v1"},
		{image: "public.ecr.aws/team/app:v1"},
		{image: "alpine:3.20"},
	}

	for _, tt := range tests {
		region, isECR := RegionFromImage(tt.image)
		assert.Equal(t, tt.region, region, tt.image)
		assert.Equal(t, tt.isECR, isECR, tt.image)
	}
}

func TestProviderRegionFor(t *testing.T) {
	region, err := NewProvider("").regionFor(testImage)
	require.NoError(t, err)
	assert.Equal(t, "eu-central-1", region, "without --aws-region the region of the image registry is used")

	region, err = NewProvider("us-west-2").regionFor(testImage)
	require.NoError(t, err)
	assert.Equal(t, "us-west-2", region, "--aws-region overrides the region of the image registry")

	_, err = NewProvider("").regionFor("registry.example.com/team/app:v1")
	assert.Error(t, err)
}

type fakeECR struct {
	calls  int
	output *ecr.GetAuthorizationTokenOutput
	err    error
}

func (f *fakeECR) GetAuthorizationToken(context.Context, *ecr.GetAuthorizationTokenInput, ...func(*ecr.Options)) (*ecr.GetAuthorizationTokenOutput, error) {
	f.calls++

	return f.output, f.err
}

func tokenOutput(password string, expiry *time.Time) *ecr.GetAuthorizationTokenOutput {
	token := base64.StdEncoding.EncodeToString([]byte("AWS:" + password))

	return &ecr.GetAuthorizationTokenOutput{
		AuthorizationData: []types.AuthorizationData{{AuthorizationToken: &token, ExpiresAt: expiry}},
	}
}

// newTestProvider returns a provider that hands out the given fake clients by region
// and records the regions clients were requested for.
func newTestProvider(clients map[string]*fakeECR) (*Provider, *[]string) {
	var requested []string

	p := NewProvider("")
	p.newClient = func(_ context.Context, region string) (ecrClient, error) {
		requested = append(requested, region)

		client, ok := clients[region]
		if !ok {
			return nil, errors.New("no client")
		}

		return client, nil
	}

	return p, &requested
}

func password(t *testing.T, kc authn.Keychain) string {
	t.Helper()

	authenticator, err := kc.Resolve(nil)
	require.NoError(t, err)

	cfg, err := authenticator.Authorization()
	require.NoError(t, err)

	return cfg.Password
}

func TestGetAuthKeychain_TokenIsCachedPerRegion(t *testing.T) {
	expiry := time.Now().Add(12 * time.Hour)
	eu := &fakeECR{output: tokenOutput("eu-token", &expiry)}
	us := &fakeECR{output: tokenOutput("us-token", &expiry)}
	p, requested := newTestProvider(map[string]*fakeECR{"eu-central-1": eu, "us-east-1": us})

	for i := 0; i < 2; i++ {
		kc, err := p.GetAuthKeychain(testImage)
		require.NoError(t, err)
		assert.Equal(t, "eu-token", password(t, kc))

		kc, err = p.GetAuthKeychain("123456789012.dkr.ecr.us-east-1.amazonaws.com/app:v1")
		require.NoError(t, err)
		assert.Equal(t, "us-token", password(t, kc))
	}

	assert.Equal(t, 1, eu.calls)
	assert.Equal(t, 1, us.calls)
	assert.Equal(t, []string{"eu-central-1", "us-east-1"}, *requested)
}

func TestGetAuthKeychain_FailedRegionIsNotKept(t *testing.T) {
	failing := &fakeECR{err: errors.New("no credentials")}
	p, _ := newTestProvider(map[string]*fakeECR{"eu-central-1": failing})

	_, err := p.GetAuthKeychain(testImage)
	require.Error(t, err)

	_, err = p.GetAuthKeychain("123456789012.dkr.ecr.made-up-1.amazonaws.com/app:v1")
	require.Error(t, err)

	assert.Empty(t, p.regions)
}

func TestGetAuthKeychain_MissingExpiry(t *testing.T) {
	p, _ := newTestProvider(map[string]*fakeECR{"eu-central-1": {output: tokenOutput("token", nil)}})

	_, err := p.GetAuthKeychain(testImage)
	assert.Error(t, err)
}

func TestGetAuthKeychain_RefreshFailure(t *testing.T) {
	// The token is within the refresh buffer but still valid.
	expiry := time.Now().Add(tokenRefreshBuffer / 2)
	client := &fakeECR{output: tokenOutput("token", &expiry)}
	p, _ := newTestProvider(map[string]*fakeECR{"eu-central-1": client})

	_, err := p.GetAuthKeychain(testImage)
	require.NoError(t, err)

	client.err = errors.New("ECR is unavailable")

	kc, err := p.GetAuthKeychain(testImage)
	require.NoError(t, err, "a still valid token is used when its refresh fails")
	assert.Equal(t, "token", password(t, kc))
	assert.Equal(t, 2, client.calls)

	p.regions["eu-central-1"].expiry = time.Now().Add(-time.Minute)

	_, err = p.GetAuthKeychain(testImage)
	assert.Error(t, err, "an expired token is not used")
}

// blockingECR answers only when released, to keep a token request in flight.
type blockingECR struct {
	started chan struct{}
	release chan struct{}
	output  *ecr.GetAuthorizationTokenOutput
}

func (b *blockingECR) GetAuthorizationToken(context.Context, *ecr.GetAuthorizationTokenInput, ...func(*ecr.Options)) (*ecr.GetAuthorizationTokenOutput, error) {
	close(b.started)
	<-b.release
	return b.output, nil
}

// A slow token request of one region does not block the other regions.
func TestGetAuthKeychain_RegionsDoNotBlockEachOther(t *testing.T) {
	expiry := time.Now().Add(12 * time.Hour)
	slow := &blockingECR{started: make(chan struct{}), release: make(chan struct{}), output: tokenOutput("eu-token", &expiry)}
	fast := &fakeECR{output: tokenOutput("us-token", &expiry)}

	p := NewProvider("")
	p.newClient = func(_ context.Context, region string) (ecrClient, error) {
		if region == "eu-central-1" {
			return slow, nil
		}
		return fast, nil
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = p.GetAuthKeychain(testImage)
	}()

	<-slow.started // the eu-central-1 request is in flight

	other := make(chan authn.Keychain)
	go func() {
		kc, _ := p.GetAuthKeychain("123456789012.dkr.ecr.us-east-1.amazonaws.com/app:v1")
		other <- kc
	}()

	select {
	case kc := <-other:
		assert.Equal(t, "us-token", password(t, kc))
	case <-time.After(5 * time.Second):
		t.Error("the us-east-1 request waits for the eu-central-1 one")
	}

	close(slow.release)
	<-done
}
