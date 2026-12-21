// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package logredact

import (
	"net/http"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestHeaderValue(t *testing.T) {
	cases := []struct {
		name string
		val  string
		want string
	}{
		{"Authorization", "Bearer abc.def", "Bearer ***"},
		{"authorization", "basic dXNlcjpwYXNz", "basic ***"},
		{"Authorization", "Digest realm=x", "***"},
		{"Proxy-Authorization", "Basic abc", "***"},
		{"Cookie", "session=1", "***"},
		{"Set-Cookie", "session=1", "***"},
		{"X-Api-Key", "k", "***"},
		{"X-Auth-Token", "t", "***"},
		{"X-Other", "visible", "visible"},
		{"Authorization", "  ", ""},
	}
	for _, tc := range cases {
		if got := HeaderValue(tc.name, []string{tc.val}); got != tc.want {
			t.Errorf("HeaderValue(%q, %q) = %q, want %q", tc.name, tc.val, got, tc.want)
		}
	}
}

func TestHeadersAndHeaderSetDoNotMutateInput(t *testing.T) {
	h := http.Header{}
	h.Set("Authorization", "Bearer real")
	h.Set("Cookie", "c=real")
	h.Set("X-Other", "visible")

	m := Headers(h)
	if m["Authorization"] != "Bearer ***" || m["Cookie"] != "***" || m["X-Other"] != "visible" {
		t.Fatalf("Headers = %v", m)
	}
	c := HeaderSet(h)
	if c.Get("Authorization") != "Bearer ***" || c.Get("Cookie") != "***" || c.Get("X-Other") != "visible" {
		t.Fatalf("HeaderSet = %v", c)
	}
	if h.Get("Authorization") != "Bearer real" || h.Get("Cookie") != "c=real" {
		t.Fatal("input header was mutated")
	}
}

func TestURLRedactsSensitiveQueryAndDropsFragment(t *testing.T) {
	in := "https://x.example/iam/v3/x?access_token=AAA&client_id=public&Code=BBB&signature=CCC&q=1#frag-secret"
	got := URL(in)
	for _, marker := range []string{"AAA", "BBB", "CCC", "frag-secret"} {
		if strings.Contains(got, marker) {
			t.Fatalf("URL leaked %q: %s", marker, got)
		}
	}
	if !strings.Contains(got, "access_token=***") || !strings.Contains(got, "Code=***") ||
		!strings.Contains(got, "client_id=public") || !strings.Contains(got, "q=1") {
		t.Fatalf("URL = %s", got)
	}
}

func TestURLDropsUserinfoPassword(t *testing.T) {
	got := URL("https://user:s3cret@x.example/p")
	if strings.Contains(got, "s3cret") {
		t.Fatalf("password leaked: %s", got)
	}
}

func TestErrorTextReplacesURL(t *testing.T) {
	raw := "https://x.example/p?token=TOK"
	msg := `Get "` + raw + `": dial tcp: refused`
	got := ErrorText(msg, raw)
	if strings.Contains(got, "TOK") {
		t.Fatalf("error text leaked the token: %s", got)
	}
}

func TestBodyOAuthPathNeverLogsContent(t *testing.T) {
	body := []byte(`{"name":"visible"}`)
	if got := New().Body("application/json", "/iam/v3/oauth/token", body); got != "<18 bytes>" {
		t.Fatalf("oauth body = %q", got)
	}
	if got := New().Body("application/json", "/v1/x/logout", body); got != "<18 bytes>" {
		t.Fatalf("logout body = %q", got)
	}
}

func TestBodyNonJSONContentTypeGivesByteCount(t *testing.T) {
	body := []byte("PNGDATA")
	if got := New().Body("image/png", "/x", body); got != "<7 bytes, image/png>" {
		t.Fatalf("image body = %q", got)
	}
	if got := New().Body("multipart/form-data; boundary=b", "/x", body); got != "<7 bytes, multipart/form-data>" {
		t.Fatalf("multipart body = %q", got)
	}
}

func TestBodyEmptyIsEmptyText(t *testing.T) {
	if got := New().Body("application/json", "/x", nil); got != "" {
		t.Fatalf("empty body = %q", got)
	}
}

func TestBodyJSONMasksBuiltinKeysAtAnyDepthAndInArrays(t *testing.T) {
	body := []byte(`{"userName":"ALICE","profile":{"Email":"a@b.c","nested":{"phone_number":"+1"}},
		"items":[{"deviceId":"DEV"},{"keep":"ok","refresh-token":"RT"}],"count":3}`)
	got := New().Body("application/json; charset=utf-8", "/v3/users", body)
	for _, leak := range []string{"ALICE", "a@b.c", "+1", "DEV", "RT"} {
		if strings.Contains(got, leak) {
			t.Fatalf("leaked %q in %s", leak, got)
		}
	}
	if !strings.Contains(got, `"keep":"ok"`) || !strings.Contains(got, `"count":3`) {
		t.Fatalf("non-sensitive values lost: %s", got)
	}
}

func TestBodyJSONPlusSuffixIsParsed(t *testing.T) {
	got := New().Body("application/problem+json", "/x", []byte(`{"password":"P"}`))
	if strings.Contains(got, `"P"`) || !strings.Contains(got, `"password":"***"`) {
		t.Fatalf("+json body not redacted: %s", got)
	}
}

func TestBodyFormMasksKeys(t *testing.T) {
	got := New().Body("application/x-www-form-urlencoded", "/x", []byte("client_id=pub&client_secret=SEC&password=PW&q=a+b"))
	for _, leak := range []string{"SEC", "PW"} {
		if strings.Contains(got, leak) {
			t.Fatalf("form leaked %q: %s", leak, got)
		}
	}
	if !strings.Contains(got, "client_secret=***") || !strings.Contains(got, "password=***") ||
		!strings.Contains(got, "client_id=pub") || !strings.Contains(got, "q=a+b") {
		t.Fatalf("form = %s", got)
	}
}

func TestBodyUnparsableIsByteCountOnly(t *testing.T) {
	bad := []byte(`{"password":"LEAK",`)
	got := New().Body("application/json", "/x", bad)
	if got != "<19 bytes, unparsed>" {
		t.Fatalf("unparsable body = %q", got)
	}
	if strings.Contains(got, "LEAK") {
		t.Fatal("unparsable body leaked raw content")
	}
	if got := New().Body("application/json", "/x", []byte(`{"a":1} trailing`)); !strings.HasSuffix(got, "unparsed>") {
		t.Fatalf("trailing data body = %q", got)
	}
	if got := New().Body("application/x-www-form-urlencoded", "/x", []byte("a=%zz")); !strings.HasSuffix(got, "unparsed>") {
		t.Fatalf("bad form body = %q", got)
	}
}

func TestBodyCappedAt4096WithTruncationMarker(t *testing.T) {
	long := `"` + strings.Repeat("a", 10000) + `"`
	body := []byte(`{"blob":` + long + `}`)
	got := New().Body("application/json", "/x", body)
	marker := "...(truncated, " + strconv.Itoa(len(body)) + " bytes)"
	if !strings.HasSuffix(got, marker) {
		t.Fatalf("no truncation marker: %q", got[len(got)-40:])
	}
	if n := len(got) - len(marker); n > MaxBodyBytes {
		t.Fatalf("logged %d body bytes, cap is %d", n, MaxBodyBytes)
	}
}

func TestBodyCapKeepsUTF8Valid(t *testing.T) {
	body := []byte(`{"s":"` + strings.Repeat("é", 4000) + `"}`)
	got := New().Body("application/json", "/x", body)
	if !strings.Contains(got, "...(truncated,") {
		t.Fatal("expected truncation")
	}
	head := got[:strings.Index(got, "...(truncated")]
	if !utf8.ValidString(head) {
		t.Fatal("truncated text is not valid UTF-8")
	}
}

func TestExtraKeysAreAdditive(t *testing.T) {
	r := New("Favourite_Colour", "nickname")
	got := r.Body("application/json", "/x", []byte(`{"favouriteColour":"blue","nick-name":"n","password":"P","keep":"k"}`))
	if strings.Contains(got, "blue") || strings.Contains(got, `"n"`) || strings.Contains(got, `"P"`) {
		t.Fatalf("extra or built-in key leaked: %s", got)
	}
	if !strings.Contains(got, `"keep":"k"`) {
		t.Fatalf("non-sensitive key lost: %s", got)
	}
	// The built-in list is still in force with extra keys set.
	if strings.Contains(New("x").Body("application/json", "/x", []byte(`{"apiKey":"K"}`)), `"K"`) {
		t.Fatal("built-in key not masked when extra keys are set")
	}
}
