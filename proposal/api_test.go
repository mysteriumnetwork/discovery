// Copyright (c) 2026 BlockDev AG
// This source code is licensed under the MIT license found in the
// LICENSE file in the root directory of this source tree.

package proposal

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mysteriumnetwork/discovery/proposal/aggregate"
	v3 "github.com/mysteriumnetwork/discovery/proposal/v3"
	"github.com/mysteriumnetwork/discovery/quality"
	"github.com/mysteriumnetwork/discovery/quality/oracleapi"
)

const testProviders = 100

func Test_API_Gzip(t *testing.T) {
	for _, cacheTTL := range []time.Duration{0, time.Minute} {
		for _, path := range []string{"/public/proposals", "/internal/proposals", "/internal/proposals/aggregated"} {
			t.Run(fmt.Sprintf("%s cache=%s", path, cacheTTL), func(t *testing.T) {
				router, _ := newTestAPI(t, cacheTTL, 100)

				// Each variant is requested twice, so the second response comes from the cache when it is on.
				for _, acceptEncoding := range []string{"gzip", "", "gzip", "", "gzip;q=0", "br, gzip;q=0.5"} {
					resp := get(router, path, acceptEncoding)
					require.Equal(t, http.StatusOK, resp.Code)
					assert.Equal(t, "application/json; charset=utf-8", resp.Header().Get("Content-Type"))
					assert.Equal(t, "Accept-Encoding", resp.Header().Get("Vary"))

					wantEncoding := ""
					if acceptEncoding == "gzip" || acceptEncoding == "br, gzip;q=0.5" {
						wantEncoding = "gzip"
					}
					assert.Equal(t, wantEncoding, resp.Header().Get("Content-Encoding"), acceptEncoding)
					assert.Len(t, providers(t, resp), testProviders)
				}
			})
		}
	}
}

func Test_API_SmallResponsesAreNotCompressed(t *testing.T) {
	router, _ := newTestAPI(t, time.Minute, 100)

	resp := get(router, "/public/proposals?provider_id=0x1&service_type=wireguard", "gzip")

	assert.Empty(t, resp.Header().Get("Content-Encoding"))
	assert.Equal(t, []string{"0x1"}, providers(t, resp))
}

func Test_API_ProviderLookupsDoNotEvictLists(t *testing.T) {
	router, repo := newTestAPI(t, time.Minute, 1)
	get(router, "/public/proposals", "gzip")
	require.NoError(t, repo.Store(testProposal("0xnew")))

	for i := range 10 {
		get(router, fmt.Sprintf("/public/proposals?provider_id=0x%d", i), "gzip")
	}

	assert.Len(t, providers(t, get(router, "/public/proposals", "gzip")), testProviders, "list should still come from the cache")
	assert.Len(t, providers(t, get(router, "/public/proposals", "")), testProviders+1)
}

func Test_acceptsGzip(t *testing.T) {
	for header, want := range map[string]bool{
		"":                      false,
		"identity":              false,
		"br":                    false,
		"gzip":                  true,
		"GZIP":                  true,
		"deflate, gzip":         true,
		"gzip, deflate, br":     true,
		"gzip;q=1.0, *;q=0.5":   true,
		"br;q=1.0, gzip; q=0.8": true,
		"gzip;q=0":              false,
		"gzip;q=0.000":          false,
		"gzip;q=broken":         false,
		"xgzip":                 false,
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("Accept-Encoding", header)
		assert.Equal(t, want, acceptsGzip(r), header)
	}
}

func newTestAPI(t *testing.T, cacheTTL time.Duration, cacheLimit int) (http.Handler, *Repository) {
	t.Helper()

	oracle := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(oracle.Close)

	return newTestAPIWithQuality(t, quality.NewService(oracleapi.New(oracle.URL), time.Minute), cacheTTL, cacheLimit)
}

func newTestAPIWithQuality(t *testing.T, qualityService *quality.Service, cacheTTL time.Duration, cacheLimit int) (http.Handler, *Repository) {
	t.Helper()

	repo := NewRepository(1000, 1000, 0)
	aggregated := aggregate.NewRepository(1000, 1000)
	for i := range testProviders {
		p := testProposal(fmt.Sprintf("0x%d", i))
		require.NoError(t, repo.Store(p))
		require.NoError(t, aggregated.StoreV3(p))
	}

	service := NewService(repo, aggregated, qualityService)
	api := NewAPI(service, cacheTTL, cacheLimit, cacheLimit)

	gin.SetMode(gin.TestMode)
	router := gin.New()
	api.RegisterRoutes(router.Group("/public"))
	api.RegisterInternalRoutes(router.Group("/internal"))

	return router, repo
}

func testProposal(providerID string) v3.Proposal {
	p := v3.NewProposal(providerID, "wireguard")
	p.Location.Country = "LT"
	return *p
}

func get(handler http.Handler, path, acceptEncoding string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, path, nil)
	if acceptEncoding != "" {
		r.Header.Set("Accept-Encoding", acceptEncoding)
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	return w
}

func providers(t *testing.T, resp *httptest.ResponseRecorder) (ids []string) {
	t.Helper()

	var body io.Reader = resp.Body
	if resp.Header().Get("Content-Encoding") == "gzip" {
		zr, err := gzip.NewReader(resp.Body)
		require.NoError(t, err)
		body = zr
	}

	var proposals []struct {
		ProviderID string `json:"provider_id"`
	}
	require.NoError(t, json.NewDecoder(body).Decode(&proposals))
	for _, p := range proposals {
		ids = append(ids, p.ProviderID)
	}
	return ids
}
