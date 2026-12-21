// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package accelbyte_test

import (
	"crypto/hmac"
	"crypto/sha1"
	"encoding/hex"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/AccelByte/accelbyte-go-sdk/core/v2"
)

// TestDeviceIdHMACKnownVector checks the level 3 derivation against the HMAC-SHA1 vector
// shared by every SDK port (key "key", message "The quick brown fox ...").
func TestDeviceIdHMACKnownVector(t *testing.T) {
	defer accelbyte.SetInterfaceMACForTest(func() string { return "The quick brown fox jumps over the lazy dog" })()
	dir := t.TempDir()
	got := accelbyte.NewDefaultDeviceIdProvider(dir, "key").GetDeviceId()
	if want := "de7c9b85b8b78aa6bc8a7a36f70a90701c9db4d9"; got != want {
		t.Fatalf("id = %q, want %q", got, want)
	}
}

// TestDeviceIdPersistedWins: a persisted id beats the MAC level.
func TestDeviceIdPersistedWins(t *testing.T) {
	defer accelbyte.SetInterfaceMACForTest(func() string { return "a1b2c3d4e5f6" })()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "device_id"), []byte("persisted-id\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := accelbyte.NewDefaultDeviceIdProvider(dir, "ns").GetDeviceId(); got != "persisted-id" {
		t.Fatalf("id = %q, want persisted-id", got)
	}
}

// TestDeviceIdDerivedIsPersistedAndNotRawMAC: the level 3 result is persisted and is an
// HMAC digest, never the raw MAC.
func TestDeviceIdDerivedIsPersistedAndNotRawMAC(t *testing.T) {
	defer accelbyte.SetInterfaceMACForTest(func() string { return "a1b2c3d4e5f6" })()
	dir := t.TempDir()
	id := accelbyte.NewDefaultDeviceIdProvider(dir, "ns").GetDeviceId()
	if !regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(id) || id == "a1b2c3d4e5f6" {
		t.Fatalf("derived id = %q, want 40 lower-case hex digits", id)
	}
	b, err := os.ReadFile(filepath.Join(dir, "device_id"))
	if err != nil || string(b) != id {
		t.Fatalf("derived id not persisted: %q %v", b, err)
	}
	if id2 := accelbyte.NewDefaultDeviceIdProvider(dir, "ns").GetDeviceId(); id2 != id {
		t.Fatalf("id changed across restart: %q vs %q", id, id2)
	}
}

// TestDeviceIdEmptyKeyUsesZeroByte: with no publisher namespace the HMAC key is one zero byte.
func TestDeviceIdEmptyKeyUsesZeroByte(t *testing.T) {
	defer accelbyte.SetInterfaceMACForTest(func() string { return "a1b2c3d4e5f6" })()
	m := hmac.New(sha1.New, []byte{0})
	m.Write([]byte("a1b2c3d4e5f6"))
	want := hex.EncodeToString(m.Sum(nil))
	if got := accelbyte.NewDefaultDeviceIdProvider(t.TempDir(), "").GetDeviceId(); got != want {
		t.Fatalf("id = %q, want %q", got, want)
	}
}

func TestDeviceIdPersistsGeneratedGUID(t *testing.T) {
	defer accelbyte.SetInterfaceMACForTest(func() string { return "" })()
	dir := t.TempDir()
	id1 := accelbyte.NewDefaultDeviceIdProvider(dir, "ns").GetDeviceId()
	if !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(id1) {
		t.Fatalf("not a v4 GUID: %q", id1)
	}
	b, err := os.ReadFile(filepath.Join(dir, "device_id"))
	if err != nil || string(b) != id1 {
		t.Fatalf("GUID not persisted: %q %v", b, err)
	}
	// a new provider (a restart) reads the persisted id and returns the same id
	if id2 := accelbyte.NewDefaultDeviceIdProvider(dir, "ns").GetDeviceId(); id2 != id1 {
		t.Fatalf("id changed across restart: %q vs %q", id1, id2)
	}
}

type fixedDevice string

func (f fixedDevice) GetDeviceId() string { return string(f) }

func TestClientDeviceIDOptionAndDefault(t *testing.T) {
	if accelbyte.NewClient().DeviceID() == nil {
		t.Fatal("default DeviceIdProvider missing")
	}
	got := accelbyte.NewClient(accelbyte.WithDeviceIdProvider(fixedDevice("dev-1"))).DeviceID().GetDeviceId()
	if got != "dev-1" {
		t.Fatalf("injected provider ignored: %q", got)
	}
}
