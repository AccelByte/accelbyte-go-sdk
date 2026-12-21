// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package http

import (
	"context"
	"net/http"

	"github.com/AccelByte/accelbyte-go-sdk/core/v2"
)

// DefaultHttpClient wraps net/http.Client. It is safe for concurrent use.
type DefaultHttpClient struct{ inner *http.Client }

// NewDefaultClient returns a DefaultHttpClient with no global timeout.
// Intentional: this SDK routes all requests through HttpRequestBuilder.Do(ctx, req),
// so callers control deadline granularity via context.WithTimeout / context.WithDeadline.
// A global http.Client.Timeout would race the context and silently break slow-but-valid
// calls (large uploads, long-poll, WS upgrades). Set deadlines on the context instead.
func NewDefaultClient() accelbyte.HttpClient {
	return &DefaultHttpClient{inner: &http.Client{
		// Never follow redirects automatically — callers inspect the 3xx Location header
		// directly (OAuth authorize, SSO flows). Mirrors the inline default in NewClient.
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}
}

func (c *DefaultHttpClient) Do(ctx context.Context, req *http.Request) (*http.Response, error) {
	return c.inner.Do(req.WithContext(ctx))
}
