package registry

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"
)

// pullerKey identifies a repository accessed with particular credentials.
// Changed credentials (new imagePullSecrets, a rotated ECR token) make a new key.
type pullerKey struct {
	repository  string
	credentials [sha256.Size]byte
}

type pullerEntry struct {
	puller *remote.Puller
	used   bool
}

// pullerCache keeps the pullers between image checks. A puller authenticates in its repository once
// and refreshes the token when the registry rejects it, so a check takes a single request
// instead of repeating the whole handshake.
//
// It is not safe for concurrent use: images are checked one by one.
type pullerCache struct {
	entries map[pullerKey]*pullerEntry
}

// head checks the manifest of the image with a HEAD request.
//
// An authentication or authorization failure of a puller that has been used before may only mean
// that the registry does not accept its token anymore, so the check is repeated from scratch.
func (c *pullerCache) head(
	ctx context.Context,
	ref name.Reference,
	kc authn.Keychain,
	registryTransport http.RoundTripper,
) error {
	auth, err := authn.Resolve(ctx, kc, ref.Context())
	if err != nil {
		return fmt.Errorf("resolving credentials: %w", err)
	}

	key, err := newPullerKey(ctx, ref.Context(), auth)
	if err != nil {
		return err
	}

	entry, reused := c.entries[key]
	if !reused {
		if entry, err = c.add(key, auth, registryTransport); err != nil {
			return err
		}
	}
	entry.used = true

	_, err = entry.puller.Head(ctx, ref)

	if reused && (IsAuthnFail(err) || IsAuthzFail(err)) {
		if entry, err = c.add(key, auth, registryTransport); err != nil {
			return err
		}

		_, err = entry.puller.Head(ctx, ref)
	}

	// After a failure the next check authenticates from scratch,
	// in case the registry has changed the way it authenticates.
	if err != nil && !IsAbsent(err) && !IsOldRegistry(err) {
		delete(c.entries, key)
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

// add replaces the puller of the key with a new one, which has not authenticated yet.
func (c *pullerCache) add(key pullerKey, auth authn.Authenticator, registryTransport http.RoundTripper) (*pullerEntry, error) {
	puller, err := remote.NewPuller(remote.WithAuth(auth), remote.WithTransport(registryTransport))
	if err != nil {
		return nil, err
	}

	if c.entries == nil {
		c.entries = make(map[pullerKey]*pullerEntry)
	}

	entry := &pullerEntry{puller: puller, used: true}
	c.entries[key] = entry

	return entry, nil
}

// dropUnused removes the pullers that have not been used since the previous call.
func (c *pullerCache) dropUnused() {
	for key, entry := range c.entries {
		if !entry.used {
			delete(c.entries, key)

			continue
		}

		entry.used = false
	}
}
