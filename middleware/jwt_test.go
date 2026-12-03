package middleware

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v4"
	"github.com/google/uuid"
	"github.com/mysteriumnetwork/discovery/price"
	"github.com/mysteriumnetwork/discovery/price/pricingbyservice"
	"github.com/mysteriumnetwork/token"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type testPriceConfig struct{}

func (testPriceConfig) Get() (pricingbyservice.Config, error) {
	return pricingbyservice.Config{}, nil
}

func (testPriceConfig) Update(pricingbyservice.Config) error { return nil }

func TestPriceConfigJWTAuthorization(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const legacySecret = "legacy-test-secret"
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	var sentinelKey atomic.Pointer[rsa.PublicKey]
	sentinelKey.Store(&key.PublicKey)
	var keyRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/auth/public/key" {
			t.Errorf("unexpected Sentinel request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		keyRequests.Add(1)
		servePublicKey(t, w, sentinelKey.Load())
	}))
	t.Cleanup(server.Close)

	checker := NewJWTChecker(server.URL+"/", legacySecret)
	router := gin.New()
	price.NewAPIByService(nil, nil, testPriceConfig{}, checker).RegisterRoutes(router.Group("/api/v4"))
	authorize := func(method, authorization string) int {
		req := httptest.NewRequest(method, "/api/v4/prices/config", strings.NewReader(`{}`))
		req.Header.Set("Authorization", authorization)
		resp := httptest.NewRecorder()
		router.ServeHTTP(resp, req)
		return resp.Code
	}
	request := func(method, bearer string) int { return authorize(method, "Bearer "+bearer) }

	expiresAt := time.Now().Add(time.Minute).Unix()
	legacyToken, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{"exp": expiresAt}).SignedString([]byte(legacySecret))
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, request(http.MethodGet, legacyToken))
	require.Equal(t, http.StatusOK, authorize(http.MethodGet, "bearer "+legacyToken), "the auth scheme is case-insensitive")
	require.Equal(t, http.StatusUnauthorized, authorize(http.MethodGet, "Basic "+legacyToken))
	require.Equal(t, http.StatusUnauthorized, authorize(http.MethodGet, legacyToken))
	require.Zero(t, keyRequests.Load(), "legacy JWTs are verified without fetching Sentinel's key")

	newClaims := func() jwt.MapClaims {
		return jwt.MapClaims{
			"iss": token.IssuerName,
			"aud": []string{"discovery", "universe"},
			"exp": expiresAt,
			"sub": uuid.NewString(),
			"jti": uuid.NewString(),
		}
	}
	sign := func(t *testing.T, signingKey *rsa.PrivateKey, claims jwt.MapClaims) string {
		t.Helper()
		signed, err := jwt.NewWithClaims(jwt.SigningMethodRS256, claims).SignedString(signingKey)
		require.NoError(t, err)
		return signed
	}
	sentinelToken := sign(t, key, newClaims())
	t.Run("both pricing routes", func(t *testing.T) {
		for method, status := range map[string]int{http.MethodGet: http.StatusOK, http.MethodPost: http.StatusAccepted} {
			t.Run(method, func(t *testing.T) {
				t.Parallel()
				require.Equal(t, status, request(method, sentinelToken))
			})
		}
	})
	require.EqualValues(t, 1, keyRequests.Load(), "concurrent requests share the cached key")

	for _, tc := range []struct {
		claim string
		value any
	}{
		{"aud", []string{"universe"}},
		{"iss", "other-issuer"},
		{"exp", time.Now().Add(-time.Minute).Unix()},
		{"exp", nil},
		{"jti", "invalid"},
		{"sub", "invalid"},
	} {
		claims := newClaims()
		claims[tc.claim] = tc.value
		require.Equal(t, http.StatusUnauthorized, request(http.MethodPost, sign(t, key, claims)), "invalid %s claim", tc.claim)
	}
	for _, method := range []jwt.SigningMethod{jwt.SigningMethodRS384, jwt.SigningMethodRS512} {
		signed, err := jwt.NewWithClaims(method, newClaims()).SignedString(key)
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, request(http.MethodGet, signed), method.Alg())
	}
	require.Equal(t, http.StatusUnauthorized, request(http.MethodPost, "invalid-token"))
	require.EqualValues(t, 1, keyRequests.Load())

	rotatedKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	sentinelKey.Store(&rotatedKey.PublicKey)
	rotatedToken := sign(t, rotatedKey, newClaims())
	require.Equal(t, http.StatusUnauthorized, request(http.MethodPost, rotatedToken), "the key is not refetched within the retry interval")
	require.EqualValues(t, 1, keyRequests.Load())
	ageKeyCache(checker, sentinelKeyRetryInterval)
	require.Equal(t, http.StatusAccepted, request(http.MethodPost, rotatedToken), "a token signed with a rotated key refetches the key")
	require.Equal(t, http.StatusUnauthorized, request(http.MethodPost, sentinelToken))
	require.EqualValues(t, 2, keyRequests.Load())
}

