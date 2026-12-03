package middleware

import (
	"context"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v4"
	"github.com/google/uuid"
	"github.com/mysteriumnetwork/token"
	"github.com/rs/zerolog/log"
)

const (
	discoveryAudienceName = "discovery"

	// sentinelKeyTTL is how long a fetched Sentinel key is used before it is fetched again.
	sentinelKeyTTL = 5 * time.Minute
	// sentinelKeyMaxAge is how long after its last successful fetch a Sentinel key is
	// still trusted while refreshes fail. Past it, Sentinel tokens are rejected until a
	// fetch succeeds, so an outage or a blocked key endpoint cannot keep a key that
	// Sentinel has retired trusted indefinitely.
	sentinelKeyMaxAge = time.Hour
	// sentinelKeyRetryInterval is the minimum time between two Sentinel key fetches.
	// A fetch can start before a token's signature is checked, so this also caps the
	// Sentinel traffic that requests with forged tokens can cause.
	sentinelKeyRetryInterval = 10 * time.Second
	// sentinelKeyFetchTimeout bounds a single Sentinel key fetch.
	sentinelKeyFetchTimeout = 10 * time.Second
)

type JWTChecker struct {
	SentinelURL string
	Secret      string

	keyMu        sync.Mutex
	publicKey    *rsa.PublicKey
	keyFetchedAt time.Time     // when publicKey was fetched
	keyAttemptAt time.Time     // when the last fetch started
	keyErr       error         // why the last fetch failed; nil after a successful fetch
	keyFetch     chan struct{} // closed when the running fetch ends; nil when none is running
}

func NewJWTChecker(sentinelURL, oldjwtSecret string) *JWTChecker {
	return &JWTChecker{
		SentinelURL: sentinelURL,
		Secret:      oldjwtSecret,
	}
}

// JWTAuthorized accepts Sentinel JWTs and legacy Universe JWTs.
func (j *JWTChecker) JWTAuthorized() func(*gin.Context) {
	return func(c *gin.Context) {
		scheme, jwtToken, ok := strings.Cut(c.GetHeader("Authorization"), " ")
		if !ok || !strings.EqualFold(scheme, "Bearer") {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "Malformed Token"})
			return
		}

		if err := j.check(c.Request.Context(), jwtToken); err != nil {
			log.Warn().Err(err).Msg("jwt check failed")
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
			return
		}

		c.Next()
	}
}

func (j *JWTChecker) check(ctx context.Context, jwtToken string) error {
	var cachedKey *rsa.PublicKey
	verified, claims, err := j.parse(jwtToken, func() (*rsa.PublicKey, error) {
		key, err := j.getPublicKey(ctx, false)
		cachedKey = key
		return key, err
	})
	if cachedKey != nil && errors.Is(err, jwt.ErrTokenSignatureInvalid) {
		// Sentinel may have rotated its key since it was cached. Like every key fetch,
		// the refresh is rate limited, so forged signatures cannot force Sentinel requests.
		if key, keyErr := j.getPublicKey(ctx, true); keyErr == nil && !key.Equal(cachedKey) {
			verified, claims, err = j.parse(jwtToken, func() (*rsa.PublicKey, error) { return key, nil })
		}
	}
	if err != nil {
		return err
	}
	if !claims.VerifyExpiresAt(time.Now().Unix(), true) {
		return errors.New("missing or expired token expiration")
	}

	if _, sentinel := verified.Method.(*jwt.SigningMethodRSA); !sentinel {
		log.Warn().Msg("old jwt token used")
		return nil
	}

	// Signature and claim validation use only the public key. Revoked tokens remain valid until expiry.
	if !claims.VerifyIssuer(token.IssuerName, true) || !claims.VerifyAudience(discoveryAudienceName, true) {
		return errors.New("unexpected Sentinel token issuer or audience")
	}
	for _, name := range []string{"sub", "jti"} {
		value, _ := claims[name].(string)
		if _, err := uuid.Parse(value); err != nil {
			return fmt.Errorf("invalid Sentinel token %s claim", name)
		}
	}
	return nil
}

