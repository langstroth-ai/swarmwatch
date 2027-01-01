package auth

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/go-jose/go-jose/v4"
)

// jwksRefreshEvery is the least time between two JWKS fetches. go-oidc's
// RemoteKeySet refetches on every signature it cannot verify, so anyone
// presenting forged bearer JWTs (unknown kid, wrong key) would make the
// server fetch the issuer's JWKS once per request. A key the issuer rotated
// in is picked up within this interval.
const jwksRefreshEvery = 30 * time.Second

// jwksCache is an oidc.KeySet over the issuer's jwks_uri whose refreshes
// are rate limited.
type jwksCache struct {
	url    string
	client *http.Client
	now    func() time.Time

	mu          sync.Mutex
	keys        *oidc.StaticKeySet
	lastAttempt time.Time
}

func (k *jwksCache) current() *oidc.StaticKeySet {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.keys
}

// mayRefresh claims the next refresh slot, if one is free.
func (k *jwksCache) mayRefresh() bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	now := k.now()
	if !k.lastAttempt.IsZero() && now.Sub(k.lastAttempt) < jwksRefreshEvery {
		return false
	}
	k.lastAttempt = now
	return true
}

// VerifySignature implements oidc.KeySet.
func (k *jwksCache) VerifySignature(ctx context.Context, jwt string) ([]byte, error) {
	if ks := k.current(); ks != nil {
		if payload, err := ks.VerifySignature(ctx, jwt); err == nil {
			return payload, nil
		}
	}
	if !k.mayRefresh() {
		return nil, errors.New("oidc: signature not verified by the cached JWKS")
	}
	if err := k.refresh(ctx); err != nil {
		return nil, err
	}
	return k.current().VerifySignature(ctx, jwt)
}

// refresh fetches the JWKS. Keys go-jose cannot parse (other key types or
// uses) are skipped rather than failing the whole set.
func (k *jwksCache) refresh(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, k.url, nil)
	if err != nil {
		return err
	}
	resp, err := k.client.Do(req)
	if err != nil {
		return fmt.Errorf("oidc: fetch JWKS: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("oidc: fetch JWKS: %s", resp.Status)
	}
	var raw struct {
		Keys []json.RawMessage `json:"keys"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&raw); err != nil {
		return fmt.Errorf("oidc: decode JWKS: %w", err)
	}
	var pub []crypto.PublicKey
	for _, r := range raw.Keys {
		var key jose.JSONWebKey
		if err := key.UnmarshalJSON(r); err != nil || !key.Valid() || !key.IsPublic() || (key.Use != "" && key.Use != "sig") {
			continue
		}
		switch key.Key.(type) {
		case *rsa.PublicKey, *ecdsa.PublicKey, ed25519.PublicKey:
			pub = append(pub, key.Key)
		}
	}
	if len(pub) == 0 {
		return errors.New("oidc: the JWKS holds no usable signing keys")
	}
	k.mu.Lock()
	k.keys = &oidc.StaticKeySet{PublicKeys: pub}
	k.mu.Unlock()
	return nil
}
