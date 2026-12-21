// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package accelbyte

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"encoding/hex"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// DeviceIdProvider supplies the stable device-derived string used as the cipher key for
// persisted refresh tokens (Swappable-Interfaces §10). It must survive app restarts:
// changing it invalidates stored tokens.
type DeviceIdProvider interface {
	GetDeviceId() string
}

// DefaultDeviceIdProvider resolves the device id with the spec fallback, using the first
// non-empty result:
//
//  1. engine-native id: not applicable to pure Go; inject an engine DeviceIdProvider instead
//  2. the id persisted at <dir>/device_id (default dir: ~/.accelbyte)
//  3. HMAC-SHA1 of the lowest hardware address among the up, non-loopback interfaces
//     (lower-case hex without separators), keyed by the publisher namespace; persisted at
//     the level 2 path. The raw MAC address is never persisted, logged or returned.
//  4. a new random GUID, persisted at that path for next time
//
// The result is computed on first use and kept for the life of the provider.
type DefaultDeviceIdProvider struct {
	dir     string
	hmacKey []byte

	once sync.Once
	id   string
}

// NewDefaultDeviceIdProvider returns the default provider. dir is where the persisted id is
// kept; empty means ~/.accelbyte. publisherNamespace is the HMAC key of level 3; empty falls
// back to a single zero byte (NewClient passes the namespace when no publisher namespace is set).
func NewDefaultDeviceIdProvider(dir, publisherNamespace string) *DefaultDeviceIdProvider {
	key := []byte(publisherNamespace)
	if len(key) == 0 {
		key = []byte{0}
	}
	return &DefaultDeviceIdProvider{dir: dir, hmacKey: key}
}

func (p *DefaultDeviceIdProvider) GetDeviceId() string {
	p.once.Do(func() { p.id = p.resolve() })
	return p.id
}

func (p *DefaultDeviceIdProvider) resolve() string {
	path := p.persistPath()
	if path != "" {
		if b, err := os.ReadFile(path); err == nil {
			if s := strings.TrimSpace(string(b)); s != "" {
				return s
			}
		}
	}
	if mac := interfaceMAC(); mac != "" {
		id := macHMAC(p.hmacKey, mac)
		persistDeviceID(path, id)
		return id
	}
	id := newGUID()
	persistDeviceID(path, id)
	return id
}

// persistPath is the level 2 path: <dir>/device_id. Empty when no directory is available.
func (p *DefaultDeviceIdProvider) persistPath() string {
	dir := p.dir
	if dir == "" {
		h, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		dir = filepath.Join(h, ".accelbyte")
	}
	return filepath.Join(dir, "device_id")
}

func persistDeviceID(path, id string) {
	if path == "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err == nil {
		_ = os.WriteFile(path, []byte(id), 0o600)
	}
}

// macHMAC is HMAC-SHA1(key, mac) as lower-case hex; the cross-language level 3 derivation.
func macHMAC(key []byte, mac string) string {
	m := hmac.New(sha1.New, key)
	m.Write([]byte(mac))
	return hex.EncodeToString(m.Sum(nil))
}

// interfaceMAC returns the lowest hardware address among the non-loopback interfaces that
// are up, as lower-case hex without separators; "" when there is none. Test code overrides it.
var interfaceMAC = lowestMAC

func lowestMAC() string {
	ifs, err := net.Interfaces()
	if err != nil {
		return ""
	}
	var lowest net.HardwareAddr
	for _, i := range ifs {
		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagLoopback != 0 || len(i.HardwareAddr) == 0 {
			continue
		}
		if lowest == nil || bytes.Compare(i.HardwareAddr, lowest) < 0 {
			lowest = i.HardwareAddr
		}
	}
	if lowest == nil {
		return ""
	}
	return hex.EncodeToString(lowest)
}

// newGUID returns a random RFC 4122 version 4 UUID.
func newGUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}
