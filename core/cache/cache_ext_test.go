// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package cache_test

import (
	"context"
	"testing"
	"time"

	accelbyte "github.com/AccelByte/accelbyte-go-sdk/core/v2"
	"github.com/AccelByte/accelbyte-go-sdk/core/v2/cache"
)

func TestInMemoryCacheZeroTTLNeverExpires(t *testing.T) {
	ctx := context.Background()
	c := cache.NewInMemoryCache()
	if err := c.Set(ctx, "k", "v", 0); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	var got string
	if err := c.Get(ctx, "k", &got); err != nil || got != "v" {
		t.Fatalf("ttl=0 must not expire: %q %v", got, err)
	}
}

func TestInMemoryCacheInspector(t *testing.T) {
	ctx := context.Background()
	c := cache.NewInMemoryCache()
	ins, ok := c.(accelbyte.CacheInspector)
	if !ok {
		t.Fatal("InMemoryCache must implement CacheInspector")
	}
	_ = c.Set(ctx, "a", 1, 0)
	_ = c.Set(ctx, "b", 2, time.Millisecond)
	time.Sleep(10 * time.Millisecond)
	if has, _ := ins.Has(ctx, "a"); !has {
		t.Fatal("Has(a)")
	}
	if has, _ := ins.Has(ctx, "b"); has {
		t.Fatal("expired entry must not be present")
	}
	if n, _ := ins.Size(ctx); n != 1 {
		t.Fatalf("Size = %d, want 1 (expired not counted)", n)
	}
	_ = ins.Clear(ctx)
	if n, _ := ins.Size(ctx); n != 0 {
		t.Fatalf("Size after Clear = %d", n)
	}
	noop := cache.NewNoOpCache().(accelbyte.CacheInspector)
	if n, _ := noop.Size(ctx); n != 0 {
		t.Fatal("NoOpCache Size")
	}
}
