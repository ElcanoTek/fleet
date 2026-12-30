// Copyright (c) 2026 ElcanoTek
// SPDX-License-Identifier: MIT

package teamsapp

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ElcanoTek/fleet/internal/safe"
)

// Teams signs every request to the bot with a bearer token of its own
// (Microsoft's "Authenticate requests from the Bot Connector service to your
// bot"). This file checks one: all the requirements on that page, plus that the
// key is one Microsoft endorses for Teams.

const (
	tokenIssuer = "https://api.botframework.com" //nolint:gosec // G101: a public issuer name, not a credential.
	// endorsement is what a key must carry to speak for Teams; the activity's
	// channelId must be the same.
	endorsement = "msteams"
	maxToken    = 8 << 10
	// clockSkew is what the page calls the industry standard.
	clockSkew = 5 * time.Minute

	// The published key list (several hundred kilobytes) is read again after
	// keysRefresh, and not used past keysMaxAge, the longest Microsoft allows a
	// copy to be kept.
	keysRefresh = 12 * time.Hour
	keysMaxAge  = 24 * time.Hour
	// keysMinRetry bounds how often the list is read whatever arrives, so
	// tokens naming made-up keys cannot make fleet fetch it in a loop.
	keysMinRetry = time.Minute
	maxKeys      = 8 << 20
	minKeyBits   = 2048
)

