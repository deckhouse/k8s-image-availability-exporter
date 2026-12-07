package registry

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"
)

// Based on upstream PR deckhouse/k8s-image-availability-exporter#421.

// pullerKey is a repository with particular credentials: changed credentials make a new key.
type pullerKey struct {
	repository  string
	credentials [sha256.Size]byte
}

type pullerEntry struct {
	puller *remote.Puller
	used   bool
}

// pullerCache keeps authenticated pullers between checks: a check is one HEAD request
// instead of the whole handshake (ping, token, HEAD).
type pullerCache struct {
	mu      sync.Mutex
	entries map[pullerKey]*pullerEntry
}

// head checks the manifest with a HEAD request. Any failure of a reused puller is retried with a new one:
// go-containerregistry refreshes a token only on 401, while some registries (ECR Public)
// answer an expired token with 400.
func (c *pullerCache) head(ctx context.Context, ref name.Reference, kc authn.Keychain, registryTransport http.RoundTripper) error {
	auth, err := authn.Resolve(ctx, kc, ref.Context())
	if err != nil {
		return fmt.Errorf("resolving credentials: %w", err)
	}

	key, err := newPullerKey(ctx, ref.Context(), auth)
	if err != nil {
		return err
	}

	puller, reused, err := c.get(key, auth, registryTransport)
	if err != nil {
		return err
	}

	_, err = puller.Head(ctx, ref)

	if reused && err != nil && !IsAbsent(err) && !IsOldRegistry(err) {
		if puller, err = c.add(key, auth, registryTransport); err != nil {
			return err
		}
		_, err = puller.Head(ctx, ref)
	}

	// The next check after a failure authenticates from scratch.
	if err != nil && !IsAbsent(err) && !IsOldRegistry(err) {
		c.mu.Lock()
		delete(c.entries, key)
		c.mu.Unlock()
	}

	return err
}

func newPullerKey(ctx context.Context, repo name.Repository, auth authn.Authenticator) (pullerKey, error) {
	authConfig, err := authn.Authorization(ctx, auth)
	if err != nil {
		return pullerKey{}, fmt.Errorf("getting credentials: %w", err)
	}

	credentials, err := json.Marshal(authConfig)
	if err != nil {
		return pullerKey{}, fmt.Errorf("encoding credentials: %w", err)
	}

	return pullerKey{repository: repo.Name(), credentials: sha256.Sum256(credentials)}, nil
}

func (c *pullerCache) get(key pullerKey, auth authn.Authenticator, registryTransport http.RoundTripper) (puller *remote.Puller, reused bool, err error) {
	c.mu.Lock()
	entry, ok := c.entries[key]
	if ok {
		entry.used = true
		c.mu.Unlock()
		return entry.puller, true, nil
	}
	c.mu.Unlock()

	puller, err = c.add(key, auth, registryTransport)
	return puller, false, err
}

func (c *pullerCache) add(key pullerKey, auth authn.Authenticator, registryTransport http.RoundTripper) (*remote.Puller, error) {
	puller, err := remote.NewPuller(remote.WithAuth(auth), remote.WithTransport(registryTransport))
	if err != nil {
		return nil, err
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[pullerKey]*pullerEntry)
	}
	c.entries[key] = &pullerEntry{puller: puller, used: true}

	return puller, nil
}

// dropUnused removes the pullers that have not been used since the previous call.
func (c *pullerCache) dropUnused() {
	c.mu.Lock()
	defer c.mu.Unlock()

	for key, entry := range c.entries {
		if !entry.used {
			delete(c.entries, key)
			continue
		}
		entry.used = false
	}
}
