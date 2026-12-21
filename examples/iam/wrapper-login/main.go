// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

// Command wrapper-login demonstrates the IAM wrapper API, which simplifies login and token management:
//
//  1. log in as a confidential (admin) IAM client with the wrapper
//  2. log in as a player with the wrapper
//  3. fetch the logged-in player's own profile
//  4. inspect the token via GetToken
//  5. log the player out
//
// The wrapper automates session refresh: once logged in, the token is kept fresh
// in the background, and 401 responses trigger automatic re-login.
//
// Setup: copy config.example.json to config.json in this folder and fill it in.
// config.json holds a client secret and is gitignored — never commit it.
//
//	base_url             your AGS environment, e.g. https://<your-env>.accelbyte.io
//	namespace            game namespace
//	admin_client_id      confidential IAM client; needs permission to create/delete users
//	admin_client_secret  secret of that confidential client
//	client_id            public IAM client the player logs in with (no secret)
//
// Run it from this folder:
//
//	cd examples/iam/wrapper-login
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
	wiam "github.com/AccelByte/accelbyte-go-sdk/wrappers/v2/iam"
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

	// ── 1. Admin client: log in with wrapper ───────────────────────────────
	//
	// One *accelbyte.Client = one identity. A backend service uses a
	// confidential IAM client (id + secret).
	adminSDK := accelbyte.NewClient(
		accelbyte.WithBaseURL(cfg.BaseURL),
		accelbyte.WithNamespace(cfg.Namespace),
		accelbyte.WithClientID(cfg.AdminClientID),
		accelbyte.WithClientSecret(cfg.AdminClientSecret),
		accelbyte.WithCredentialManager(auth.NewDefaultCredentialManager(nil, nil, nil)),
	)
	adminWrapper := wiam.New(adminSDK)

	adminToken, err := adminWrapper.OAuth2().LoginClient(ctx)
	if err != nil {
		return fmt.Errorf("admin login: %w", err)
	}
	log.Printf("1. admin logged in (expires in %d seconds)", adminToken.ExpiresIn)

	// ── 2. Create a test user ───────────────────────────────────────────────
	adminIAM := iam.New(adminSDK)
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
	defer deleteUser(ctx, adminIAM, cfg.Namespace, user.UserId)
	log.Printf("2. created user %s", user.UserId)

	// ── 3. Player client: log in with wrapper ──────────────────────────────
	//
	// The player gets their own *accelbyte.Client, built with the public IAM
	// client (no secret).
	playerSDK := accelbyte.NewClient(
		accelbyte.WithBaseURL(cfg.BaseURL),
		accelbyte.WithNamespace(cfg.Namespace),
		accelbyte.WithClientID(cfg.ClientID),
		accelbyte.WithCredentialManager(auth.NewDefaultCredentialManager(nil, nil, nil)),
	)
	playerWrapper := wiam.New(playerSDK)

	playerToken, err := playerWrapper.OAuth2().LoginWithPassword(ctx, email, password)
	if err != nil {
		return fmt.Errorf("player login: %w", err)
	}
	log.Printf("3. player logged in (expires in %d seconds)", playerToken.ExpiresIn)

	// ── 4. Fetch the player's own profile ───────────────────────────────────
	playerIAM := iam.New(playerSDK)
	me, err := playerIAM.Users().GetMy(ctx, &iam.UsersGetMyRequest{})
	if err != nil {
		return fmt.Errorf("get my profile: %w", err)
	}
	if me.UserId != user.UserId {
		return fmt.Errorf("get my profile: got user %s, want %s", me.UserId, user.UserId)
	}
	log.Printf("4. player profile: %s (%s)", me.UserId, me.DisplayName)

	// ── 5. Get token string from credentials ────────────────────────────────
	//
	// The wrapper maintains the token through the session lifetime. GetToken
	// returns the current access token string; refresh is automatic in the background.
	tokenStr, err := playerSDK.Credentials().GetToken(ctx)
	if err != nil {
		return fmt.Errorf("get token: %w", err)
	}
	if tokenStr == "" {
		return fmt.Errorf("5. token string is empty")
	}
	log.Printf("5. token retrieved (%d chars)", len(tokenStr))

	// ── 6. Log out ──────────────────────────────────────────────────────────
	//
	// The wrapper's Logout clears the session, revokes the token on the server,
	// and stops background refresh.
	if err := playerWrapper.OAuth2().Logout(ctx); err != nil {
		return fmt.Errorf("player logout: %w", err)
	}
	if _, err := playerSDK.Credentials().GetToken(ctx); err == nil {
		return fmt.Errorf("player token still present after logout")
	}
	log.Println("6. player logged out, local token cleared")

	// ── 7. The test user is deleted by the defer above ──────────────────────
	return nil
}

// deleteUser removes the test user created in step 2.
func deleteUser(ctx context.Context, adminIAM *iam.IamService, namespace, userID string) {
	err := adminIAM.Admin().Users().Delete(ctx, &iam.AdminUsersDeleteRequest{
		Namespace: namespace,
		UserId:    userID,
	})
	if err != nil {
		log.Printf("delete user %s: %v", userID, err)
		return
	}
	log.Printf("7. deleted user %s", userID)
}
