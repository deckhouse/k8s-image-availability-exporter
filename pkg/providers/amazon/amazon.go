package amazon

import (
	"context"
	"encoding/base64"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/sirupsen/logrus"
)

const (
	// requestTimeout bounds a single keychain request: image checks are sequential,
	// so a hanging AWS call would stall the checks of all images.
	requestTimeout = 15 * time.Second
	// tokenRefreshBuffer is how long before its expiry the authorization token is refreshed.
	tokenRefreshBuffer = time.Hour
)

// imageRegex matches images hosted in a private ECR registry and captures the registry region.
var imageRegex = regexp.MustCompile(`^\d{12}\.dkr\.ecr\.([a-z0-9-]+)\.amazonaws\.com(?:\.cn)?/`)

// RegionFromImage returns the AWS region of the ECR registry hosting the image.
// The second result is false if the image is not hosted in ECR.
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

// regionalAuth holds the ECR client of a single region and the authorization token it issued:
// AWS requires the token to be requested in the region of the registry it is used for.
type regionalAuth struct {
	client ecrClient
	token  authn.AuthConfig
	expiry time.Time
}

type Provider struct {
	// awsRegion overrides the region taken from the image registry host.
	awsRegion string
	// regions only holds regions that have issued a token: the region comes from the image address,
	// so keeping an entry for every address seen would let the map grow without bound.
	regions   map[string]*regionalAuth
	newClient func(ctx context.Context, region string) (ecrClient, error)
	name      string
}

func NewProvider(awsRegion string) *Provider {
	return &Provider{
		awsRegion: awsRegion,
		regions:   make(map[string]*regionalAuth),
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

	now := time.Now()

	auth, known := p.regions[region]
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
	p.regions[region] = auth

	return keychainFor(auth.token), nil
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

type customKeychain struct {
	authenticator authn.Authenticator
}

func keychainFor(token authn.AuthConfig) authn.Keychain {
	return &customKeychain{authenticator: authn.FromConfig(token)}
}

func (kc *customKeychain) Resolve(_ authn.Resource) (authn.Authenticator, error) {
	return kc.authenticator, nil
}

func (p Provider) GetName() string {
	return p.name
}
