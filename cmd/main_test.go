// Copyright (c) 2021 BlockDev AG
// This source code is licensed under the MIT license found in the
// LICENSE file in the root directory of this source tree.

package main

import (
	"reflect"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/mysteriumnetwork/discovery/config"
)

func TestInternalAccounts(t *testing.T) {
	extra := map[string]string{"supernode": "2"}
	for name, tc := range map[string]struct {
		cfg  config.Options
		want gin.Accounts
	}{
		"only the internal login": {config.Options{InternalPass: "1"}, gin.Accounts{"internal": "1"}},
		"both":                    {config.Options{InternalPass: "1", InternalAccounts: extra}, gin.Accounts{"internal": "1", "supernode": "2"}},
		"internal login removed":  {config.Options{InternalAccounts: extra}, gin.Accounts{"supernode": "2"}},
		"nothing configured":      {config.Options{}, gin.Accounts{"internal": ""}},
	} {
		t.Run(name, func(t *testing.T) {
			if got := internalAccounts(&tc.cfg); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}
