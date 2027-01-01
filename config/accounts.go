// Copyright (c) 2021 BlockDev AG
// This source code is licensed under the MIT license found in the
// LICENSE file in the root directory of this source tree.

package config

import (
	"fmt"
	"strings"
)

// parseAccounts parses a comma separated list of "username:password" pairs.
// Errors name only the position, so that a password never ends up in the logs.
func parseAccounts(s string) (map[string]string, error) {
	accounts := make(map[string]string)
	if strings.TrimSpace(s) == "" {
		return accounts, nil
	}
	for i, pair := range strings.Split(s, ",") {
		username, password, ok := strings.Cut(strings.TrimSpace(pair), ":")
		if !ok || username == "" || password == "" {
			return nil, fmt.Errorf("account %d is not in the form username:password", i+1)
		}
		if _, exists := accounts[username]; exists {
			return nil, fmt.Errorf("account %d repeats an earlier username", i+1)
		}
		accounts[username] = password
	}
	return accounts, nil
}
