// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package iam

import (
	"strings"
	"time"

	accelbyte "github.com/AccelByte/accelbyte-go-sdk/core/v2"
	models "github.com/AccelByte/accelbyte-go-sdk/services/iam/v2/models"
)

const defaultExpiresIn = 3600

// mapTokenWithCookie maps the GrantToken response model to TokenData.
func mapTokenWithCookie(r *models.OauthmodelTokenWithDeviceCookieResponse) *accelbyte.TokenData {
	return buildTokenData(r.AccessToken, r.RefreshToken, r.ExpiresIn, r.RefreshExpiresIn,
		r.TokenType, r.UserId, r.Namespace, r.Bans)
}

// mapTokenResponse maps the GrantByPlatform response model to TokenData.
func mapTokenResponse(r *models.OauthmodelTokenResponse) *accelbyte.TokenData {
	return buildTokenData(r.AccessToken, r.RefreshToken, r.ExpiresIn, r.RefreshExpiresIn,
		r.TokenType, r.UserId, r.Namespace, r.Bans)
}

func buildTokenData(access string, refresh *string, expiresIn int32, refreshExpiresIn *int32,
	tokenType string, userID *string, namespace string, bans []*models.AccountcommonJWTBan,
) *accelbyte.TokenData {
	t := &accelbyte.TokenData{
		AccessToken: access,
		ExpiresIn:   int(expiresIn),
		TokenType:   tokenType,
		Namespace:   namespace,
		IssuedAt:    time.Now(),
	}
	if t.ExpiresIn <= 0 {
		t.ExpiresIn = defaultExpiresIn
	}
	if refresh != nil {
		t.RefreshToken = *refresh
	}
	if refreshExpiresIn != nil {
		t.RefreshExpiresIn = int(*refreshExpiresIn)
	}
	if userID != nil {
		t.UserID = *userID
	}
	for _, b := range bans {
		if b == nil || b.Ban == "" {
			continue
		}
		ban := accelbyte.TokenBan{Ban: b.Ban, Enabled: b.Enabled}
		if end, err := time.Parse(time.RFC3339, b.EndDate); err == nil {
			ban.EndDate = &end
		}
		t.Bans = append(t.Bans, ban)
	}
	return t
}

func blankToken(access string) bool { return strings.TrimSpace(access) == "" }
