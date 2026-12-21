// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package accelbyte_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/AccelByte/accelbyte-go-sdk/core/v2"
)

// newBudgetClient builds a Client whose background chain is driven by fs and whose warnings
// land in lg. maxRetries nil keeps the spec default (10); a pointer to 0 means no retries.
func newBudgetClient(t *testing.T, fs *fakeScheduler, lg *recLogger, maxRetries *int) *accelbyte.Client {
	t.Helper()
	c := accelbyte.NewClient(
		accelbyte.WithScheduler(fs),
		accelbyte.WithLogger(lg),
		accelbyte.WithTokenRefreshSettings(accelbyte.TokenRefreshSettings{MaxRetries: maxRetries}),
	)
	t.Cleanup(func() { _ = c.Credentials().ClearToken() })
	return c
}

// fireTicks runs background ticks until the chain stops; the bound catches a chain that never does.
func fireTicks(t *testing.T, fs *fakeScheduler) {
	t.Helper()
	for i := 0; fs.pending() > 0; i++ {
		if i > 100 {
			t.Fatal("background chain never stopped")
		}
		fs.fire()
	}
}

// scripted returns a refresh func whose i-th call succeeds iff ok[i]; calls past the script fail.
func scripted(calls *int, ok ...bool) accelbyte.RefreshFunc {
	var mu sync.Mutex
	return func(_ context.Context, _ string) (*accelbyte.TokenData, error) {
		mu.Lock()
		i := *calls
		*calls++
		mu.Unlock()
		if i < len(ok) && ok[i] {
			return duePast80("new", "rt"), nil
		}
		return nil, errors.New("iam down")
	}
}

// After the first failed background refresh, MaxRetries more are attempted, then the chain stops.
func TestBackgroundRefreshStopsAfterMaxRetries(t *testing.T) {
	fs := &fakeScheduler{}
	lg := &recLogger{}
	c := newBudgetClient(t, fs, lg, intPtr(2))
	var calls int
	c.Credentials().SetRefreshFunc(scripted(&calls)) // every call fails
	if err := c.Credentials().StoreToken(duePast80("old", "rt")); err != nil {
		t.Fatal(err)
	}

	fireTicks(t, fs)

	if calls != 3 { // first failed tick + 2 retries
		t.Fatalf("background refresh calls = %d, want 3 (1 + max_retries 2)", calls)
	}
	if fs.fire() {
		t.Fatal("chain re-armed after retries were exhausted")
	}
	if n := countWarns(lg, "retries exhausted"); n != 1 {
		t.Fatalf("exhaustion warns = %d, want exactly 1", n)
	}

	// The token is kept; an explicit on-demand use still reaches the refresh path (not the chain).
	if tok, err := c.Credentials().GetToken(context.Background()); err != nil || tok != "old" {
		t.Fatalf("GetToken after exhaustion = %q, %v; want the kept token", tok, err)
	}
}

// An unset MaxRetries (nil) means the spec default of 10: 1 + 10 background attempts.
func TestBackgroundRefreshDefaultMaxRetriesIsTen(t *testing.T) {
	fs := &fakeScheduler{}
	lg := &recLogger{}
	c := newBudgetClient(t, fs, lg, nil)
	var calls int
	c.Credentials().SetRefreshFunc(scripted(&calls))
	if err := c.Credentials().StoreToken(duePast80("old", "rt")); err != nil {
		t.Fatal(err)
	}

	fireTicks(t, fs)

	if calls != 11 {
		t.Fatalf("background refresh calls = %d, want 11 (1 + default max_retries 10)", calls)
	}
}

// An explicit MaxRetries of 0 means no retries: the first failed background refresh stops the
// chain (1 attempt, one exhaustion warning, nothing re-armed).
func TestBackgroundRefreshExplicitZeroMeansNoRetries(t *testing.T) {
	fs := &fakeScheduler{}
	lg := &recLogger{}
	c := newBudgetClient(t, fs, lg, intPtr(0))
	var calls int
	c.Credentials().SetRefreshFunc(scripted(&calls)) // every call fails
	if err := c.Credentials().StoreToken(duePast80("old", "rt")); err != nil {
		t.Fatal(err)
	}

	fireTicks(t, fs)

	if calls != 1 {
		t.Fatalf("background refresh calls = %d, want 1 (max_retries 0 = no retries)", calls)
	}
	if fs.fire() {
		t.Fatal("chain re-armed after the first failure with max_retries 0")
	}
	if n := countWarns(lg, "retries exhausted"); n != 1 {
		t.Fatalf("exhaustion warns = %d, want exactly 1", n)
	}
}

func intPtr(n int) *int { return &n }

// The budget counts consecutive failures: a success resets it.
func TestBackgroundRetryBudgetResetsOnSuccess(t *testing.T) {
	fs := &fakeScheduler{}
	lg := &recLogger{}
	c := newBudgetClient(t, fs, lg, intPtr(2))
	var calls int
	// fail, fail, ok (token stays due), then fail x3: 3 failures after the reset would exceed
	// budget 2 only on the third, so the chain runs 6 attempts in total.
	c.Credentials().SetRefreshFunc(scripted(&calls, false, false, true))
	if err := c.Credentials().StoreToken(duePast80("old", "rt")); err != nil {
		t.Fatal(err)
	}

	fireTicks(t, fs)

	if calls != 6 {
		t.Fatalf("background refresh calls = %d, want 6 (success resets the budget)", calls)
	}
}

func countWarns(l *recLogger, substr string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, w := range l.warns {
		if strings.Contains(w, substr) {
			n++
		}
	}
	return n
}
