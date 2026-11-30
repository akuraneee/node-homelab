package auth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/crypto/argon2"
	"node.local/node/internal/config"
	"node.local/node/internal/store"
)

const SessionCookie = "node_session"
const SessionDuration = 8 * time.Hour

var ErrUnauthorized = errors.New("authentication required")
var encoding = base64.RawStdEncoding

type Password struct{ salt, digest []byte }

func NewHash(password string) (string, error) {
	if len(password) < 12 || len(password) > 1024 {
		return "", errors.New("password must be 12–1024 bytes")
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	digest := argon2.IDKey([]byte(password), salt, 3, 32768, 1, 32)
	return fmt.Sprintf("$argon2id$v=19$m=32768,t=3,p=1$%s$%s", encoding.EncodeToString(salt), encoding.EncodeToString(digest)), nil
}

func parseHash(hash string) (Password, error) {
	parts := strings.Split(strings.TrimSpace(hash), "$")
	if len(parts) != 6 || strings.Join(parts[:4], "$") != "$argon2id$v=19$m=32768,t=3,p=1" {
		return Password{}, errors.New("invalid password hash, use the hash-password command")
	}
	salt, err := encoding.DecodeString(parts[4])
	digest, second := encoding.DecodeString(parts[5])
	if err != nil || second != nil || len(salt) != 16 || len(digest) != 32 {
		return Password{}, errors.New("invalid password hash")
	}
	return Password{salt, digest}, nil
}
func (p Password) verify(value string) bool {
	current := argon2.IDKey([]byte(value), p.salt, 3, 32768, 1, 32)
	return subtle.ConstantTimeCompare(current, p.digest) == 1
}
func randomToken() string {
	value := make([]byte, 32)
	if _, err := rand.Read(value); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(value)
}
func (s *Service) tokenHash(token string) string {
	mac := hmac.New(sha256.New, s.sessionKey[:])
	mac.Write([]byte(token))
	return hex.EncodeToString(mac.Sum(nil))
}

type Identity struct {
	User    string    `json:"user"`
	CSRF    string    `json:"csrf"`
	Expires time.Time `json:"expires"`
	Session string    `json:"-"`
}

type Service struct {
	config     config.Auth
	db         *store.DB
	password   Password
	cf         *Cloudflare
	secure     bool
	semaphore  chan struct{}
	csrfKey    string
	sessionKey [32]byte
}

func Open(c config.Config, db *store.DB) (*Service, error) {
	s := &Service{config: c.Auth, db: db, secure: strings.HasPrefix(c.Origin, "https:"), semaphore: make(chan struct{}, 1), csrfKey: randomToken()}
	if c.Auth.Mode == "cloudflare" {
		s.cf = newCloudflare(c.Auth.Team, c.Auth.Audience)
		return s, nil
	}
	var encoded string
	var err error
	if password, supplied := os.LookupEnv("NODE_ADMIN_PASSWORD"); supplied {
		encoded, err = NewHash(password)
		if err != nil {
			return nil, fmt.Errorf("NODE_ADMIN_PASSWORD: %w", err)
		}
	} else {
		raw, err := os.ReadFile(c.Auth.PasswordHashFile)
		if err != nil {
			return nil, fmt.Errorf("password hash file: %w", err)
		}
		encoded = strings.TrimSpace(string(raw))
	}
	s.password, err = parseHash(encoded)
	// Bind stored local sessions to the configured administrator credential.
	s.sessionKey = sha256.Sum256([]byte(c.Auth.User + "\x00" + encoded))
	return s, err
}

func (s *Service) Login(ctx context.Context, user, password string) (string, Identity, error) {
	if s.config.Mode != "local" || len(password) > 1024 {
		return "", Identity{}, ErrUnauthorized
	}
	select {
	case s.semaphore <- struct{}{}:
		defer func() { <-s.semaphore }()
	case <-ctx.Done():
		return "", Identity{}, ctx.Err()
	default:
		return "", Identity{}, errors.New("another sign-in is in progress")
	}
	matches := s.password.verify(password)
	if !matches || subtle.ConstantTimeCompare([]byte(user), []byte(s.config.User)) != 1 {
		return "", Identity{}, ErrUnauthorized
	}
	token := randomToken()
	id := Identity{User: user, CSRF: randomToken(), Expires: time.Now().Add(SessionDuration), Session: s.tokenHash(token)}
	if _, err := s.db.ExecContext(ctx, "INSERT INTO sessions(token,csrf,expires) VALUES(?,?,?)", id.Session, id.CSRF, id.Expires.Unix()); err != nil {
		return "", Identity{}, err
	}
	return token, id, nil
}

func (s *Service) Cookie(value string, age int) *http.Cookie {
	return &http.Cookie{Name: SessionCookie, Value: value, Path: "/", HttpOnly: true, Secure: s.secure, SameSite: http.SameSiteStrictMode, MaxAge: age}
}

func (s *Service) Identify(r *http.Request) (Identity, error) {
	if s.cf != nil {
		claims, err := s.cf.Validate(r.Context(), r.Header.Get("Cf-Access-Jwt-Assertion"))
		if err != nil || claims.Subject == "" {
			return Identity{}, ErrUnauthorized
		}
		user := strings.ToLower(claims.Email)
		if user == "" {
			return Identity{}, ErrUnauthorized
		}
		for _, permitted := range s.config.Administrators {
			if strings.EqualFold(user, permitted) {
				mac := hmac.New(sha256.New, []byte(s.csrfKey))
				mac.Write([]byte(claims.Subject + "\x00" + user))
				return Identity{User: user, CSRF: hex.EncodeToString(mac.Sum(nil)), Expires: claims.ExpiresAt.Time, Session: claims.Subject}, nil
			}
		}
		return Identity{}, ErrUnauthorized
	}
	cookie, err := r.Cookie(SessionCookie)
	if err != nil || len(cookie.Value) != 43 {
		return Identity{}, ErrUnauthorized
	}
	id := Identity{User: s.config.User, Session: s.tokenHash(cookie.Value)}
	var expiry int64
	if err := s.db.QueryRowContext(r.Context(), "SELECT csrf,expires FROM sessions WHERE token=? AND expires>unixepoch()", id.Session).Scan(&id.CSRF, &expiry); err != nil {
		return Identity{}, ErrUnauthorized
	}
	id.Expires = time.Unix(expiry, 0)
	return id, nil
}

func (s *Service) Active(ctx context.Context, id Identity) bool {
	if time.Now().After(id.Expires) {
		return false
	}
	if s.cf != nil {
		return true
	}
	var exists int
	return s.db.QueryRowContext(ctx, "SELECT 1 FROM sessions WHERE token=? AND expires>unixepoch()", id.Session).Scan(&exists) == nil
}

func (s *Service) Logout(ctx context.Context, id Identity) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM sessions WHERE token=?", id.Session)
	return err
}
func ValidCSRF(id Identity, value string) bool {
	return id.CSRF != "" && subtle.ConstantTimeCompare([]byte(id.CSRF), []byte(value)) == 1
}

