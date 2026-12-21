// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package wsutil_test

import (
	"testing"

	"github.com/AccelByte/accelbyte-go-sdk/core/v2/wsutil"
)

func TestParseJSON_EmptyAndBlankGiveZeroValue(t *testing.T) {
	for _, in := range []string{"", "   ", "\n\t"} {
		if got := wsutil.ParseJSON[map[string]bool](in); got != nil {
			t.Errorf("ParseJSON(%q) = %v, want nil map", in, got)
		}
	}
}

func TestParseJSON_MalformedGivesZeroValue(t *testing.T) {
	if got := wsutil.ParseJSON[map[string]bool]("{not json"); got != nil {
		t.Errorf("malformed map input = %v, want nil map", got)
	}
	if got := wsutil.ParseJSON[[]*map[string]interface{}]("[{"); got != nil {
		t.Errorf("malformed list input = %v, want nil slice", got)
	}
}

func TestParseJSON_MapOfBool(t *testing.T) {
	got := wsutil.ParseJSON[map[string]bool](` {"lobby":true,"session":false} `)
	if len(got) != 2 || !got["lobby"] || got["session"] {
		t.Errorf("got %v, want lobby=true session=false", got)
	}
}

func TestParseJSON_ListOfObjects(t *testing.T) {
	got := wsutil.ParseJSON[[]*map[string]interface{}](`[{"friendId":"a","friendsSince":"2026-01-01"},{"friendId":"b"}]`)
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2", len(got))
	}
	if (*got[0])["friendId"] != "a" || (*got[1])["friendId"] != "b" {
		t.Errorf("unexpected content: %v %v", *got[0], *got[1])
	}
}

func TestParseJSON_WrongShapeGivesZeroValue(t *testing.T) {
	if got := wsutil.ParseJSON[map[string]bool](`["a"]`); got != nil {
		t.Errorf("array for map = %v, want nil map", got)
	}
}
