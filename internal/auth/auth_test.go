package auth

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"node.local/node/internal/config"
)

func TestCloudflareAuthenticatesSignedApplicationJWT(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	provider := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/cdn-cgi/access/certs" {
			t.Errorf("unexpected key request %s", r.URL.Path)
		}
		n := base64.RawURLEncoding.EncodeToString(key.N.Bytes())
		e := base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes())
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []any{map[string]string{"kid": "key1", "kty": "RSA", "alg": "RS256", "n": n, "e": e}}})
	}))
	defer provider.Close()
	service := &Cloudflare{issuer: provider.URL, audience: "node-audience", client: provider.Client()}
	valid := Claims{RegisteredClaims: jwt.RegisteredClaims{Issuer: provider.URL, Audience: jwt.ClaimStrings{"node-audience"}, Subject: "user1", ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Minute))}, Email: "admin@example.net", Type: "app"}
	cases := []struct {
		name     string
		claims   Claims
		key      *rsa.PrivateKey
		expected bool
	}{{"valid", valid, key, true}}
	bad := valid
	bad.Audience = jwt.ClaimStrings{"other"}
	cases = append(cases, struct {
		name     string
		claims   Claims
		key      *rsa.PrivateKey
		expected bool
	}{"wrong audience", bad, key, false})
	bad = valid
	bad.Issuer = "https://other.example.net"
	cases = append(cases, struct {
		name     string
		claims   Claims
		key      *rsa.PrivateKey
		expected bool
	}{"wrong issuer", bad, key, false})
	bad = valid
	bad.ExpiresAt = jwt.NewNumericDate(time.Now().Add(-time.Hour))
	cases = append(cases, struct {
		name     string
		claims   Claims
		key      *rsa.PrivateKey
		expected bool
	}{"expired", bad, key, false})
	bad = valid
	bad.Type = "org"
	cases = append(cases, struct {
		name     string
		claims   Claims
		key      *rsa.PrivateKey
		expected bool
	}{"wrong token type", bad, key, false})
	attacker, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	cases = append(cases, struct {
		name     string
		claims   Claims
		key      *rsa.PrivateKey
		expected bool
	}{"wrong signature", valid, attacker, false})
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			token := jwt.NewWithClaims(jwt.SigningMethodRS256, tc.claims)
			token.Header["kid"] = "key1"
			signed, err := token.SignedString(tc.key)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := service.Validate(context.Background(), signed); (err == nil) != tc.expected {
				t.Fatalf("unexpected validation result: %v", err)
			}
		})
	}
}

func TestPasswordHash(t *testing.T) {
	hash, err := NewHash("a-long-passphrase")
	if err != nil {
		t.Fatal(err)
	}
	p, err := parseHash(hash)
	if err != nil {
		t.Fatal(err)
	}
	if !p.verify("a-long-passphrase") || p.verify("different-passphrase") {
		t.Fatal("incorrect verification")
	}
	if _, err := NewHash("short"); err == nil {
		t.Fatal("short password accepted")
	}
}

func TestOpenWithComposePassword(t *testing.T) {
	c, err := config.Load("")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("NODE_ADMIN_PASSWORD", "a-compose-passphrase")
	service, err := Open(c, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !service.password.verify("a-compose-passphrase") {
		t.Fatal("configured password did not authenticate")
	}
	t.Setenv("NODE_ADMIN_PASSWORD", "")
	if _, err := Open(c, nil); err == nil {
		t.Fatal("empty administrator password accepted")
	}
}