type Claims struct {
	jwt.RegisteredClaims
	Email string `json:"email"`
	Type  string `json:"type"`
}

type Cloudflare struct {
	issuer, audience string
	client           *http.Client
	mu               sync.Mutex
	keys             map[string]*rsa.PublicKey
	refreshed        time.Time
	attempted        time.Time
}

func newCloudflare(team, audience string) *Cloudflare {
	client := &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return &Cloudflare{issuer: "https://" + team, audience: audience, client: client}
}

func (c *Cloudflare) Validate(ctx context.Context, assertion string) (*Claims, error) {
	if len(assertion) == 0 || len(assertion) > 16384 {
		return nil, ErrUnauthorized
	}
	claims := &Claims{}
	token, err := jwt.ParseWithClaims(assertion, claims, func(token *jwt.Token) (any, error) {
		kid, ok := token.Header["kid"].(string)
		if !ok || kid == "" || len(kid) > 128 {
			return nil, ErrUnauthorized
		}
		return c.key(ctx, kid)
	}, jwt.WithValidMethods([]string{"RS256"}), jwt.WithIssuer(c.issuer), jwt.WithAudience(c.audience), jwt.WithExpirationRequired(), jwt.WithIssuedAt())
	if err != nil || !token.Valid || claims.Type != "app" {
		return nil, ErrUnauthorized
	}
	return claims, nil
}

func (c *Cloudflare) key(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	key := c.keys[kid]
	if key != nil && now.Sub(c.refreshed) < 10*time.Minute {
		return key, nil
	}
	if now.Sub(c.attempted) >= 10*time.Second {
		c.attempted = now
		if keys, err := c.fetch(ctx); err == nil {
			c.keys, c.refreshed = keys, now
			key = keys[kid]
		}
	}
	if key != nil && now.Sub(c.refreshed) < time.Hour {
		return key, nil
	}
	return nil, ErrUnauthorized
}

func (c *Cloudflare) fetch(ctx context.Context) (map[string]*rsa.PublicKey, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", c.issuer+"/cdn-cgi/access/certs", nil)
	if err != nil {
		return nil, err
	}
	res, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, errors.New("Cloudflare signing keys unavailable")
	}
	var data struct {
		Keys []struct {
			Kid string
			Kty string
			Alg string
			N   string
			E   string
		}
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 65536)).Decode(&data); err != nil {
		return nil, err
	}
	keys := make(map[string]*rsa.PublicKey)
	for _, item := range data.Keys {
		if item.Kty != "RSA" || (item.Alg != "" && item.Alg != "RS256") || item.Kid == "" {
			continue
		}
		n, err := base64.RawURLEncoding.DecodeString(item.N)
		e, second := base64.RawURLEncoding.DecodeString(item.E)
		if err != nil || second != nil || len(n) < 256 || len(n) > 1024 || len(e) == 0 || len(e) > 4 {
			continue
		}
		exponent, err := strconv.ParseInt(new(big.Int).SetBytes(e).String(), 10, 32)
		if err != nil || exponent < 3 || exponent%2 == 0 {
			continue
		}
		keys[item.Kid] = &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(exponent)}
	}
	if len(keys) == 0 {
		return nil, errors.New("Cloudflare returned no usable signing keys")
	}
	return keys, nil
}
