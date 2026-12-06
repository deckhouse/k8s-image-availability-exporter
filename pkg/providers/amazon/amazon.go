package amazon

import (
	"context"
	"encoding/base64"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/sirupsen/logrus"
)

// Based on the ECR provider of upstream PR deckhouse/k8s-image-availability-exporter#421.

const (
	requestTimeout     = 15 * time.Second
	tokenRefreshBuffer = time.Hour
)

var imageRegex = regexp.MustCompile(`^\d{12}\.dkr\.ecr\.([a-z0-9-]+)\.amazonaws\.com(?:\.cn)?/`)

// RegionFromImage returns the region of the ECR registry of the image, false for other images.
func RegionFromImage(image string) (string, bool) {
	match := imageRegex.FindStringSubmatch(image)
	if match == nil {
		return "", false
	}
	return match[1], true
}

type ecrClient interface {
	GetAuthorizationToken(ctx context.Context, params *ecr.GetAuthorizationTokenInput, optFns ...func(*ecr.Options)) (*ecr.GetAuthorizationTokenOutput, error)
}

// regionalAuth is the client and token of a region: ECR tokens are regional.
type regionalAuth struct {
	client ecrClient
	token  authn.AuthConfig
	expiry time.Time
}

type Provider struct {
	// mu guards the maps, a token request holds only the lock of its region
	mu    sync.Mutex
	locks map[string]*sync.Mutex
	// awsRegion overrides the region of the image
	awsRegion string
	// regions holds only the regions that issued a token
	regions   map[string]*regionalAuth
	newClient func(ctx context.Context, region string) (ecrClient, error)
	name      string
}

func NewProvider(awsRegion string) *Provider {
	return &Provider{
		awsRegion: awsRegion,
		regions:   make(map[string]*regionalAuth),
		locks:     make(map[string]*sync.Mutex),
		newClient: newECRClient,
		name:      "amazon",
	}
}

func newECRClient(ctx context.Context, region string) (ecrClient, error) {
	cfg, err := config.LoadDefaultConfig(ctx, config.WithRegion(region))
	if err != nil {
		return nil, fmt.Errorf("loading AWS config: %w", err)
	}
	return ecr.NewFromConfig(cfg), nil
}

func (p *Provider) regionFor(image string) (string, error) {
	if p.awsRegion != "" {
		return p.awsRegion, nil
	}
	region, ok := RegionFromImage(image)
	if !ok {
		return "", fmt.Errorf("cannot determine AWS region: %q is not an ECR image", image)
	}
	return region, nil
}

func (p *Provider) GetAuthKeychain(image string) (authn.Keychain, error) {
	region, err := p.regionFor(image)
	if err != nil {
		return nil, err
	}

	lock := p.regionLock(region)
	lock.Lock()
	defer lock.Unlock()

	p.mu.Lock()
	auth, known := p.regions[region]
	p.mu.Unlock()

	now := time.Now()
	if known && now.Before(auth.expiry.Add(-tokenRefreshBuffer)) {
		return keychainFor(auth.token), nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()

	if !known {
		client, err := p.newClient(ctx, region)
		if err != nil {
			return nil, fmt.Errorf("region %q: %w", region, err)
		}
		auth = &regionalAuth{client: client}
	}

	token, expiry, err := requestToken(ctx, auth.client)
	if err != nil {
		if known && now.Before(auth.expiry) {
			logrus.Warnf("refreshing ECR authorization token for region %q failed, using the current one: %v", region, err)
			return keychainFor(auth.token), nil
		}
		return nil, fmt.Errorf("getting ECR authorization token for region %q: %w", region, err)
	}

	auth.token, auth.expiry = token, expiry
	p.mu.Lock()
	p.regions[region] = auth
	p.mu.Unlock()

	return keychainFor(auth.token), nil
}

func (p *Provider) regionLock(region string) *sync.Mutex {
	p.mu.Lock()
	defer p.mu.Unlock()
	lock, ok := p.locks[region]
	if !ok {
		lock = &sync.Mutex{}
		p.locks[region] = lock
	}
	return lock
}

func requestToken(ctx context.Context, client ecrClient) (authn.AuthConfig, time.Time, error) {
	output, err := client.GetAuthorizationToken(ctx, &ecr.GetAuthorizationTokenInput{})
	if err != nil {
		return authn.AuthConfig{}, time.Time{}, err
	}
	if len(output.AuthorizationData) == 0 {
		return authn.AuthConfig{}, time.Time{}, fmt.Errorf("no authorization data received from ECR")
	}

	authData := output.AuthorizationData[0]
	if authData.AuthorizationToken == nil || *authData.AuthorizationToken == "" {
		return authn.AuthConfig{}, time.Time{}, fmt.Errorf("authorization token is missing or empty")
	}
	if authData.ExpiresAt == nil {
		return authn.AuthConfig{}, time.Time{}, fmt.Errorf("authorization token expiry is missing")
	}

	decodedToken, err := base64.StdEncoding.DecodeString(*authData.AuthorizationToken)
	if err != nil {
		return authn.AuthConfig{}, time.Time{}, err
	}
	credentials := strings.SplitN(string(decodedToken), ":", 2)
	if len(credentials) != 2 {
		return authn.AuthConfig{}, time.Time{}, fmt.Errorf("invalid authorization token format")
	}

	return authn.AuthConfig{Username: credentials[0], Password: credentials[1]}, *authData.ExpiresAt, nil
}

func keychainFor(token authn.AuthConfig) authn.Keychain {
	return &customKeychain{authenticator: authn.FromConfig(token)}
}

type customKeychain struct {
	authenticator authn.Authenticator
}

func (kc *customKeychain) Resolve(_ authn.Resource) (authn.Authenticator, error) {
	return kc.authenticator, nil
}

func (p *Provider) GetName() string {
	return p.name
}
