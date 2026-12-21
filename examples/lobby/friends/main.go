// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

// Command friends walks through a full Lobby friend flow, step by step:
//
//  1. log in as a confidential (admin) IAM client
//  2. create two throwaway test users, A and B
//  3. log both users in with a public IAM client
//  4. connect both users to the Lobby WebSocket
//  5. A sends B a friend request, B gets a notification
//  6. B accepts, A gets a notification
//  7. check the friendship status
//  8. disconnect, log out, delete the test users
//
// Setup: copy config.example.json to config.json in this folder and fill it in.
// config.json holds a client secret and is gitignored — never commit it.
//
//	base_url             your AGS environment, e.g. https://<your-env>.accelbyte.io
//	namespace            game namespace
//	admin_client_id      confidential IAM client; needs permission to create and delete users
//	admin_client_secret  secret of that confidential client
//	client_id            public IAM client the players log in with (no secret)
//
// Run it from this folder:
//
//	cd services/lobby/example/friends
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
	"github.com/AccelByte/accelbyte-go-sdk/services/lobby/v2"
	"github.com/AccelByte/accelbyte-go-sdk/core/v2/ws"
	"github.com/AccelByte/accelbyte-go-sdk/core/v2/wsutil"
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
	baseURL := cfg.BaseURL
	namespace := cfg.Namespace
	adminClientID := cfg.AdminClientID
	adminClientSecret := cfg.AdminClientSecret
	clientID := cfg.ClientID

	// ── 1. Admin client: log in with client credentials ─────────────────────
	//
	// One *accelbyte.Client = one identity. The admin client uses a
	// confidential IAM client (id + secret) and the client_credentials grant.
	adminSDK := accelbyte.NewClient(
		accelbyte.WithBaseURL(baseURL),
		accelbyte.WithNamespace(namespace),
		accelbyte.WithClientID(adminClientID),
		accelbyte.WithClientSecret(adminClientSecret),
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

	// ── 2. Create two test users ────────────────────────────────────────────
	suffix := time.Now().UnixMilli()
	password := "Passw0rd!"

	emailA := fmt.Sprintf("sdklobby_a_%d@example.com", suffix)
	userA, err := adminIAM.Users().CreateTest(ctx, &iam.UsersCreateTestRequest{
		Namespace: namespace,
		Body: &iammodels.AccountCreateTestUserRequest{
			AuthType:     "EMAILPASSWD",
			Country:      "US",
			DateOfBirth:  "1990-01-01",
			DisplayName:  fmt.Sprintf("SDKLobbyA%d", suffix),
			Username:     fmt.Sprintf("sdklobbya%d", suffix),
			EmailAddress: emailA,
			Password:     password,
			Verified:     true,
		},
	})
	if err != nil {
		return fmt.Errorf("create user A: %w", err)
	}
	// Delete the test users when we are done, even if a later step fails.
	defer deleteUser(adminIAM, namespace, userA.UserId)

	emailB := fmt.Sprintf("sdklobby_b_%d@example.com", suffix)
	userB, err := adminIAM.Users().CreateTest(ctx, &iam.UsersCreateTestRequest{
		Namespace: namespace,
		Body: &iammodels.AccountCreateTestUserRequest{
			AuthType:     "EMAILPASSWD",
			Country:      "US",
			DateOfBirth:  "1990-01-01",
			DisplayName:  fmt.Sprintf("SDKLobbyB%d", suffix),
			Username:     fmt.Sprintf("sdklobbyb%d", suffix),
			EmailAddress: emailB,
			Password:     password,
			Verified:     true,
		},
	})
	if err != nil {
		return fmt.Errorf("create user B: %w", err)
	}
	defer deleteUser(adminIAM, namespace, userB.UserId)
	log.Printf("2. created user A=%s, user B=%s", userA.UserId, userB.UserId)

	// ── 3. Player clients: log in with username + password ──────────────────
	//
	// Each player gets their own *accelbyte.Client, built with the public IAM
	// client (no secret) and the password grant.
	sdkA := accelbyte.NewClient(
		accelbyte.WithBaseURL(baseURL),
		accelbyte.WithNamespace(namespace),
		accelbyte.WithClientID(clientID),
		accelbyte.WithCredentialManager(auth.NewDefaultCredentialManager(nil, nil, nil)),
	)
	iamA := iam.New(sdkA)
	tokenA, err := iamA.Oauth2().GrantTokenV3(ctx, &iam.Oauth2GrantTokenV3Request{
		GrantType: "password",
		Username:  &emailA,
		Password:  &password,
	})
	if err != nil {
		return fmt.Errorf("user A login: %w", err)
	}
	if err := sdkA.Credentials().StoreToken(toTokenData(tokenA)); err != nil {
		return fmt.Errorf("user A store token: %w", err)
	}

	sdkB := accelbyte.NewClient(
		accelbyte.WithBaseURL(baseURL),
		accelbyte.WithNamespace(namespace),
		accelbyte.WithClientID(clientID),
		accelbyte.WithCredentialManager(auth.NewDefaultCredentialManager(nil, nil, nil)),
	)
	iamB := iam.New(sdkB)
	tokenB, err := iamB.Oauth2().GrantTokenV3(ctx, &iam.Oauth2GrantTokenV3Request{
		GrantType: "password",
		Username:  &emailB,
		Password:  &password,
	})
	if err != nil {
		return fmt.Errorf("user B login: %w", err)
	}
	if err := sdkB.Credentials().StoreToken(toTokenData(tokenB)); err != nil {
		return fmt.Errorf("user B store token: %w", err)
	}
	log.Println("3. user A and user B logged in")

	// ── 4. Connect both players to the Lobby WebSocket ──────────────────────
	//
	// Subscribe to OnConnectNotif BEFORE Connect: the server sends it right
	// after the handshake, and it tells you the connection is ready to use.
	lobbyA := lobby.NewLobbyWsService(sdkA, ws.NewDefaultWebSocketConnection())
	connectedA := make(chan struct{}, 1)
	lobbyA.OnConnectNotif.Subscribe("example", func(e wsutil.Expected[*lobby.ConnectNotif]) {
		if e.Err == nil {
			select {
			case connectedA <- struct{}{}:
			default: // already signalled; never block the dispatch goroutine
			}
		}
	})
	if err := lobbyA.Connect(ctx); err != nil {
		return fmt.Errorf("user A lobby connect: %w", err)
	}
	defer lobbyA.Close(context.Background())
	select {
	case <-connectedA:
	case <-time.After(10 * time.Second):
		return fmt.Errorf("user A: no connectNotif within 10s")
	}

	lobbyB := lobby.NewLobbyWsService(sdkB, ws.NewDefaultWebSocketConnection())
	connectedB := make(chan struct{}, 1)
	lobbyB.OnConnectNotif.Subscribe("example", func(e wsutil.Expected[*lobby.ConnectNotif]) {
		if e.Err == nil {
			select {
			case connectedB <- struct{}{}:
			default:
			}
		}
	})
	if err := lobbyB.Connect(ctx); err != nil {
		return fmt.Errorf("user B lobby connect: %w", err)
	}
	defer lobbyB.Close(context.Background())
	select {
	case <-connectedB:
	case <-time.After(10 * time.Second):
		return fmt.Errorf("user B: no connectNotif within 10s")
	}
	log.Printf("4. lobby connected: A session=%s, B session=%s", lobbyA.SessionID(), lobbyB.SessionID())

	// ── 5. A sends B a friend request ───────────────────────────────────────
	//
	// B subscribes first, so the notification cannot arrive before anyone
	// is listening.
	friendRequestReceived := make(chan *lobby.RequestFriendsNotif, 1)
	lobbyB.OnRequestFriendsNotif.Subscribe("example", func(e wsutil.Expected[*lobby.RequestFriendsNotif]) {
		if e.Err != nil {
			log.Printf("user B: bad requestFriendsNotif: %v", e.Err)
			return
		}
		select {
		case friendRequestReceived <- e.Value:
		default:
		}
	})

	if _, err := lobbyA.RequestFriends(ctx, &lobby.RequestFriendsRequest{FriendId: &userB.UserId}); err != nil {
		return fmt.Errorf("user A request friend: %w", err)
	}

	select {
	case n := <-friendRequestReceived:
		log.Printf("5. user B got a friend request from %s", n.FriendId)
	case <-time.After(10 * time.Second):
		return fmt.Errorf("user B: no requestFriendsNotif within 10s")
	}

	// ── 6. B accepts, A is notified ─────────────────────────────────────────
	friendRequestAccepted := make(chan *lobby.AcceptFriendsNotif, 1)
	lobbyA.OnAcceptFriendsNotif.Subscribe("example", func(e wsutil.Expected[*lobby.AcceptFriendsNotif]) {
		if e.Err != nil {
			log.Printf("user A: bad acceptFriendsNotif: %v", e.Err)
			return
		}
		select {
		case friendRequestAccepted <- e.Value:
		default:
		}
	})

	if _, err := lobbyB.AcceptFriends(ctx, &lobby.AcceptFriendsRequest{FriendId: &userA.UserId}); err != nil {
		return fmt.Errorf("user B accept friend: %w", err)
	}

	select {
	case n := <-friendRequestAccepted:
		log.Printf("6. user A: friend request accepted by %s", n.FriendId)
	case <-time.After(10 * time.Second):
		return fmt.Errorf("user A: no acceptFriendsNotif within 10s")
	}

	// ── 7. Check the friendship status ──────────────────────────────────────
	//
	// FriendshipStatus: "0" not friends, "1" outgoing request, "2" incoming
	// request, "3" friends.
	status, err := lobbyA.GetFriendshipStatus(ctx, &lobby.GetFriendshipStatusRequest{FriendId: &userB.UserId})
	if err != nil {
		return fmt.Errorf("get friendship status: %w", err)
	}
	log.Printf("7. friendship status A->B: %s", status.FriendshipStatus)

	// ── 8. Log out ──────────────────────────────────────────────────────────
	//
	// Lobby connections close and the test users are deleted by the defers above.
	if err := iamA.Oauth2().Logout(ctx, &iam.Oauth2LogoutRequest{}); err != nil {
		log.Printf("user A logout: %v", err)
	}
	if err := iamB.Oauth2().Logout(ctx, &iam.Oauth2LogoutRequest{}); err != nil {
		log.Printf("user B logout: %v", err)
	}
	log.Println("8. users logged out")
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

// deleteUser removes a test user created in step 2.
func deleteUser(adminIAM *iam.IamService, namespace, userID string) {
	err := adminIAM.Admin().Users().Delete(context.Background(), &iam.AdminUsersDeleteRequest{
		Namespace: namespace,
		UserId:    userID,
	})
	if err != nil {
		log.Printf("delete user %s: %v", userID, err)
		return
	}
	log.Printf("deleted user %s", userID)
}
