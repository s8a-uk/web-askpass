// Package access verifies the Cloudflare Access JWT attached to each request.
package access

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/s8a-uk/web-askpass/internal/msg"
)

const (
	header        = "Cf-Access-Jwt-Assertion"
	leeway        = 60 * time.Second
	refetchPeriod = time.Minute
	retryAfter    = 5 * time.Second // after a failed fetch
	fetchTimeout  = 10 * time.Second
	maxCertsBody  = 1 << 20
)

// certsURLEnv names the variable that replaces the certs URL. It is set only in test builds,
// so a release binary always trusts the team's own keys.
var certsURLEnv string

// client does not follow redirects: the keys must come from the certs URL itself.
var client = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// Verifier checks Access JWTs against the team's public keys.
type Verifier struct {
	certsURL, issuer, aud string
	emails                []string

	mu      sync.Mutex
	keys    map[string]*rsa.PublicKey
	fetched time.Time // last fetch attempt; limits refetches for unknown key ids
}

// New makes a Verifier. It does not fetch keys; call Fetch first.
func New(teamDomain, aud string, emails []string) *Verifier {
	certs := "https://" + teamDomain + "/cdn-cgi/access/certs"
	if certsURLEnv != "" && os.Getenv(certsURLEnv) != "" {
		certs = os.Getenv(certsURLEnv)
	}
	lower := make([]string, len(emails))
	for i, e := range emails {
		lower[i] = strings.ToLower(e)
	}
	return &Verifier{certsURL: certs, issuer: "https://" + teamDomain, aud: aud, emails: lower}
}

// Fetch gets the public keys and replaces the key table.
func (v *Verifier) Fetch(ctx context.Context) error {
	v.mu.Lock()
	v.fetched = time.Now()
	v.mu.Unlock()
	keys, err := v.fetch(ctx)
	if err != nil {
		return err
	}
	v.mu.Lock()
	v.keys = keys
	v.mu.Unlock()
	return nil
}

// fetch downloads the keys. It holds no lock, so requests with known keys are not held up.
func (v *Verifier) fetch(ctx context.Context) (map[string]*rsa.PublicKey, error) {
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, v.certsURL, nil)
	if err != nil {
		return nil, errors.New(msg.T("access.fetch", err))
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, errors.New(msg.T("access.fetch", err))
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, errors.New(msg.T("access.fetch_status", res.StatusCode))
	}
	var body struct {
		Keys []struct{ Kty, Kid, N, E string }
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, maxCertsBody)).Decode(&body); err != nil {
		return nil, errors.New(msg.T("access.fetch", err))
	}
	keys := map[string]*rsa.PublicKey{}
	for _, k := range body.Keys {
		n, err1 := base64.RawURLEncoding.DecodeString(k.N)
		e, err2 := base64.RawURLEncoding.DecodeString(k.E)
		if k.Kty != "RSA" || k.Kid == "" || err1 != nil || err2 != nil || len(n) == 0 || len(e) == 0 || len(e) > 4 {
			continue
		}
		eVal := new(big.Int).SetBytes(e).Int64()
		if eVal < 3 || eVal > 1<<31-1 {
			continue
		}
		keys[k.Kid] = &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(eVal)}
	}
	if len(keys) == 0 {
		return nil, errors.New(msg.T("access.fetch_no_keys"))
	}
	return keys, nil
}

// key returns the key for kid, refetching at most once a minute when kid is unknown.
// The fetch runs without the lock; only one request starts it, the others see the key as unknown.
func (v *Verifier) key(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	v.mu.Lock()
	if k := v.keys[kid]; k != nil {
		v.mu.Unlock()
		return k, nil
	}
	if time.Since(v.fetched) < refetchPeriod {
		v.mu.Unlock()
		return nil, errors.New(msg.T("access.unknown_kid", kid))
	}
	v.fetched = time.Now()
	v.mu.Unlock()

	keys, err := v.fetch(ctx)
	v.mu.Lock()
	defer v.mu.Unlock()
	if err != nil {
		v.fetched = time.Now().Add(retryAfter - refetchPeriod) // a failure may be brief: try again sooner
		return nil, errors.New(msg.T("access.refetch", err))
	}
	v.keys = keys
	if k := keys[kid]; k != nil {
		return k, nil
	}
	return nil, errors.New(msg.T("access.unknown_kid", kid))
}

// Verify checks the request's Access JWT. The error says why (for --verbose logs only).
func (v *Verifier) Verify(r *http.Request) error {
	tok := r.Header.Get(header)
	if tok == "" {
		return errors.New(msg.T("access.no_header"))
	}
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return errors.New(msg.T("access.malformed"))
	}
	var hdr struct{ Alg, Kid string }
	if decodePart(parts[0], &hdr) != nil {
		return errors.New(msg.T("access.malformed"))
	}
	if hdr.Alg != "RS256" {
		return errors.New(msg.T("access.alg", hdr.Alg))
	}
	if hdr.Kid == "" { // would only trigger refetches
		return errors.New(msg.T("access.malformed"))
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return errors.New(msg.T("access.malformed"))
	}
	key, err := v.key(context.WithoutCancel(r.Context()), hdr.Kid) // a client hanging up must not abort the once-a-minute refetch
	if err != nil {
		return err
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if rsa.VerifyPKCS1v15(key, crypto.SHA256, sum[:], sig) != nil {
		return errors.New(msg.T("access.signature"))
	}

	var c struct {
		Aud      json.RawMessage
		Iss      string
		Exp, Nbf json.Number
		Email    string
	}
	if decodePart(parts[1], &c) != nil {
		return errors.New(msg.T("access.malformed"))
	}
	if !audContains(c.Aud, v.aud) {
		return errors.New(msg.T("access.aud"))
	}
	if c.Iss != v.issuer {
		return errors.New(msg.T("access.iss"))
	}
	exp, err1 := c.Exp.Int64()
	nbf, err2 := c.Nbf.Int64()
	if c.Nbf == "" {
		nbf, err2 = 0, nil
	}
	if err1 != nil || err2 != nil { // whole seconds; no float conversion that differs between platforms
		return errors.New(msg.T("access.malformed"))
	}
	now := time.Now()
	if !now.Add(-leeway).Before(time.Unix(exp, 0)) {
		return errors.New(msg.T("access.expired"))
	}
	if !now.Add(leeway).After(time.Unix(nbf, 0)) {
		return errors.New(msg.T("access.not_yet"))
	}
	if c.Email == "" || !slices.Contains(v.emails, strings.ToLower(c.Email)) {
		return errors.New(msg.T("access.email"))
	}
	return nil
}

func decodePart(s string, dst any) error {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, dst)
}

// audContains accepts aud as a string or an array of strings.
func audContains(raw json.RawMessage, want string) bool {
	var one string
	if json.Unmarshal(raw, &one) == nil {
		return one == want
	}
	var many []string
	return json.Unmarshal(raw, &many) == nil && slices.Contains(many, want)
}
