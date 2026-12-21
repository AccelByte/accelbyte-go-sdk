// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package iam

import (
	"testing"
	"time"

	models "github.com/AccelByte/accelbyte-go-sdk/services/iam/v2/models"
)

func TestMapTokenResponse_Full(t *testing.T) {
	rt, uid := "r", "u1"
	rexp := int32(7200)
	got := mapTokenResponse(&models.OauthmodelTokenResponse{
		AccessToken: "a", RefreshToken: &rt, ExpiresIn: 60, RefreshExpiresIn: &rexp,
		TokenType: "Bearer", UserId: &uid, Namespace: "ns",
		Bans: []*models.AccountcommonJWTBan{
			{Ban: "CHAT", Enabled: true, EndDate: "2030-01-02T03:04:05Z"}, nil, {Ban: "LOGIN"}, {EndDate: "x"},
		},
	})
	if got.AccessToken != "a" || got.RefreshToken != "r" || got.ExpiresIn != 60 || got.RefreshExpiresIn != 7200 ||
		got.TokenType != "Bearer" || got.UserID != "u1" || got.Namespace != "ns" {
		t.Fatalf("bad mapping: %+v", got)
	}
	end := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	if len(got.Bans) != 2 || got.Bans[0].Ban != "CHAT" || !got.Bans[0].Enabled || got.Bans[0].EndDate == nil ||
		!got.Bans[0].EndDate.Equal(end) {
		t.Fatalf("dated ban: %+v", got.Bans)
	}
	if got.Bans[1].Ban != "LOGIN" || got.Bans[1].Enabled || got.Bans[1].EndDate != nil {
		t.Fatalf("permanent disabled ban: %+v", got.Bans[1])
	}
	if got.IssuedAt.IsZero() {
		t.Fatal("IssuedAt not set")
	}
}

func TestMapToken_NilRefreshAndDefaultExpiry(t *testing.T) {
	got := mapTokenWithCookie(&models.OauthmodelTokenWithDeviceCookieResponse{AccessToken: "a", ExpiresIn: 0})
	if got.RefreshToken != "" || got.UserID != "" || got.RefreshExpiresIn != 0 || got.Bans != nil {
		t.Fatalf("expected empty optionals: %+v", got)
	}
	if got.ExpiresIn != 3600 {
		t.Fatalf("ExpiresIn default: %d", got.ExpiresIn)
	}
	got = mapTokenResponse(&models.OauthmodelTokenResponse{AccessToken: "a", ExpiresIn: -5})
	if got.ExpiresIn != 3600 {
		t.Fatalf("ExpiresIn default (neg): %d", got.ExpiresIn)
	}
}
