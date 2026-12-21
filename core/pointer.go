// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package accelbyte

// Ptr returns a pointer to a copy of v.
//
// Optional request fields in the generated service packages are pointers
// (*string, *int64, *bool, ...) and nil means "not set". Go cannot take the
// address of a literal, so use Ptr to set one inline:
//
//	req := &lobby.AdminFriendsListRequest{
//		Namespace: "mygame",
//		UserId:    userID,
//		Limit:     accelbyte.Ptr(int64(20)),
//	}
//
// From Go 1.26 the built-in new accepts a value (new(int64(20))) and Ptr is
// no longer needed; it stays for code that builds with older Go versions.
func Ptr[T any](v T) *T {
	return &v
}
