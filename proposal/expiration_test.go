// Copyright (c) 2026 BlockDev AG
// This source code is licensed under the MIT license found in the
// LICENSE file in the root directory of this source tree.

package proposal

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mysteriumnetwork/discovery/proposal/aggregate"
	v3 "github.com/mysteriumnetwork/discovery/proposal/v3"
)

func Test_Expire_ToleratesOneMissedPing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		repo := NewRepository(1000, 1000, 0)
		aggregated := aggregate.NewRepository(1000, 1000)
		ping := func() {
			require.NoError(t, repo.Store(testProposal("0x1")))
			require.NoError(t, aggregated.StoreV3(testProposal("0x1")))
		}
		expire := func() []int64 { return []int64{repo.Expire(), aggregated.Expire()} }

		ping()
		time.Sleep(2 * v3.PingInterval) // one ping is lost, the next one arrives
		assert.Equal(t, []int64{0, 0}, expire())
		ping()

		time.Sleep(2*v3.PingInterval + 31*time.Second) // two pings in a row are lost
		assert.Equal(t, []int64{1, 1}, expire())
	})
}
