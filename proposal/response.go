// Copyright (c) 2026 BlockDev AG
// This source code is licensed under the MIT license found in the
// LICENSE file in the root directory of this source tree.

package proposal

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
)

// gzipMinSize is the smallest body worth compressing. Single provider lookups stay below it.
const gzipMinSize = 4096

// respondJSON writes v as JSON, compressed when the client accepts gzip.
// It runs behind the response cache, so a cached list is compressed only once.
func respondJSON(c *gin.Context, v any) {
	body, err := json.Marshal(v)
	if err != nil {
		_ = c.Error(err)
		c.Abort()
		return
	}

	c.Header("Vary", "Accept-Encoding")
	if len(body) >= gzipMinSize && acceptsGzip(c.Request) {
		if body, err = compress(body); err != nil {
			_ = c.Error(err)
			c.Abort()
			return
		}
		c.Header("Content-Encoding", "gzip")
	}

	c.Data(http.StatusOK, "application/json; charset=utf-8", body)
}

func compress(body []byte) ([]byte, error) {
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	if _, err := w.Write(body); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func acceptsGzip(r *http.Request) bool {
	for _, header := range r.Header.Values("Accept-Encoding") {
		for _, encoding := range strings.Split(header, ",") {
			name, params, _ := strings.Cut(encoding, ";")
			if !strings.EqualFold(strings.TrimSpace(name), "gzip") {
				continue
			}
			weight, ok := strings.CutPrefix(strings.ToLower(strings.TrimSpace(params)), "q=")
			if !ok {
				return true
			}
			q, err := strconv.ParseFloat(weight, 64)
			return err == nil && q > 0
		}
	}
	return false
}
