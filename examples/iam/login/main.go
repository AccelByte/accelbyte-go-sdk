// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

// Command login walks through the IAM login flows, step by step:
//
//  1. log in as a confidential (admin) IAM client — server-to-server flow
//  2. call a protected admin endpoint with that token
//  3. create a throwaway test user
//  4. log the user in with a public IAM client — player flow
//  5. fetch the logged-in user's own profile
//  6. log the user out and clear the local token
//  7. delete the test user
//
// Setup: copy config.example.json to config.json in this folder and fill it in.
// config.json holds a client secret and is gitignored — never commit it.
//
//	base_url             your AGS environment, e.g. https://<your-env>.accelbyte.io
//	namespace            game namespace
//	admin_client_id      confidential IAM client; needs permission to list roles and create/delete users
//	admin_client_secret  secret of that confidential client
//	client_id            public IAM client the player logs in with (no secret)
//
// Run it from this folder:
//
//	cd services/iam/example/login
//	go run .
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"time"

	accelbyte "github.com/AccelByte/accelbyte-go-sdk/core/v2"
	"github.com/AccelByte/accelbyte-go-sdk/core/v2/auth"
	"github.com/AccelByte/accelbyte-go-sdk/services/iam/v2"
	iammodels "github.com/AccelByte/accelbyte-go-sdk/services/iam/v2/models"
)

func main() {
	if err := run(context.Background()); err != nil {
		log.Fatal(err)
	}
	log.Println("done")
}