// parse verifies jwtToken, using sentinelKey for RSA signatures and the legacy secret for HMAC ones.
func (j *JWTChecker) parse(jwtToken string, sentinelKey func() (*rsa.PublicKey, error)) (*jwt.Token, jwt.MapClaims, error) {
	claims := jwt.MapClaims{}
	verified, err := jwt.ParseWithClaims(jwtToken, claims, func(parsed *jwt.Token) (any, error) {
		switch parsed.Method.(type) {
		case *jwt.SigningMethodRSA:
			return sentinelKey()
		case *jwt.SigningMethodHMAC:
			if j.Secret == "" {
				// An empty HMAC key would verify tokens anyone can sign.
				return nil, errors.New("legacy JWTs are disabled: UNIVERSE_JWT_SECRET is empty")
			}
			return []byte(j.Secret), nil
		default:
			return nil, errors.New("unsupported signing method")
		}
	})
	return verified, claims, err
}

type PublicKey struct {
	Key string `json:"key_base64"`
}

// getPublicKey returns Sentinel's token signing key. A key older than sentinelKeyTTL is
// still returned while a background fetch replaces it, so a short Sentinel outage does
// not reject tokens the cached key can verify; past sentinelKeyMaxAge it is no longer
// returned. Requests wait only when no usable key is cached, or when refresh is set
// because the cached key did not verify a token: they share one fetch, keyMu is never
// held during network I/O, and each request stops waiting when its own context ends.
// A refresh within sentinelKeyRetryInterval of the last fetch returns the cached key.
func (j *JWTChecker) getPublicKey(ctx context.Context, refresh bool) (*rsa.PublicKey, error) {
	j.keyMu.Lock()
	key := j.usableKey()
	if refresh || key == nil || time.Since(j.keyFetchedAt) >= sentinelKeyTTL {
		j.startKeyFetch()
	}
	fetch := j.keyFetch
	j.keyMu.Unlock()
	if key != nil && (!refresh || fetch == nil) {
		return key, nil
	}

	if fetch != nil {
		select {
		case <-fetch:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	j.keyMu.Lock()
	defer j.keyMu.Unlock()
	if key := j.usableKey(); key != nil {
		return key, nil
	}
	err := j.keyErr
	if err == nil {
		err = errors.New("no Sentinel public key fetched")
	}
	if j.publicKey != nil {
		return nil, fmt.Errorf("Sentinel public key was fetched more than %s ago: %w", sentinelKeyMaxAge, err)
	}
	return nil, err
}

// usableKey returns the cached key unless its last successful fetch was more than
// sentinelKeyMaxAge ago. The caller must hold keyMu.
func (j *JWTChecker) usableKey() *rsa.PublicKey {
	if time.Since(j.keyFetchedAt) >= sentinelKeyMaxAge {
		return nil
	}
	return j.publicKey
}

// startKeyFetch starts a background key fetch unless one is running or the last one
// started less than sentinelKeyRetryInterval ago. The caller must hold keyMu.
func (j *JWTChecker) startKeyFetch() {
	if j.keyFetch != nil || time.Since(j.keyAttemptAt) < sentinelKeyRetryInterval {
		return
	}
	done := make(chan struct{})
	j.keyFetch = done
	j.keyAttemptAt = time.Now()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), sentinelKeyFetchTimeout)
		defer cancel()
		key, err := j.fetchPublicKey(ctx)

		j.keyMu.Lock()
		defer j.keyMu.Unlock()
		if err != nil {
			log.Warn().Err(err).Msg("failed to fetch Sentinel public key")
			j.keyErr = err
		} else {
			j.publicKey, j.keyFetchedAt, j.keyErr = key, time.Now(), nil
		}
		j.keyFetch = nil
		close(done)
	}()
}

func (j *JWTChecker) fetchPublicKey(ctx context.Context) (*rsa.PublicKey, error) {
	url := strings.TrimSuffix(j.SentinelURL, "/") + "/api/v1/auth/public/key"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Sentinel public key returned HTTP %d", resp.StatusCode)
	}

	var payload PublicKey
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return nil, fmt.Errorf("decode Sentinel public key response: %w", err)
	}
	keyPEM, err := base64.StdEncoding.DecodeString(payload.Key)
	if err != nil {
		return nil, fmt.Errorf("decode Sentinel public key: %w", err)
	}
	key, err := jwt.ParseRSAPublicKeyFromPEM(keyPEM)
	if err != nil {
		return nil, fmt.Errorf("parse Sentinel public key: %w", err)
	}
	return key, nil
}
