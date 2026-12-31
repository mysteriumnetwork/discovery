// Copyright (c) 2021 BlockDev AG
// This source code is licensed under the MIT license found in the
// LICENSE file in the root directory of this source tree.

package quality

import (
	"fmt"
	"sync"
	"time"

	"github.com/ReneKroon/ttlcache/v2"

	"github.com/mysteriumnetwork/discovery/quality/oracleapi"
)

const (
	cacheSizeLimit = 400000
)

func newCacheInstance(cacheTTL time.Duration) *ttlcache.Cache {
	cache := ttlcache.NewCache()
	cache.SetCacheSizeLimit(cacheSizeLimit)
	cache.SetTTL(cacheTTL)
	cache.SkipTTLExtensionOnHit(true)
	return cache
}

// bestQuality is the top of the ranges the oracle reports, so it passes the quality filters and presets.
var bestQuality = oracleapi.DetailedQuality{
	Quality:   3,
	Latency:   1, // the oracle reports 0 when it has no measurements
	Uptime:    24,
	Bandwidth: 1000,
}

// Ratings holds the quality of providers by proposal key.
type Ratings struct {
	byKey map[string]*oracleapi.DetailedQuality
	// all is the quality of every provider, when set.
	all *oracleapi.DetailedQuality
}

// Empty tells that there is no quality data at all.
func (r Ratings) Empty() bool {
	return r.all == nil && len(r.byKey) == 0
}

// Get returns the quality of a proposal.
func (r Ratings) Get(key string) (*oracleapi.DetailedQuality, bool) {
	if r.all != nil {
		return r.all, true
	}
	q, ok := r.byKey[key]
	return q, ok
}

type Service struct {
	qualityAPI         *oracleapi.API
	ratings            Ratings
	qualityLastUpdated time.Time
	ttl                time.Duration
	mu                 sync.Mutex
}

func NewService(qualityAPI *oracleapi.API, cacheTTL time.Duration) *Service {
	return &Service{
		qualityAPI: qualityAPI,
		ttl:        cacheTTL,
	}
}

// NewBestQualityService returns a service that never calls the oracle and rates every provider the best.
func NewBestQualityService() *Service {
	return &Service{ratings: Ratings{all: &bestQuality}}
}

func (s *Service) Quality() (Ratings, error) {
	if s.qualityAPI == nil {
		return s.ratings, nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if time.Since(s.qualityLastUpdated) < s.ttl {
		return s.ratings, nil
	}

	quality, err := s.qualityAPI.Quality()
	if err != nil {
		return Ratings{}, fmt.Errorf("failed to get quality: %w", err)
	}

	s.ratings = Ratings{byKey: quality}
	s.qualityLastUpdated = time.Now()

	return s.ratings, nil
}