func TestSentinelKeyFetchDoesNotBlockRequests(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	release := make(chan struct{})
	var keyRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		keyRequests.Add(1)
		<-release
		servePublicKey(t, w, &key.PublicKey)
	}))
	t.Cleanup(server.Close)
	unblock := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unblock)
	checker := NewJWTChecker(server.URL, "")

	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			got, err := checker.getPublicKey(context.Background(), false)
			if assert.NoError(t, err) {
				assert.True(t, got.Equal(&key.PublicKey))
			}
		})
	}
	require.Eventually(t, func() bool { return keyRequests.Load() == 1 }, time.Second, time.Millisecond)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := checker.getPublicKey(ctx, false)
		done <- err
	}()
	select {
	case err := <-done:
		require.ErrorIs(t, err, context.DeadlineExceeded)
	case <-time.After(time.Second):
		t.Fatal("a request waiting for a slow Sentinel ignored its context")
	}

	unblock()
	wg.Wait()
	require.EqualValues(t, 1, keyRequests.Load(), "waiting requests share one fetch")
}

func TestSentinelKeyFetchFailureIsNotRetriedImmediately(t *testing.T) {
	var keyRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		keyRequests.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(server.Close)
	checker := NewJWTChecker(server.URL, "")

	for range 3 {
		_, err := checker.getPublicKey(context.Background(), false)
		require.ErrorContains(t, err, "HTTP 500")
	}
	require.EqualValues(t, 1, keyRequests.Load())

	ageKeyCache(checker, sentinelKeyRetryInterval)
	_, err := checker.getPublicKey(context.Background(), false)
	require.ErrorContains(t, err, "HTTP 500")
	require.EqualValues(t, 2, keyRequests.Load())
}

func TestStaleSentinelKeyIsUsedWhenRefreshFails(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	var sentinelDown atomic.Bool
	var keyRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		keyRequests.Add(1)
		if sentinelDown.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		servePublicKey(t, w, &key.PublicKey)
	}))
	t.Cleanup(server.Close)
	checker := NewJWTChecker(server.URL, "")
	_, err = checker.getPublicKey(context.Background(), false)
	require.NoError(t, err)

	sentinelDown.Store(true)
	ageKeyCache(checker, sentinelKeyTTL)
	for range 2 {
		got, err := checker.getPublicKey(context.Background(), false)
		require.NoError(t, err)
		require.True(t, got.Equal(&key.PublicKey))
		waitForKeyFetch(t, checker)
	}
	require.EqualValues(t, 2, keyRequests.Load(), "the failed refresh is not retried immediately")
}

func TestLegacyJWTsAreRejectedWithoutSecret(t *testing.T) {
	forged, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{"exp": time.Now().Add(time.Minute).Unix()}).SignedString([]byte{})
	require.NoError(t, err)
	checker := NewJWTChecker("http://sentinel.invalid", "")
	require.Error(t, checker.check(context.Background(), forged), "an empty secret must not verify tokens signed with an empty key")
}

// servePublicKey writes key the way Sentinel's public key endpoint does.
func servePublicKey(t *testing.T, w http.ResponseWriter, key *rsa.PublicKey) {
	keyDER, err := x509.MarshalPKIXPublicKey(key)
	if err != nil {
		t.Errorf("marshal public key: %v", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: keyDER})
	if err := json.NewEncoder(w).Encode(PublicKey{Key: base64.StdEncoding.EncodeToString(keyPEM)}); err != nil {
		t.Errorf("encode public key response: %v", err)
	}
}

// ageKeyCache moves the checker's key fetch timestamps back by d.
func ageKeyCache(checker *JWTChecker, d time.Duration) {
	checker.keyMu.Lock()
	defer checker.keyMu.Unlock()
	checker.keyFetchedAt = checker.keyFetchedAt.Add(-d)
	checker.keyAttemptAt = checker.keyAttemptAt.Add(-d)
}

// waitForKeyFetch waits until the checker has no key fetch running.
func waitForKeyFetch(t *testing.T, checker *JWTChecker) {
	t.Helper()
	require.Eventually(t, func() bool {
		checker.keyMu.Lock()
		defer checker.keyMu.Unlock()
		return checker.keyFetch == nil
	}, time.Second, time.Millisecond)
}
