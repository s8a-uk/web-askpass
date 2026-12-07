package access

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	team = "team.example.com"
	aud  = "aud-tag"
)

type certs struct {
	srv   *httptest.Server
	keys  map[string]*rsa.PrivateKey // kid -> key, served as JWKs
	calls atomic.Int32
}

func newCerts(t *testing.T, kids ...string) *certs {
	t.Helper()
	c := &certs{keys: map[string]*rsa.PrivateKey{}}
	for _, k := range kids {
		c.add(t, k)
	}
	c.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.calls.Add(1)
		var keys []map[string]string
		for kid, k := range c.keys {
			keys = append(keys, map[string]string{
				"kty": "RSA", "alg": "RS256", "kid": kid,
				"n": b64(k.N.Bytes()), "e": b64(big.NewInt(int64(k.E)).Bytes()),
			})
		}
		json.NewEncoder(w).Encode(map[string]any{"keys": keys})
	}))
	t.Cleanup(c.srv.Close)
	t.Setenv("ASKPW_ACCESS_CERTS_URL", c.srv.URL)
	return c
}

func (c *certs) add(t *testing.T, kid string) {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	c.keys[kid] = k
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func sign(t *testing.T, key *rsa.PrivateKey, hdr, claims map[string]any) string {
	t.Helper()
	h, _ := json.Marshal(hdr)
	p, _ := json.Marshal(claims)
	in := b64(h) + "." + b64(p)
	sum := sha256.Sum256([]byte(in))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	return in + "." + b64(sig)
}

func goodClaims() map[string]any {
	now := time.Now().Unix()
	return map[string]any{
		"aud": []string{aud}, "iss": "https://" + team, "exp": now + 300, "nbf": now - 10,
		"email": "User@Example.com",
	}
}

func req(tok string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	if tok != "" {
		r.Header.Set("Cf-Access-Jwt-Assertion", tok)
	}
	return r
}

func newVerifier(t *testing.T) *Verifier {
	t.Helper()
	v := New(team, aud, []string{"user@example.com", "other@example.com"})
	if err := v.Fetch(context.Background()); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestVerify(t *testing.T) {
	c := newCerts(t, "k1")
	v := newVerifier(t)
	k := c.keys["k1"]
	hdr := map[string]any{"alg": "RS256", "kid": "k1"}
	other, _ := rsa.GenerateKey(rand.Reader, 2048)
	with := func(key string, val any) map[string]any {
		m := goodClaims()
		m[key] = val
		return m
	}
	now := time.Now().Unix()
	unsigned := func(alg string) string {
		h, _ := json.Marshal(map[string]any{"alg": alg, "kid": "k1"})
		p, _ := json.Marshal(goodClaims())
		return b64(h) + "." + b64(p) + "."
	}

	tests := []struct {
		name string
		tok  string
		ok   bool
	}{
		{"good", sign(t, k, hdr, goodClaims()), true},
		{"aud as string", sign(t, k, hdr, with("aud", aud)), true},
		{"exp within leeway", sign(t, k, hdr, with("exp", now-30)), true},
		{"no header", "", false},
		{"garbage", "a.b", false},
		{"wrong signature", sign(t, other, hdr, goodClaims()), false},
		{"alg none", unsigned("none"), false},
		{"alg HS256", unsigned("HS256"), false},
		{"aud mismatch", sign(t, k, hdr, with("aud", []string{"other"})), false},
		{"iss mismatch", sign(t, k, hdr, with("iss", "https://evil.example.com")), false},
		{"expired", sign(t, k, hdr, with("exp", now-120)), false},
		{"nbf in future", sign(t, k, hdr, with("nbf", now+120)), false},
		{"email not allowed", sign(t, k, hdr, with("email", "stranger@example.com")), false},
		{"no email", sign(t, k, hdr, with("email", "")), false},
		{"unknown kid", sign(t, k, map[string]any{"alg": "RS256", "kid": "nope"}, goodClaims()), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := v.Verify(req(tt.tok))
			if (err == nil) != tt.ok {
				t.Fatalf("ok=%v, err=%v", tt.ok, err)
			}
		})
	}
}

func TestRefetchOnKeyRotation(t *testing.T) {
	c := newCerts(t, "k1")
	v := newVerifier(t)
	c.add(t, "k2") // the key rotated after the first fetch
	tok := sign(t, c.keys["k2"], map[string]any{"alg": "RS256", "kid": "k2"}, goodClaims())

	// Within a minute of the last fetch: no refetch.
	if err := v.Verify(req(tok)); err == nil {
		t.Fatal("verified with a key that was never fetched")
	}
	if n := c.calls.Load(); n != 1 {
		t.Fatalf("certs fetched %d times, want 1", n)
	}

	// A minute later: an unknown kid triggers one refetch, then the new key works.
	v.mu.Lock()
	v.fetched = time.Now().Add(-refetchPeriod)
	v.mu.Unlock()
	if err := v.Verify(req(tok)); err != nil {
		t.Fatal(err)
	}
	if err := v.Verify(req(tok)); err != nil {
		t.Fatal(err)
	}
	if n := c.calls.Load(); n != 2 {
		t.Fatalf("certs fetched %d times, want 2", n)
	}
}

func TestFetchFails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "no", http.StatusInternalServerError)
	}))
	defer srv.Close()
	t.Setenv("ASKPW_ACCESS_CERTS_URL", srv.URL)
	if err := New(team, aud, nil).Fetch(context.Background()); err == nil {
		t.Fatal("Fetch succeeded on HTTP 500")
	}
}

func TestDefaultCertsURL(t *testing.T) {
	t.Setenv("ASKPW_ACCESS_CERTS_URL", "")
	v := New(team, aud, nil)
	if want := "https://" + team + "/cdn-cgi/access/certs"; v.certsURL != want || !strings.HasPrefix(v.issuer, "https://") {
		t.Fatalf("certsURL=%q issuer=%q", v.certsURL, v.issuer)
	}
}

func TestFetchRejects(t *testing.T) {
	for name, h := range map[string]http.HandlerFunc{
		"redirect": func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://example.com/certs", http.StatusFound)
		},
		"no keys": func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"keys":[]}`)) },
		"empty kid": func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(`{"keys":[{"kty":"RSA","alg":"RS256","kid":"","n":"AQAB","e":"AQAB"}]}`))
		},
		"bad exponent": func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(`{"keys":[{"kty":"RSA","alg":"RS256","kid":"k","n":"AQAB","e":"AQ"}]}`))
		},
	} {
		srv := httptest.NewServer(h)
		t.Setenv("ASKPW_ACCESS_CERTS_URL", srv.URL)
		if err := New(team, aud, nil).Fetch(context.Background()); err == nil {
			t.Errorf("%s: Fetch succeeded", name)
		}
		srv.Close()
	}
}
