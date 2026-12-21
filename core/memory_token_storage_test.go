// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package accelbyte

import (
	"sync"
	"testing"
)

func TestDefaultTokenStorageIsInMemory(t *testing.T) {
	m := newCredentialManager(nil, nil, nil, false, nil)
	if _, ok := m.storage.(*memoryTokenStorage); !ok {
		t.Fatalf("default storage = %T, want *memoryTokenStorage", m.storage)
	}
}

func TestMemoryTokenStorageSaveLoadRoundTrip(t *testing.T) {
	s := newMemoryTokenStorage()
	if got, err := s.Load("default"); err != nil || got != nil {
		t.Fatalf("empty load = %v %v, want nil nil", got, err)
	}
	in := &TokenData{AccessToken: "a", RefreshToken: "r"}
	if err := s.Save("default", in); err != nil {
		t.Fatal(err)
	}
	in.AccessToken = "mutated" // the stored copy must not follow caller mutations
	got, err := s.Load("default")
	if err != nil || got == nil || got.AccessToken != "a" || got.RefreshToken != "r" {
		t.Fatalf("load = %+v %v", got, err)
	}
	got.AccessToken = "mutated-again" // nor the returned copy
	if again, _ := s.Load("default"); again.AccessToken != "a" {
		t.Fatalf("stored token changed through a returned copy: %q", again.AccessToken)
	}
}

func TestMemoryTokenStorageDelete(t *testing.T) {
	s := newMemoryTokenStorage()
	_ = s.Save("default", &TokenData{AccessToken: "a"})
	if err := s.Delete("default"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Load("default"); got != nil {
		t.Fatalf("token survived delete: %+v", got)
	}
}

func TestMemoryTokenStorageInstancesDoNotShare(t *testing.T) {
	a, b := newMemoryTokenStorage(), newMemoryTokenStorage()
	_ = a.Save("default", &TokenData{AccessToken: "a"})
	if got, _ := b.Load("default"); got != nil {
		t.Fatalf("second instance sees first instance's token: %+v", got)
	}
}

func TestMemoryTokenStorageConcurrentUse(t *testing.T) {
	s := newMemoryTokenStorage()
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				_ = s.Save("default", &TokenData{AccessToken: "a"})
				_, _ = s.Load("default")
				_ = s.Delete("default")
			}
		}()
	}
	wg.Wait()
}
