// Copyright (c) 2026 BlockDev AG
// This source code is licensed under the MIT license found in the
// LICENSE file in the root directory of this source tree.

package proposal

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	v3 "github.com/mysteriumnetwork/discovery/proposal/v3"
	"github.com/mysteriumnetwork/discovery/quality"
)

func Test_API_BestQuality(t *testing.T) {
	router, repo := newTestAPIWithQuality(t, quality.NewBestQualityService(), 0, 100)
	residential := testProposal("0xresidential")
	residential.Location.IPType = "residential"
	require.NoError(t, repo.Store(residential))

	const strictest = "?quality_min=3&bandwidth_min=1000&nat_compatibility=symmetric"
	for path, want := range map[string]int{
		"/public/proposals":                                 testProviders + 1,
		"/public/proposals" + strictest:                     testProviders + 1,
		"/public/proposals?preset_id=2":                     testProviders + 1,
		"/public/proposals?preset_id=1":                     1, // presets still filter by IP type
		"/public/proposals?preset_id=3":                     0,
		"/internal/proposals" + strictest:                   testProviders + 1,
		"/internal/proposals/aggregated" + strictest:        testProviders,
		"/public/proposals?provider_id=0x1&quality_min=3.0": 1,
	} {
		t.Run(path, func(t *testing.T) {
			var proposals []struct {
				Quality v3.Quality `json:"quality"`
			}
			getJSON(t, router, path, &proposals)

			assert.Len(t, proposals, want)
			for _, p := range proposals {
				assert.Equal(t, v3.Quality{Quality: 3, Latency: 1, Bandwidth: 1000, Uptime: 24}, p.Quality)
			}
		})
	}

	t.Run("countries", func(t *testing.T) {
		var countries map[string]int
		getJSON(t, router, "/public/countries?preset_id=2&quality_min=3", &countries)
		assert.Equal(t, map[string]int{"LT": testProviders + 1}, countries)
	})

	t.Run("metadata", func(t *testing.T) {
		var metadata []v3.Metadata
		getJSON(t, router, "/public/proposals-metadata", &metadata)
		assert.Len(t, metadata, testProviders+1)
		for _, m := range metadata {
			assert.False(t, m.MonitoringFailed)
		}
	})
}

func getJSON(t *testing.T, router http.Handler, path string, v any) {
	t.Helper()

	resp := get(router, path, "")
	require.Equal(t, http.StatusOK, resp.Code)
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), v))
}
