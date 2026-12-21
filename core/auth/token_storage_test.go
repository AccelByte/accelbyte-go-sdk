// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package auth_test

import (
	"testing"
	"time"

	"github.com/AccelByte/accelbyte-go-sdk/core/v2"
	"github.com/AccelByte/accelbyte-go-sdk/core/v2/auth"
)

func TestInMemoryTokenStorageSaveAndLoad(t *testing.T) {
	s := auth.NewInMemoryTokenStorage()
	td := &accelbyte.TokenData{
		AccessToken: "tok",
		IssuedAt:    time.Now(),
		ExpiresIn:   3600,
	}
	if err := s.Save("user", td); err != nil {
		t.Fatal(err)
	}
	got, err := s.Load("user")
	if err != nil {
		t.Fatal(err)
	}
	if got.AccessToken != "tok" {
		t.Fatalf("expected tok, got %s", got.AccessToken)
	}
}

func TestInMemoryTokenStorageDelete(t *testing.T) {
	s := auth.NewInMemoryTokenStorage()
	_ = s.Save("user", &accelbyte.TokenData{AccessToken: "tok"})
	_ = s.Delete("user")
	got, err := s.Load("user")
	if err == nil || got != nil {
		t.Fatal("expected nil after delete")
	}
}

func TestNoOpTokenStorageAlwaysMisses(t *testing.T) {
	s := auth.NewNoOpTokenStorage()
	_ = s.Save("user", &accelbyte.TokenData{AccessToken: "tok"})
	got, err := s.Load("user")
	if err == nil || got != nil {
		t.Fatal("NoOpTokenStorage should always miss on Load")
	}
}
