// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package auth

import (
	"context"
	"net/http"
)

// Namespace context types. The backend sends them capitalised ("Publisher", "Studio",
// "Game"); the validator compares case-insensitively, so either spelling works.
const (
	TypePublisher = "publisher"
	TypeStudio    = "studio"
	TypeGame      = "game"
)

// NamespaceContext describes where a namespace sits in the publisher/studio/game tree.
type NamespaceContext struct {
	Namespace          string
	Type               string // publisher | studio | game
	PublisherNamespace string
	StudioNamespace    string
}

// RevokedUser is a user whose tokens issued at or before RevokedAt (epoch seconds) are revoked.
type RevokedUser struct {
	ID        string
	RevokedAt int64
}

// BloomParams are the raw revocation filter fields as returned by the backend.
// M is nil when absent (then m = len(Bits)*64). Bits are unsigned 64-bit words.
type BloomParams struct {
	M    *uint64
	K    uint64
	Bits []uint64
}

// RevocationList is the revoked-token filter plus the revoked users.
type RevocationList struct {
	Filter       BloomParams
	RevokedUsers []RevokedUser
}

// RevocationListProvider fetches the current revocation list.
type RevocationListProvider interface {
	Get(ctx context.Context) (*RevocationList, error)
}

// RolePermissionProvider fetches the permissions of a role. GetRole is the global role
// (used for namespace "*"); GetRoleOverride is the role as configured in a namespace.
type RolePermissionProvider interface {
	GetRole(ctx context.Context, roleID string) ([]Permission, error)
	GetRoleOverride(ctx context.Context, namespace, roleID string) ([]Permission, error)
}

// NamespaceContextProvider fetches the context of a namespace.
type NamespaceContextProvider interface {
	Get(ctx context.Context, namespace string) (*NamespaceContext, error)
}

// Providers bundles the data sources of a TokenValidator. Revocation is always required;
// Roles and NamespaceContexts only when a permission is requested.
//
// Implementations must honour ctx cancellation: return promptly once ctx is done. The
// validator abandons a provider call that exceeds FetchTimeout, but a provider that ignores
// ctx keeps its goroutine until it returns.
type Providers struct {
	Revocation        RevocationListProvider
	Roles             RolePermissionProvider
	NamespaceContexts NamespaceContextProvider
}

type additionalHeadersKey struct{}

// WithAdditionalHeaders returns a context carrying headers (for example trace propagation)
// that provider implementations should add to their requests.
func WithAdditionalHeaders(ctx context.Context, h http.Header) context.Context {
	return context.WithValue(ctx, additionalHeadersKey{}, h)
}

// AdditionalHeadersFrom returns the headers set by WithAdditionalHeaders, or nil.
func AdditionalHeadersFrom(ctx context.Context) http.Header {
	h, _ := ctx.Value(additionalHeadersKey{}).(http.Header)
	return h
}
