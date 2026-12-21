// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package auth

import "fmt"

// BloomFilter is a read-only view of the IAM revocation bloom filter. Bit i is
// word i>>6, bit i&63 (least significant first); the k indexes come from
// murmur3 Sum128 (seed 0) over the raw token bytes, combined as the IAM server does.
type BloomFilter struct {
	m, k uint64
	bits []uint64
}

// NewBloomFilter validates and wraps the filter parameters. m may be nil (absent):
// then m = len(bits)*64. If m is present it must equal len(bits)*64. k must be 1..64
// and bits must not be empty.
func NewBloomFilter(m *uint64, k uint64, bits []uint64) (*BloomFilter, error) {
	if len(bits) == 0 {
		return nil, fmt.Errorf("bloom filter: empty bits")
	}
	if k < 1 || k > 64 {
		return nil, fmt.Errorf("bloom filter: k=%d out of range 1..64", k)
	}
	size := uint64(len(bits)) * 64
	if m != nil && *m != size {
		return nil, fmt.Errorf("bloom filter: m=%d does not equal len(bits)*64=%d", *m, size)
	}
	return &BloomFilter{m: size, k: k, bits: bits}, nil
}

// MightContain reports whether token may be in the filter (false positives possible,
// no false negatives).
func (f *BloomFilter) MightContain(token string) bool {
	h1, h2 := murmur3Sum128([]byte(token))
	combined := int64(h1)
	for i := uint64(0); i < f.k; i++ {
		idx := uint64(combined&0x7fffffffffffffff) % f.m
		if f.bits[idx>>6]&(uint64(1)<<(idx&63)) == 0 {
			return false
		}
		combined += int64(h2)
	}
	return true
}
