// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package accelbyte

import (
	"testing"
	"time"
)

func TestRefreshTokenCipherRoundTripsAndFollowsTheContract(t *testing.T) {
	enc := EncodeRefreshToken("refresh-token-123", "device-9")
	if enc == "" || enc == "refresh-token-123" {
		t.Fatalf("encoded = %q", enc)
	}
	// Known vector, shared with the other ports: "abc" XOR "xy" (key cycles) = 0x19 0x1b 0x1b, Base64 "GRsb".
	if got := EncodeRefreshToken("abc", "xy"); got != "GRsb" {
		t.Errorf("EncodeRefreshToken(abc, xy) = %q, want GRsb", got)
	}
	plain, ok := DecodeRefreshToken(enc, "device-9")
	if !ok || plain != "refresh-token-123" {
		t.Fatalf("round trip = %q %v", plain, ok)
	}
}

func TestRefreshTokenCipherEdgeCases(t *testing.T) {
	if EncodeRefreshToken("", "dev") != "" {
		t.Error("Encode of an empty token must be empty")
	}
	if p, ok := DecodeRefreshToken("", "dev"); p != "" || !ok {
		t.Errorf("Decode of empty = %q %v", p, ok)
	}
	if _, ok := DecodeRefreshToken("***not base64***", "dev"); ok {
		t.Error("invalid Base64 must not decode")
	}
}

func TestStoredTokenDataChecksExpiryBeforeDecoding(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	tok := &TokenData{RefreshToken: "rt", RefreshExpiresIn: 100, IssuedAt: now}
	sd := NewStoredTokenData(tok, "dev")
	if got, ok := sd.RefreshToken("dev", now.Add(50*time.Second)); !ok || got != "rt" {
		t.Errorf("fresh entry = %q %v", got, ok)
	}
	if _, ok := sd.RefreshToken("dev", now.Add(101*time.Second)); ok {
		t.Error("an expired entry must not decode")
	}
	if _, ok := sd.RefreshToken("other-device", now); ok && sd.EncodedRefreshToken == "" {
		t.Error("an empty entry must not report a token")
	}
}

type memStorage struct{ m map[string]*TokenData }

func (s *memStorage) Save(k string, t *TokenData) error { cp := *t; s.m[k] = &cp; return nil }
func (s *memStorage) Load(k string) (*TokenData, error) {
	if t, ok := s.m[k]; ok {
		cp := *t
		return &cp, nil
	}
	return nil, nil
}
func (s *memStorage) Delete(k string) error { delete(s.m, k); return nil }

type fixedDevice string

func (f fixedDevice) GetDeviceId() string { return string(f) }

func TestEncryptedTokenStorageKeepsCipherTextInTheBackend(t *testing.T) {
	inner := &memStorage{m: map[string]*TokenData{}}
	st := NewEncryptedTokenStorage(inner, fixedDevice("dev-1")).(*encryptedTokenStorage)
	now := time.Unix(1_800_000_000, 0)
	st.now = func() time.Time { return now }

	tok := &TokenData{AccessToken: "at", RefreshToken: "secret-refresh", RefreshExpiresIn: 100, IssuedAt: now}
	if err := st.Save("default", tok); err != nil {
		t.Fatal(err)
	}
	if got := inner.m["default"].RefreshToken; got == "secret-refresh" || got == "" {
		t.Errorf("backend holds %q, want the cipher text", got)
	}
	if tok.RefreshToken != "secret-refresh" {
		t.Error("Save must not mutate the caller's token")
	}
	loaded, err := st.Load("default")
	if err != nil || loaded == nil || loaded.RefreshToken != "secret-refresh" || loaded.AccessToken != "at" {
		t.Fatalf("Load = %+v %v", loaded, err)
	}

	now = now.Add(200 * time.Second)
	if loaded, _ := st.Load("default"); loaded != nil {
		t.Error("an expired refresh token must load as nothing")
	}
	inner.m["default"].RefreshToken = "%%%"
	now = time.Unix(1_800_000_000, 0)
	if loaded, _ := st.Load("default"); loaded != nil {
		t.Error("an undecodable refresh token must load as nothing")
	}
}
