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
	sentinelKeyTTL        = 5 * time.Minute
)

type JWTChecker struct {
	SentinelURL string
	Secret      string

	keyMu        sync.Mutex
	publicKey    *rsa.PublicKey
	keyExpiresAt time.Time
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

func (j *JWTChecker) getPublicKey(ctx context.Context) (*rsa.PublicKey, error) {
	j.keyMu.Lock()
	defer j.keyMu.Unlock()

	if j.publicKey != nil && time.Now().Before(j.keyExpiresAt) {
		return j.publicKey, nil
	}

	url := strings.TrimSuffix(j.SentinelURL, "/") + "/api/v1/auth/public/key"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	client := http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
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
	j.publicKey = key
	j.keyExpiresAt = time.Now().Add(sentinelKeyTTL)
	return key, nil
}
