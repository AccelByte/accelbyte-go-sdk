// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package wsutil_test

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/AccelByte/accelbyte-go-sdk/core/v2/wsutil"
)

func TestFragmentAssembler_Feed(t *testing.T) {
	type step struct {
		in   string
		out  string
		done bool
	}
	tests := []struct {
		name  string
		steps []step
	}{
		{"normal framed", []step{{"CaSr{\"a\":1}CaEd", "{\"a\":1}", true}}},
		{"unframed standalone (rule 3)", []step{{"{\"a\":1}", "{\"a\":1}", true}}},
		{"two chunks", []step{{"CaSr{\"a\":", "", false}, {"1}CaEd", "{\"a\":1}", true}}},
		{"several chunks", []step{{"CaSr{\"a\"", "", false}, {":", "", false}, {"[1,", "", false}, {"2]}CaEd", "{\"a\":[1,2]}", true}}},
		{"unframed after complete", []step{{"CaSr{}CaEd", "{}", true}, {"{\"b\":2}", "{\"b\":2}", true}}},
		{"new start discards partial", []step{{"CaSr{\"x\"", "", false}, {"CaSr{\"y\":1}CaEd", "{\"y\":1}", true}, {"plain", "plain", true}}},
		{"start only marker then end", []step{{"CaSr", "", false}, {"{}CaEd", "{}", true}}},
		{"empty framed", []step{{"CaSrCaEd", "", true}}},
		{"unframed mid-assembly is appended", []step{{"CaSr{\"a\":", "", false}, {"1", "", false}, {"}CaEd", "{\"a\":1}", true}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var a wsutil.FragmentAssembler
			for i, s := range tc.steps {
				out, done, err := a.Feed(s.in)
				if err != nil {
					t.Fatalf("step %d Feed(%q) err: %v", i, s.in, err)
				}
				if out != s.out || done != s.done {
					t.Fatalf("step %d Feed(%q) = (%q,%v), want (%q,%v)", i, s.in, out, done, s.out, s.done)
				}
			}
		})
	}
}

func TestFragmentAssembler_CustomMarkersAndReset(t *testing.T) {
	a := wsutil.FragmentAssembler{Start: "<<", End: ">>"}
	if _, done, _ := a.Feed("<<abc"); done {
		t.Fatal("expected incomplete")
	}
	a.Reset()
	if out, done, _ := a.Feed("plain"); !done || out != "plain" {
		t.Fatalf("after Reset got (%q,%v)", out, done)
	}
	if out, done, _ := a.Feed("<<x>>"); !done || out != "x" {
		t.Fatalf("custom markers got (%q,%v)", out, done)
	}
}

func TestFragmentAssembler_Concurrent(t *testing.T) {
	// Each goroutine owns a distinct message but all share one assembler, so
	// fragments interleave. Fragments of different messages may be glued
	// together, so only the count of completed messages is asserted.
	const goroutines, rounds = 20, 200
	var a wsutil.FragmentAssembler
	var wg sync.WaitGroup
	var mu sync.Mutex
	completed := 0
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			body := fmt.Sprintf(`{"g":%d}`, i)
			for j := 0; j < rounds; j++ {
				for _, frame := range []string{"CaSr" + body[:3], body[3:5], body[5:] + "CaEd"} {
					if _, done, err := a.Feed(frame); err != nil {
						t.Errorf("Feed err: %v", err)
						return
					} else if done {
						mu.Lock()
						completed++
						mu.Unlock()
					}
				}
			}
		}(i)
	}
	wg.Wait()
	// Start frames reset assembly, so a message completes only when the end
	// frame finds an open assembly; every end frame after a start does.
	if completed == 0 || completed > goroutines*rounds {
		t.Fatalf("completed = %d, want 1..%d", completed, goroutines*rounds)
	}
}

func TestFragmentAssembler_StrayEndMarkerDropped(t *testing.T) {
	var a wsutil.FragmentAssembler
	out, done, err := a.Feed("{}CaEd")
	if err != nil || done || out != "" {
		t.Fatalf("stray end = (%q,%v,%v), want dropped", out, done, err)
	}
	if out, done, _ := a.Feed("plain"); !done || out != "plain" {
		t.Fatalf("after stray end got (%q,%v)", out, done)
	}
}

func TestFragmentAssembler_BoundedBuffer(t *testing.T) {
	var a wsutil.FragmentAssembler
	chunk := strings.Repeat("x", 1<<20)
	if _, done, err := a.Feed("CaSr" + chunk); done || err != nil {
		t.Fatalf("first chunk = %v,%v", done, err)
	}
	var gotErr error
	for i := 0; i < wsutil.MaxAssembledMessageBytes>>20+1 && gotErr == nil; i++ {
		_, _, gotErr = a.Feed(chunk)
	}
	if !errors.Is(gotErr, wsutil.ErrMessageTooLarge) {
		t.Fatalf("err = %v, want ErrMessageTooLarge", gotErr)
	}
	// Partial assembly dropped: next unframed frame is a standalone message.
	if out, done, err := a.Feed("ok"); !done || out != "ok" || err != nil {
		t.Fatalf("after overflow got (%q,%v,%v)", out, done, err)
	}
}
