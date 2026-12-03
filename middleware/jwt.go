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
		jwtToken, ok := strings.CutPrefix(c.GetHeader("Authorization"), "Bearer ")
		if !ok {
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
	claims := jwt.MapClaims{}
	verified, err := jwt.ParseWithClaims(jwtToken, claims, func(parsed *jwt.Token) (any, error) {
		switch parsed.Method {
		case jwt.SigningMethodRS256:
			return j.getPublicKey(ctx)
		case jwt.SigningMethodHS256, jwt.SigningMethodHS384, jwt.SigningMethodHS512:
			return []byte(j.Secret), nil
		default:
			return nil, errors.New("unsupported signing method")
		}
	})
	if err != nil {
		return err
	}
	if !claims.VerifyExpiresAt(time.Now().Unix(), true) {
		return errors.New("missing or expired token expiration")
	}

	if verified.Method != jwt.SigningMethodRS256 {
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

type PublicKey struct {
	Key string `json:"key_base64"`
}

// getPublicKey returns Sentinel's token signing key. A key older than sentinelKeyTTL is
// still returned while a background fetch replaces it, so a Sentinel outage does not
// reject tokens the cached key can verify. Requests wait only when no key is cached
// yet: they share one fetch, keyMu is never held during network I/O, and each request
// stops waiting when its own context ends.
func (j *JWTChecker) getPublicKey(ctx context.Context) (*rsa.PublicKey, error) {
	j.keyMu.Lock()
	key := j.publicKey
	if key == nil || time.Since(j.keyFetchedAt) >= sentinelKeyTTL {
		j.startKeyFetch()
	}
	fetch, err := j.keyFetch, j.keyErr
	j.keyMu.Unlock()
	if key != nil {
		return key, nil
	}
	if fetch == nil {
		// The last fetch failed less than sentinelKeyRetryInterval ago.
		return nil, err
	}

	select {
	case <-fetch:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	j.keyMu.Lock()
	defer j.keyMu.Unlock()
	if j.publicKey == nil {
		return nil, j.keyErr
	}
	return j.publicKey, nil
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
