// Copyright (c) 2021 BlockDev AG
// This source code is licensed under the MIT license found in the
// LICENSE file in the root directory of this source tree.

package config

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseAccounts(t *testing.T) {
	for name, tc := range map[string]struct {
		in   string
		want map[string]string
		fail bool
	}{
		"empty":             {in: "", want: map[string]string{}},
		"one":               {in: "a:1", want: map[string]string{"a": "1"}},
		"several":           {in: "a:1, b:2", want: map[string]string{"a": "1", "b": "2"}},
		"colon in password": {in: "a:1:2", want: map[string]string{"a": "1:2"}},
		"no password":       {in: "a:", fail: true},
		"no username":       {in: ":secret", fail: true},
		"no colon":          {in: "secret", fail: true},
		"trailing comma":    {in: "a:1,", fail: true},
		"repeated username": {in: "a:1,a:2", fail: true},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := parseAccounts(tc.in)
			if tc.fail {
				if err == nil {
					t.Fatal("expected an error")
				}
				if strings.Contains(err.Error(), "secret") {
					t.Fatal("the error shows the value")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %d accounts, want %d", len(got), len(tc.want))
			}
		})
	}
}
