// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package wsutil

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
)

// Integer is the set of Go integer types a WS message field can be declared as.
type Integer interface {
	~int | ~int8 | ~int16 | ~int32 | ~int64 | ~uint | ~uint8 | ~uint16 | ~uint32 | ~uint64
}

// FlexInt decodes an integer from either a JSON number or a JSON string holding a
// decimal integer. Some AGS WebSocket servers send int64 fields as strings
// (for example Chat result "processed":"1792558209") although the spec says integer.
//
// JSON null is a no-op (Value is left untouched), like encoding/json. An empty or
// non-numeric string, a fractional number, an out-of-range value, or any other JSON
// type is an error. Encoding always writes a JSON number.
//
// Generated WS structs use it through an alias struct in their UnmarshalJSON, so the
// public field types stay plain int/int32/int64/...
type FlexInt[T Integer] struct {
	Value T
}

// FlexInt64 is FlexInt[int64].
type FlexInt64 = FlexInt[int64]

// UnmarshalJSON implements json.Unmarshaler.
func (f *FlexInt[T]) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if bytes.Equal(b, []byte("null")) {
		return nil
	}
	if len(b) > 0 && b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		var zero T
		if zero-1 < zero { // signed
			n, err := strconv.ParseInt(s, 10, 64)
			if err != nil || int64(T(n)) != n {
				return fmt.Errorf("wsutil: invalid integer string %q: %w", s, rangeErr(err))
			}
			f.Value = T(n)
		} else {
			n, err := strconv.ParseUint(s, 10, 64)
			if err != nil || uint64(T(n)) != n {
				return fmt.Errorf("wsutil: invalid integer string %q: %w", s, rangeErr(err))
			}
			f.Value = T(n)
		}
		return nil
	}
	var v T
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	f.Value = v
	return nil
}

// MarshalJSON implements json.Marshaler.
func (f FlexInt[T]) MarshalJSON() ([]byte, error) {
	return json.Marshal(f.Value)
}

// rangeErr returns err, or strconv.ErrRange when the value parsed but does not fit the target type.
func rangeErr(err error) error {
	if err != nil {
		return err
	}
	return strconv.ErrRange
}
