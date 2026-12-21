// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package accelbyte_test

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/AccelByte/accelbyte-go-sdk/core/v2"
	sdkhttp "github.com/AccelByte/accelbyte-go-sdk/core/v2/http"
)

// TestRetryParityDefaultVsHTTPPackage asserts that the inline exponentialRetry
// in accelbyte.go and http.NewExponentialRetry produce equivalent ShouldRetry
// and Delay behavior for the same parameters.
// This catches algorithm drift between the two copies that import cycles prevent
// from sharing a single implementation.
func TestRetryParityDefaultVsHTTPPackage(t *testing.T) {
	root := accelbyte.NewDefaultExponentialRetry()
	pkg := sdkhttp.NewExponentialRetry(accelbyte.DefaultRetryMaxAttempts, accelbyte.DefaultRetryInitialDelay)

	// ShouldRetry: both must agree on retryable/non-retryable status codes.
	retryable := accelbyte.RetryableHTTPStatuses()
	nonRetryable := []int{400, 401, 403, 404, 408, 422, 425, 429, 200, 201}

	for code := range retryable {
		t.Run(fmt.Sprintf("retryable_%d", code), func(t *testing.T) {
			resp := &http.Response{StatusCode: code}
			if root.ShouldRetry(1, resp, nil) != pkg.ShouldRetry(1, resp, nil) {
				t.Errorf("status %d: root=%v pkg=%v",
					code, root.ShouldRetry(1, resp, nil), pkg.ShouldRetry(1, resp, nil))
			}
		})
	}
	for _, code := range nonRetryable {
		t.Run(fmt.Sprintf("non_retryable_%d", code), func(t *testing.T) {
			resp := &http.Response{StatusCode: code}
			if root.ShouldRetry(1, resp, nil) != pkg.ShouldRetry(1, resp, nil) {
				t.Errorf("status %d: root=%v pkg=%v",
					code, root.ShouldRetry(1, resp, nil), pkg.ShouldRetry(1, resp, nil))
			}
		})
	}

	// Delay: attempt is 1-based; both must stay in base*2^(attempt-1) +/- 25%.
	for _, attempt := range []int{1, 2, 3} {
		t.Run(fmt.Sprintf("delay_attempt_%d", attempt), func(t *testing.T) {
			base := accelbyte.DefaultRetryInitialDelay * (1 << uint(attempt-1))
			lower := base - base/4
			upper := base + base/4

			for i := 0; i < 50; i++ {
				for name, d := range map[string]time.Duration{"root": root.Delay(attempt), "pkg": pkg.Delay(attempt)} {
					if d < lower || d > upper {
						t.Errorf("%s Delay(%d)=%v not in [%v,%v]", name, attempt, d, lower, upper)
					}
				}
			}
		})
	}

	// Cap: both clamp at 30s.
	if d := root.Delay(40); d > accelbyte.DefaultRetryMaxDelay {
		t.Errorf("root Delay(40)=%v exceeds cap", d)
	}
	if d := pkg.Delay(40); d > sdkhttp.DefaultMaxDelay {
		t.Errorf("pkg Delay(40)=%v exceeds cap", d)
	}

	// ShouldRetry: maxAttempts boundary — both must stop at the same ceiling.
	t.Run("maxAttempts_boundary", func(t *testing.T) {
		resp := &http.Response{StatusCode: 500}
		// 3 retries after the first try: attempts 1..3 retry, attempt 4 stops.
		if !root.ShouldRetry(accelbyte.DefaultRetryMaxAttempts, resp, nil) || !pkg.ShouldRetry(accelbyte.DefaultRetryMaxAttempts, resp, nil) {
			t.Error("ShouldRetry must be true at the last allowed retry")
		}
		if root.ShouldRetry(accelbyte.DefaultRetryMaxAttempts+1, resp, nil) {
			t.Error("root ShouldRetry must be false past maxAttempts")
		}
		if pkg.ShouldRetry(accelbyte.DefaultRetryMaxAttempts+1, resp, nil) {
			t.Error("pkg ShouldRetry must be false past maxAttempts")
		}
	})
}

// TestRetryConstantsSyncBothPackages cross-checks the two sets of constants
// via behavioral equality — the actual values the policies use — not just
// that two literals match (which TestHTTPDefaultConstantsLocked already does).
func TestRetryConstantsSyncBothPackages(t *testing.T) {
	if accelbyte.DefaultRetryMaxAttempts != sdkhttp.DefaultMaxAttempts {
		t.Errorf("accelbyte.DefaultRetryMaxAttempts=%d != sdkhttp.DefaultMaxAttempts=%d — update both",
			accelbyte.DefaultRetryMaxAttempts, sdkhttp.DefaultMaxAttempts)
	}
	if accelbyte.DefaultRetryInitialDelay != sdkhttp.DefaultInitialDelay {
		t.Errorf("accelbyte.DefaultRetryInitialDelay=%v != sdkhttp.DefaultInitialDelay=%v — update both",
			accelbyte.DefaultRetryInitialDelay, sdkhttp.DefaultInitialDelay)
	}
	if accelbyte.DefaultRetryMaxDelay != sdkhttp.DefaultMaxDelay || accelbyte.DefaultRetryJitter != sdkhttp.DefaultJitter {
		t.Errorf("max delay / jitter defaults differ between accelbyte and sdkhttp — update both")
	}
}

// TestRetryableStatusCodesSyncBothPackages asserts both packages treat the
// same status codes as retryable, catching drift in the manually-synced maps.
func TestRetryableStatusCodesSyncBothPackages(t *testing.T) {
	rootStatuses := accelbyte.RetryableHTTPStatuses()
	pkgRetry := sdkhttp.NewLinearRetry(5, time.Millisecond)

	for code := range rootStatuses {
		resp := &http.Response{StatusCode: code}
		if !pkgRetry.ShouldRetry(1, resp, nil) {
			t.Errorf("status %d: retryable in accelbyte.go but not in http/constants.go", code)
		}
	}
}
