// Copyright (c) 2026 BlockDev AG
// This source code is licensed under the MIT license found in the
// LICENSE file in the root directory of this source tree.

package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func Test_ReadDiscovery_QualityOracleDisabled(t *testing.T) {
	t.Setenv("QUALITY_ORACLE_URL", "http://quality")
	t.Setenv("QUALITY_CACHE_TTL", "20m")
	t.Setenv("BROKER_URL", "nats://broker")

	cfg, err := ReadDiscovery()
	require.NoError(t, err)
	assert.False(t, cfg.QualityOracleDisabled, "the oracle is used by default")

	t.Setenv("QUALITY_ORACLE_DISABLED", "true")
	cfg, err = ReadDiscovery()
	require.NoError(t, err)
	assert.True(t, cfg.QualityOracleDisabled)

	t.Setenv("QUALITY_ORACLE_DISABLED", "yes")
	_, err = ReadDiscovery()
	assert.ErrorContains(t, err, "QUALITY_ORACLE_DISABLED")
}
