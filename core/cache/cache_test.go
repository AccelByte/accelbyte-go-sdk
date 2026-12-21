// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package cache_test

import (
	"context"
	"testing"
	"time"

	sdkcache "github.com/AccelByte/accelbyte-go-sdk/core/v2/cache"
)

func TestInMemoryCacheSetAndGet(t *testing.T) {
	c := sdkcache.NewInMemoryCache()
	ctx := context.Background()

	err := c.Set(ctx, "key1", "hello", time.Minute)
	if err != nil {
		t.Fatal(err)
	}

	var got string
	err = c.Get(ctx, "key1", &got)
	if err != nil {
		t.Fatal(err)
	}
	if got != "hello" {
		t.Fatalf("expected 'hello', got %q", got)
	}
}

func TestInMemoryCacheExpiry(t *testing.T) {
	c := sdkcache.NewInMemoryCache()
	ctx := context.Background()

	_ = c.Set(ctx, "expiring", "val", time.Millisecond)
	time.Sleep(5 * time.Millisecond)

	var got string
	err := c.Get(ctx, "expiring", &got)
	if err == nil {
		t.Fatal("expected error for expired key, got nil")
	}
}

func TestInMemoryCacheDelete(t *testing.T) {
	c := sdkcache.NewInMemoryCache()
	ctx := context.Background()

	_ = c.Set(ctx, "del", "val", time.Minute)
	_ = c.Delete(ctx, "del")

	var got string
	err := c.Get(ctx, "del", &got)
	if err == nil {
		t.Fatal("expected error for deleted key, got nil")
	}
}

func TestNoOpCacheAlwaysMissesOnGet(t *testing.T) {
	c := sdkcache.NewNoOpCache()
	ctx := context.Background()
	_ = c.Set(ctx, "k", "v", time.Minute)
	var got string
	if err := c.Get(ctx, "k", &got); err == nil {
		t.Fatal("NoOpCache Get should always return error (cache miss)")
	}
}
