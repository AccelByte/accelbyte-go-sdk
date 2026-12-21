// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package http_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/AccelByte/accelbyte-go-sdk/core/v2"
	sdkhttp "github.com/AccelByte/accelbyte-go-sdk/core/v2/http"
)

type urlRecorder struct{ urls []string }

func (r *urlRecorder) Do(_ context.Context, req *http.Request) (*http.Response, error) {
	r.urls = append(r.urls, req.URL.String())
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("{}")), Request: req}, nil
}

func TestBuilderAppliesServiceURLs(t *testing.T) {
	overrides := map[string]string{"iam": "https://iam.internal/", "gametelemetry": "https://gt.internal"}
	cases := []struct{ name, base, path, want string }{
		{"matching", "https://x.io", "/iam/v3/users", "https://iam.internal/v3/users"},
		{"non matching", "https://x.io", "/platform/v1/items", "https://x.io/platform/v1/items"},
		{"alias", "https://x.io", "/game-telemetry/v1/events", "https://gt.internal/v1/events"},
		{"trailing slash base and override", "https://x.io/", "/iam/v3/users", "https://iam.internal/v3/users"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := &urlRecorder{}
			client := accelbyte.NewClient(accelbyte.WithBaseURL(c.base), accelbyte.WithHttpClient(rec), accelbyte.WithServiceURLs(overrides))
			if _, err := sdkhttp.Get(client, c.path).WithQueryParam("limit", "5").Execute(context.Background()); err != nil {
				t.Fatal(err)
			}
			want := c.want + "?limit=5"
			if len(rec.urls) != 1 || rec.urls[0] != want {
				t.Fatalf("urls %v, want [%s]", rec.urls, want)
			}
		})
	}
}
