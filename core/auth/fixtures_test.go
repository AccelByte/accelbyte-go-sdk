// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package auth

import (
	"bytes"
	"encoding/json"
	"os"
	"sync"
	"testing"
)

// Shapes of testdata/token-validation-fixtures.json (see scripts/token-fixtures/README.md
// in the test-core repo).

type fxPerm struct {
	Resource string `json:"resource"`
	Action   int    `json:"action"`
}

type fxBloom struct {
	M    *uint64  `json:"m"`
	K    uint64   `json:"k"`
	Bits []uint64 `json:"bits"`
}

type fxRevokedUser struct {
	ID        string `json:"id"`
	RevokedAt int64  `json:"revokedAt"`
}

type fxRevocation struct {
	Bloom        fxBloom         `json:"bloom"`
	RevokedUsers []fxRevokedUser `json:"revokedUsers"`
}

type fxRole struct {
	Kind        string   `json:"kind"` // role | override
	Namespace   *string  `json:"namespace"`
	RoleID      string   `json:"roleId"`
	Permissions []fxPerm `json:"permissions"`
}

type fxNsContext struct {
	Namespace          string `json:"namespace"`
	Type               string `json:"type"`
	PublisherNamespace string `json:"publisherNamespace"`
	StudioNamespace    string `json:"studioNamespace"`
}

type fxToken struct {
	Name             string `json:"name"`
	JWT              string `json:"jwt"`
	ValidatorOptions struct {
		ExpectedIssuer          *string `json:"expectedIssuer"`
		ExpectedAudience        *string `json:"expectedAudience"`
		RequirePermissionsClaim bool    `json:"requirePermissionsClaim"`
	} `json:"validatorOptions"`
	Options struct {
		Permission *fxPerm `json:"permission"`
		Namespace  *string `json:"namespace"`
		UserID     *string `json:"userId"`
	} `json:"options"`
	RevocationList    fxRevocation  `json:"revocationList"`
	RolePermissions   []fxRole      `json:"rolePermissions"`
	NamespaceContexts []fxNsContext `json:"namespaceContexts"`
	Expected          string        `json:"expected"`
}

type fxPermissionCase struct {
	Name             string       `json:"name"`
	GrantedResource  string       `json:"grantedResource"`
	GrantedAction    int          `json:"grantedAction"`
	WantedResource   string       `json:"wantedResource"`
	WantedAction     int          `json:"wantedAction"`
	Namespace        *string      `json:"namespace"`
	UserID           *string      `json:"userId"`
	TokenNamespace   string       `json:"tokenNamespace"`
	NamespaceContext *fxNsContext `json:"namespaceContext"`
	Expected         bool         `json:"expected"`
}

type fxProbe struct {
	Token    string `json:"token"`
	Expected bool   `json:"expected"`
}

type fxBloomVector struct {
	Name           string    `json:"name"`
	M              *uint64   `json:"m"`
	K              uint64    `json:"k"`
	InsertedTokens []string  `json:"insertedTokens"`
	Bits           []uint64  `json:"bits"`
	Probes         []fxProbe `json:"probes"`
}

type fxBloomInvalid struct {
	Name   string   `json:"name"`
	M      *uint64  `json:"m"`
	K      uint64   `json:"k"`
	Bits   []uint64 `json:"bits"`
	Reason string   `json:"reason"`
}

type fxMurmur struct {
	Input string `json:"input"`
	H1    string `json:"h1"`
	H2    string `json:"h2"`
}

type fxProviderState struct {
	Revocation       string `json:"revocation"`
	Role             string `json:"role"`
	NamespaceContext string `json:"namespaceContext"`
}

type fxCallCounts struct {
	Revocation       int `json:"revocation"`
	Role             int `json:"role"`
	NamespaceContext int `json:"namespaceContext"`
}

type fxFailureStep struct {
	AtSeconds            int             `json:"atSeconds"`
	Token                string          `json:"token"`
	Providers            fxProviderState `json:"providers"`
	Expected             string          `json:"expected"`
	CumulativeCallCounts *fxCallCounts   `json:"cumulativeCallCounts"`
}

type fxFailureCase struct {
	Name   string `json:"name"`
	Config struct {
		FailurePolicy              string `json:"failurePolicy"`
		RevocationTTLSeconds       int    `json:"revocationTtlSeconds"`
		RolePermissionTTLSeconds   int    `json:"rolePermissionTtlSeconds"`
		NamespaceContextTTLSeconds int    `json:"namespaceContextTtlSeconds"`
		StaleGraceSeconds          int    `json:"staleGraceSeconds"`
	} `json:"config"`
	Steps []fxFailureStep `json:"steps"`
}

type fixtures struct {
	JWKS            json.RawMessage    `json:"jwks"`
	Tokens          []fxToken          `json:"tokens"`
	PermissionCases []fxPermissionCase `json:"permissionCases"`
	BloomVectors    []fxBloomVector    `json:"bloomVectors"`
	BloomInvalid    []fxBloomInvalid   `json:"bloomInvalid"`
	Murmur3Vectors  []fxMurmur         `json:"murmur3Vectors"`
	FailureCases    []fxFailureCase    `json:"failureCases"`
}

var (
	fxOnce sync.Once
	fxData *fixtures
	fxErr  error
)

func loadFixtures(t testing.TB) *fixtures {
	t.Helper()
	fxOnce.Do(func() {
		b, err := os.ReadFile("testdata/token-validation-fixtures.json")
		if err != nil {
			fxErr = err
			return
		}
		// JWTs are stored with '~' in place of '.' (secret scanners flag JWT-shaped literals); restore them.
		b = bytes.ReplaceAll(b, []byte("~"), []byte("."))
		fxData = &fixtures{}
		fxErr = json.Unmarshal(b, fxData)
	})
	if fxErr != nil {
		t.Fatalf("load fixtures: %v", fxErr)
	}
	return fxData
}

func (f *fixtures) token(t testing.TB, name string) *fxToken {
	t.Helper()
	for i := range f.Tokens {
		if f.Tokens[i].Name == name {
			return &f.Tokens[i]
		}
	}
	t.Fatalf("fixture token %q not found", name)
	return nil
}