// verify checks an Authorization header and returns the service address the
// token was issued for, or one word on what is wrong with it. It reads the
// cheap claims first and looks for a key only for a token that could be good.
func (a *App) verify(ctx context.Context, header http.Header) (serviceURL, wrong string) {
	values := header.Values("Authorization")
	if len(values) != 1 || len(values[0]) > maxToken {
		return "", "no_token"
	}
	scheme, token, _ := strings.Cut(values[0], " ")
	parts := strings.Split(token, ".")
	if !strings.EqualFold(scheme, "Bearer") || len(parts) != 3 {
		return "", "no_token"
	}
	var head struct {
		Alg  string          `json:"alg"`
		Kid  string          `json:"kid"`
		Crit json.RawMessage `json:"crit"`
	}
	// The page writes "serviceUrl" and the tokens "serviceurl"; the decoder
	// does not mind.
	var claims struct {
		Issuer     string   `json:"iss"`
		Audience   string   `json:"aud"`
		Expires    *float64 `json:"exp"`
		NotBefore  *float64 `json:"nbf"`
		ServiceURL string   `json:"serviceurl"`
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || !decodePart(parts[0], &head) || !decodePart(parts[1], &claims) {
		return "", "unreadable_token"
	}
	now, skew := float64(a.now().Unix()), clockSkew.Seconds()
	switch {
	case head.Alg != "RS256" || head.Kid == "" || head.Crit != nil:
		return "", "token_type"
	case claims.Issuer != tokenIssuer:
		return "", "issuer"
	case !strings.EqualFold(claims.Audience, a.appID):
		return "", "audience"
	case claims.Expires == nil || now >= *claims.Expires+skew:
		return "", "expired"
	case claims.NotBefore != nil && now < *claims.NotBefore-skew:
		return "", "not_yet_valid"
	case claims.ServiceURL == "":
		return "", "no_service_address"
	}
	key, listed := a.keys.find(ctx, head.Kid)
	switch {
	case !listed:
		return "", "no_signing_keys"
	case key == nil:
		return "", "unknown_key"
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if rsa.VerifyPKCS1v15(key, crypto.SHA256, sum[:], sig) != nil {
		return "", "signature"
	}
	return claims.ServiceURL, ""
}

func decodePart(part string, into any) bool {
	raw, err := base64.RawURLEncoding.DecodeString(part)
	return err == nil && json.Unmarshal(raw, into) == nil
}

// keyring holds the keys Microsoft endorses for Teams, by key id.
type keyring struct {
	metadataURL string
	client      *http.Client
	now         func() time.Time

	mu      sync.Mutex
	keys    map[string]*rsa.PublicKey
	fetched time.Time
	tried   time.Time
	// loading is closed when the reading that is under way ends.
	loading chan struct{}
}

// find returns the key named kid, reading the list again when it does not have
// it or is due. listed is false when there is no usable list at all.
func (k *keyring) find(ctx context.Context, kid string) (key *rsa.PublicKey, listed bool) {
	k.refresh(ctx, kid)
	k.mu.Lock()
	defer k.mu.Unlock()
	if !k.usable() {
		return nil, false
	}
	return k.keys[kid], true
}

// ready reports whether there is a usable list, reading it when it is due.
func (k *keyring) ready(ctx context.Context) bool {
	k.refresh(ctx, "")
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.usable()
}

func (k *keyring) usable() bool { return k.keys != nil && k.now().Sub(k.fetched) < keysMaxAge }

// refresh has the list read if it is due or lacks kid, and waits for that only
// when the caller needs it. The reading is nobody's own: tries are rationed, so
// one caller giving up must not cost the others theirs. The client's timeout
// bounds it.
func (k *keyring) refresh(ctx context.Context, kid string) {
	k.mu.Lock()
	have := k.usable() && (kid == "" || k.keys[kid] != nil)
	due := !have || k.now().Sub(k.fetched) >= keysRefresh
	if due && k.loading == nil && (k.tried.IsZero() || k.now().Sub(k.tried) >= keysMinRetry) {
		done := make(chan struct{})
		k.tried, k.loading = k.now(), done
		from := context.WithoutCancel(ctx)
		safe.Go("teamsapp.signing_keys", func() {
			var keys map[string]*rsa.PublicKey
			defer func() {
				k.mu.Lock()
				defer k.mu.Unlock()
				if keys != nil { // a failed read keeps what there was
					k.keys, k.fetched = keys, k.now()
				}
				k.loading = nil
				close(done)
			}()
			keys = k.fetch(from)
		})
	}
	loading := k.loading
	k.mu.Unlock()
	if have || loading == nil {
		return
	}
	select {
	case <-loading:
	case <-ctx.Done():
	}
}

// fetch reads the metadata document and the key list it names, which must be
// on the same host.
func (k *keyring) fetch(ctx context.Context) map[string]*rsa.PublicKey {
	var meta struct {
		Issuer string   `json:"issuer"`
		Keys   string   `json:"jwks_uri"`
		Algs   []string `json:"id_token_signing_alg_values_supported"`
	}
	if !k.get(ctx, k.metadataURL, &meta) || meta.Issuer != tokenIssuer || !slices.Contains(meta.Algs, "RS256") {
		return nil
	}
	from, err1 := url.Parse(k.metadataURL)
	to, err2 := url.Parse(meta.Keys)
	if err1 != nil || err2 != nil || to.Scheme != from.Scheme || to.Host != from.Host || to.User != nil {
		return nil
	}
	var list struct {
		Keys []struct {
			Kty          string   `json:"kty"`
			Use          string   `json:"use"`
			Kid          string   `json:"kid"`
			N            string   `json:"n"`
			E            string   `json:"e"`
			Endorsements []string `json:"endorsements"`
		} `json:"keys"`
	}
	if !k.get(ctx, meta.Keys, &list) {
		return nil
	}
	keys := map[string]*rsa.PublicKey{}
	for _, j := range list.Keys {
		if j.Kty != "RSA" || (j.Use != "" && j.Use != "sig") || j.Kid == "" || !slices.Contains(j.Endorsements, endorsement) {
			continue
		}
		n, err1 := base64.RawURLEncoding.DecodeString(strings.TrimRight(j.N, "="))
		e, err2 := base64.RawURLEncoding.DecodeString(strings.TrimRight(j.E, "="))
		if err1 != nil || err2 != nil || len(e) > 4 {
			continue
		}
		key := &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
		if key.N.BitLen() < minKeyBits || key.E < 3 {
			continue
		}
		keys[j.Kid] = key
	}
	if len(keys) == 0 {
		return nil
	}
	return keys
}

func (k *keyring) get(ctx context.Context, from string, into any) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, from, nil)
	if err != nil {
		return false
	}
	req.Header.Set("Accept", "application/json")
	resp, err := k.client.Do(req)
	if err != nil {
		return false
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxKeys+1))
	return err == nil && len(raw) <= maxKeys && json.Unmarshal(raw, into) == nil
}
