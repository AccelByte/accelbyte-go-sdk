// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package accelbyte

import (
	"encoding/base64"
	"time"
)

// The cross-language refresh-token cipher (Swappable Interfaces section 11, Porting Guide section 21):
//
//	encoded[i] = plaintext[i] XOR key[i mod len(key)]
//
// where key is the UTF-8 bytes of the device id, and the result is Base64-encoded. It is symmetric and
// obfuscation only, not security. It makes a stored refresh token readable by every SDK port on the same
// device.

// EncodeRefreshToken returns the cipher text of plaintext. An empty plaintext gives "" (no-op); an empty
// deviceID gives "" too, since there is no key to apply.
func EncodeRefreshToken(plaintext, deviceID string) string {
	if plaintext == "" || deviceID == "" {
		return ""
	}
	return base64.StdEncoding.EncodeToString(xorKey([]byte(plaintext), []byte(deviceID)))
}

// DecodeRefreshToken reverses EncodeRefreshToken. ok is false when encoded is not valid Base64 or there is
// no key; the caller then falls back to a fresh login. An empty encoded string decodes to "" with ok true.
func DecodeRefreshToken(encoded, deviceID string) (plaintext string, ok bool) {
	if encoded == "" {
		return "", true
	}
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || deviceID == "" {
		return "", false
	}
	return string(xorKey(raw, []byte(deviceID))), true
}

func xorKey(data, key []byte) []byte {
	out := make([]byte, len(data))
	for i, b := range data {
		out[i] = b ^ key[i%len(key)]
	}
	return out
}

// StoredTokenData is what a persistent TokenStorage keeps of a session (spec ITokenStorage): the refresh
// token as cipher text and its absolute expiry, checked before decoding.
type StoredTokenData struct {
	EncodedRefreshToken string
	ExpiresAt           time.Time
}

// NewStoredTokenData builds the persisted form of tok for deviceID. ExpiresAt is IssuedAt plus
// RefreshExpiresIn, or the zero time (no expiry known) when either is missing.
func NewStoredTokenData(tok *TokenData, deviceID string) StoredTokenData {
	sd := StoredTokenData{EncodedRefreshToken: EncodeRefreshToken(tok.RefreshToken, deviceID)}
	if tok.RefreshExpiresIn > 0 && !tok.IssuedAt.IsZero() {
		sd.ExpiresAt = tok.IssuedAt.Add(time.Duration(tok.RefreshExpiresIn) * time.Second)
	}
	return sd
}

// RefreshToken decodes the stored refresh token. ok is false when the entry has expired (checked before
// decoding), holds nothing, or does not decode.
func (s StoredTokenData) RefreshToken(deviceID string, now time.Time) (token string, ok bool) {
	if !s.ExpiresAt.IsZero() && !s.ExpiresAt.After(now) {
		return "", false
	}
	token, ok = DecodeRefreshToken(s.EncodedRefreshToken, deviceID)
	return token, ok && token != ""
}

// encryptedTokenStorage keeps the refresh token of every saved session as cipher text in inner, so what a
// durable backend holds follows the cross-language contract. Load returns nil (a fresh login) for an
// expired refresh token or one that does not decode.
type encryptedTokenStorage struct {
	inner   TokenStorage
	devices DeviceIdProvider
	now     func() time.Time
}

// NewEncryptedTokenStorage wraps inner so refresh tokens are stored XOR + Base64 keyed by the device id.
// NewClient applies it to the TokenStorage given with WithTokenStorage.
func NewEncryptedTokenStorage(inner TokenStorage, devices DeviceIdProvider) TokenStorage {
	return &encryptedTokenStorage{inner: inner, devices: devices, now: time.Now}
}

func (e *encryptedTokenStorage) Save(key string, token *TokenData) error {
	if token == nil {
		return e.inner.Save(key, nil)
	}
	cp := cloneToken(token)
	cp.RefreshToken = EncodeRefreshToken(token.RefreshToken, e.devices.GetDeviceId())
	return e.inner.Save(key, cp)
}

func (e *encryptedTokenStorage) Load(key string) (*TokenData, error) {
	tok, err := e.inner.Load(key)
	if err != nil || tok == nil {
		return tok, err
	}
	if tok.RefreshToken == "" {
		return tok, nil
	}
	if tok.RefreshExpiresIn > 0 && !tok.IssuedAt.IsZero() &&
		!tok.IssuedAt.Add(time.Duration(tok.RefreshExpiresIn)*time.Second).After(e.now()) {
		return nil, nil
	}
	plain, ok := DecodeRefreshToken(tok.RefreshToken, e.devices.GetDeviceId())
	if !ok {
		return nil, nil
	}
	cp := cloneToken(tok)
	cp.RefreshToken = plain
	return cp, nil
}

func (e *encryptedTokenStorage) Delete(key string) error { return e.inner.Delete(key) }