func run(ctx context.Context) error {
	// ── 0. Read config.json ─────────────────────────────────────────────────
	raw, err := os.ReadFile("config.json")
	if err != nil {
		return fmt.Errorf("read config.json (copy config.example.json to config.json first): %w", err)
	}
	var cfg struct {
		BaseURL           string `json:"base_url"`
		Namespace         string `json:"namespace"`
		AdminClientID     string `json:"admin_client_id"`
		AdminClientSecret string `json:"admin_client_secret"`
		ClientID          string `json:"client_id"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return fmt.Errorf("parse config.json: %w", err)
	}
	if cfg.BaseURL == "" || cfg.Namespace == "" || cfg.AdminClientID == "" || cfg.AdminClientSecret == "" || cfg.ClientID == "" {
		return fmt.Errorf("config.json: base_url, namespace, admin_client_id, admin_client_secret and client_id are all required")
	}

	// ── 1. Admin client: log in with client credentials ─────────────────────
	//
	// One *accelbyte.Client = one identity. A backend service uses a
	// confidential IAM client (id + secret) and the client_credentials grant.
	adminSDK := accelbyte.NewClient(
		accelbyte.WithBaseURL(cfg.BaseURL),
		accelbyte.WithNamespace(cfg.Namespace),
		accelbyte.WithClientID(cfg.AdminClientID),
		accelbyte.WithClientSecret(cfg.AdminClientSecret),
		accelbyte.WithCredentialManager(auth.NewDefaultCredentialManager(nil, nil, nil)),
	)
	adminIAM := iam.New(adminSDK)

	adminToken, err := adminIAM.Oauth2().GrantTokenV3(ctx, &iam.Oauth2GrantTokenV3Request{
		GrantType: "client_credentials",
	})
	if err != nil {
		return fmt.Errorf("admin login: %w", err)
	}
	// The SDK does not store the token by itself: hand it to the credential
	// manager so every following request is sent with "Authorization: Bearer".
	if err := adminSDK.Credentials().StoreToken(toTokenData(adminToken)); err != nil {
		return fmt.Errorf("admin store token: %w", err)
	}
	log.Println("1. admin logged in")

	// ── 2. Call a protected admin endpoint ──────────────────────────────────
	roles, err := adminIAM.Admin().Roles().List(ctx, &iam.AdminRolesListRequest{})
	if err != nil {
		return fmt.Errorf("list roles: %w", err)
	}
	log.Printf("2. admin token works: found %d roles", len(roles.Data))

	// ── 3. Create a test user ───────────────────────────────────────────────
	suffix := time.Now().UnixMilli()
	email := fmt.Sprintf("sdkiam_%d@example.com", suffix)
	password := "Passw0rd!"

	user, err := adminIAM.Users().CreateTest(ctx, &iam.UsersCreateTestRequest{
		Namespace: cfg.Namespace,
		Body: &iammodels.AccountCreateTestUserRequest{
			AuthType:     "EMAILPASSWD",
			Country:      "US",
			DateOfBirth:  "1990-01-01",
			DisplayName:  fmt.Sprintf("SDKIam%d", suffix),
			Username:     fmt.Sprintf("sdkiam%d", suffix),
			EmailAddress: email,
			Password:     password,
			Verified:     true,
		},
	})
	if err != nil {
		return fmt.Errorf("create test user: %w", err)
	}
	// Delete the test user when we are done, even if a later step fails.
	defer deleteUser(adminIAM, cfg.Namespace, user.UserId)
	log.Printf("3. created user %s", user.UserId)

	// ── 4. Player client: log in with username + password ───────────────────
	//
	// The player gets their own *accelbyte.Client, built with the public IAM
	// client (no secret) and the password grant.
	playerSDK := accelbyte.NewClient(
		accelbyte.WithBaseURL(cfg.BaseURL),
		accelbyte.WithNamespace(cfg.Namespace),
		accelbyte.WithClientID(cfg.ClientID),
		accelbyte.WithCredentialManager(auth.NewDefaultCredentialManager(nil, nil, nil)),
	)
	playerIAM := iam.New(playerSDK)

	playerToken, err := playerIAM.Oauth2().GrantTokenV3(ctx, &iam.Oauth2GrantTokenV3Request{
		GrantType: "password",
		Username:  &email,
		Password:  &password,
	})
	if err != nil {
		return fmt.Errorf("player login: %w", err)
	}
	if err := playerSDK.Credentials().StoreToken(toTokenData(playerToken)); err != nil {
		return fmt.Errorf("player store token: %w", err)
	}
	log.Println("4. player logged in")

	// ── 5. Fetch the player's own profile ───────────────────────────────────
	me, err := playerIAM.Users().GetMy(ctx, &iam.UsersGetMyRequest{})
	if err != nil {
		return fmt.Errorf("get my profile: %w", err)
	}
	if me.UserId != user.UserId {
		return fmt.Errorf("get my profile: got user %s, want %s", me.UserId, user.UserId)
	}
	log.Printf("5. player profile: %s (%s)", me.UserId, me.DisplayName)

	// ── 6. Log out ──────────────────────────────────────────────────────────
	//
	// Logout revokes the token on the server; ClearToken drops it locally.
	// Do both: after ClearToken the client sends no Authorization header.
	if err := playerIAM.Oauth2().Logout(ctx, &iam.Oauth2LogoutRequest{}); err != nil {
		return fmt.Errorf("player logout: %w", err)
	}
	if err := playerSDK.Credentials().ClearToken(); err != nil {
		return fmt.Errorf("player clear token: %w", err)
	}
	if _, err := playerSDK.Credentials().GetToken(ctx); err == nil {
		return fmt.Errorf("player token still present after logout")
	}
	log.Println("6. player logged out, local token cleared")

	// ── 7. The test user is deleted by the defer above ──────────────────────
	return nil
}

// toTokenData converts an IAM token response into the SDK's TokenData.
func toTokenData(t *iammodels.OauthmodelTokenWithDeviceCookieResponse) *accelbyte.TokenData {
	td := &accelbyte.TokenData{
		AccessToken: t.AccessToken,
		ExpiresIn:   int(t.ExpiresIn),
		TokenType:   t.TokenType,
		IssuedAt:    time.Now(),
	}
	if t.RefreshToken != nil {
		td.RefreshToken = *t.RefreshToken
	}
	if t.RefreshExpiresIn != nil {
		td.RefreshExpiresIn = int(*t.RefreshExpiresIn)
	}
	return td
}

// deleteUser removes the test user created in step 3.
func deleteUser(adminIAM *iam.IamService, namespace, userID string) {
	err := adminIAM.Admin().Users().Delete(context.Background(), &iam.AdminUsersDeleteRequest{
		Namespace: namespace,
		UserId:    userID,
	})
	if err != nil {
		log.Printf("delete user %s: %v", userID, err)
		return
	}
	log.Printf("7. deleted user %s", userID)
}
