// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package iam

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	accelbyte "github.com/AccelByte/accelbyte-go-sdk/core/v2"
)

// queueServer simulates IAM v4 token and token/exchange (202 ticket, then 200), the login-queue ticket
// endpoints (ticketAuth) and the JWKS endpoint.
type queueServer struct {
	mu sync.Mutex

	positions []int  // position returned by each ticket refresh, in order
	token     string // access token returned on the final 200
	tokenErr  int    // when non-zero, the 200 is replaced by this status

	log        []string // "METHOD path auth grant_type"
	refreshes  int
	cancelled  chan string
	ticketAuth []string
}

func (q *queueServer) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q.mu.Lock()
		defer q.mu.Unlock()
		_ = r.ParseForm()
		q.log = append(q.log, fmt.Sprintf("%s %s grant=%s", r.Method, r.URL.Path, r.PostForm.Get("grant_type")))
		switch {
		case r.Method == "POST" && r.URL.Path == "/iam/v4/oauth/token" && r.PostForm.Get("grant_type") == "password":
			w.WriteHeader(202)
			_, _ = w.Write([]byte(`{"ticket":"tk-1","position":3,"estimatedWaitingTimeInSeconds":30,"playerPollingTimeInSeconds":2,"reconnectExpiredAt":1900000000}`))
		case r.Method == "POST" && r.URL.Path == "/iam/v4/oauth/token/exchange":
			w.WriteHeader(202)
			_, _ = w.Write([]byte(`{"ticket":"tk-1","position":3,"estimatedWaitingTimeInSeconds":30,"playerPollingTimeInSeconds":2,"reconnectExpiredAt":1900000000}`))
		case r.Method == "GET" && r.URL.Path == "/login-queue/v1/namespaces/game/ticket":
			q.ticketAuth = append(q.ticketAuth, r.Header.Get("Authorization"))
			pos := 0
			if q.refreshes < len(q.positions) {
				pos = q.positions[q.refreshes]
			}
			q.refreshes++
			_, _ = fmt.Fprintf(w, `{"position":%d,"estimatedWaitingTimeInSeconds":%d,"playerPollingTimeInSeconds":1,"reconnectExpiredAt":1900000000}`, pos, pos*10)
		case r.Method == "DELETE" && r.URL.Path == "/login-queue/v1/namespaces/game/ticket":
			q.ticketAuth = append(q.ticketAuth, r.Header.Get("Authorization"))
			w.WriteHeader(204)
			if q.cancelled != nil {
				q.cancelled <- r.Header.Get("Authorization")
			}
		case r.Method == "POST" && r.URL.Path == "/iam/v4/oauth/token" && r.PostForm.Get("grant_type") == ticketGrantType:
			if r.PostForm.Get("login_queue_ticket") != "tk-1" {
				w.WriteHeader(400)
				return
			}
			if q.tokenErr != 0 {
				w.WriteHeader(q.tokenErr)
				_, _ = w.Write([]byte(`{"errorCode":10000,"errorMessage":"nope"}`))
				return
			}
			_, _ = fmt.Fprintf(w, `{"access_token":%q,"refresh_token":"rt-q","expires_in":3600,"namespace":"game","token_type":"Bearer","user_id":"u1"}`, q.token)
		default:
			w.WriteHeader(404)
		}
	})
}

func newQueueWrapper(t *testing.T, q *queueServer, opts ...Option) (*OAuth2Wrapper, *accelbyte.Client) {
	t.Helper()
	srv := httptest.NewServer(q.handler())
	t.Cleanup(srv.Close)
	c := accelbyte.NewClient(
		accelbyte.WithBaseURL(srv.URL), accelbyte.WithClientID("cid"), accelbyte.WithClientSecret("sec"),
		accelbyte.WithNamespace("game"),
		accelbyte.WithServerTimeClock(accelbyte.NoOpServerTimeClock{}),
	)
	w := New(c, append([]Option{WithJWTValidation(false)}, opts...)...).OAuth2()
	w.sleep = func(ctx context.Context, d time.Duration) error { return ctx.Err() } // no real waiting
	return w, c
}

func TestLoginQueuePollsThenExchangesTicket(t *testing.T) {
	q := &queueServer{positions: []int{2, 1, 0}, token: "access-queue"}
	var updates []QueueUpdate
	w, c := newQueueWrapper(t, q, WithQueueUpdate(func(u QueueUpdate) { updates = append(updates, u) }))

	tok, err := w.LoginWithPassword(context.Background(), "bob", "pw")
	if err != nil {
		t.Fatal(err)
	}
	if tok.AccessToken != "access-queue" || tok.RefreshToken != "rt-q" || tok.UserID != "u1" {
		t.Fatalf("token = %+v", tok)
	}
	if got, _ := c.Credentials().GetToken(context.Background()); got != "access-queue" {
		t.Fatalf("stored token = %q", got)
	}
	// 202 issue + three polls
	var pos []int
	for _, u := range updates {
		pos = append(pos, u.Position)
	}
	if fmt.Sprint(pos) != "[3 2 1 0]" {
		t.Fatalf("queue updates = %v", pos)
	}
	if updates[0].EstimatedWait != 30*time.Second || updates[0].ReconnectExpiry.IsZero() {
		t.Fatalf("first update = %+v", updates[0])
	}
	// ticketAuth: the ticket id is the bearer, never a session token
	for _, a := range q.ticketAuth {
		if a != "Bearer tk-1" {
			t.Fatalf("ticket call Authorization = %q", a)
		}
	}
	last := q.log[len(q.log)-1]
	if !strings.Contains(last, "POST /iam/v4/oauth/token grant="+ticketGrantType) {
		t.Fatalf("last call = %q", last)
	}
}

func TestLoginQueueV3FlowPollsThenExchangesTicket(t *testing.T) {
	q := &queueServer{positions: []int{1, 0}, token: "access-queue"}
	w, c := newQueueWrapper(t, q)
	// the exchange operation is user-authenticated: it needs a session token to call with
	if err := c.Credentials().StoreToken(&accelbyte.TokenData{AccessToken: "session", ExpiresIn: 3600, IssuedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}

	tok, err := w.ExchangeToken(context.Background(), "code-1")
	if err != nil {
		t.Fatal(err)
	}
	if tok.AccessToken != "access-queue" || tok.RefreshToken != "rt-q" {
		t.Fatalf("token = %+v", tok)
	}
	if got, _ := c.Credentials().GetToken(context.Background()); got != "access-queue" {
		t.Fatalf("stored token = %q", got)
	}
	if q.log[0] != "POST /iam/v4/oauth/token/exchange grant=" {
		t.Fatalf("first call = %q", q.log[0])
	}
	if last := q.log[len(q.log)-1]; !strings.Contains(last, "POST /iam/v4/oauth/token grant="+ticketGrantType) {
		t.Fatalf("last call = %q", last)
	}
}

func TestLoginQueueSilentWithoutCallback(t *testing.T) {
	q := &queueServer{positions: []int{0}, token: "a"}
	w, _ := newQueueWrapper(t, q)
	if _, err := w.LoginWithPassword(context.Background(), "u", "p"); err != nil {
		t.Fatal(err)
	}
}

func TestLoginQueueCancelDeletesTicket(t *testing.T) {
	q := &queueServer{positions: []int{5, 5, 5}, cancelled: make(chan string, 1)}
	w, _ := newQueueWrapper(t, q)
	ctx, cancel := context.WithCancel(context.Background())
	polls := 0
	w.sleep = func(ctx context.Context, d time.Duration) error {
		polls++
		if polls == 2 {
			cancel()
		}
		return ctx.Err()
	}
	_, err := w.LoginWithPassword(ctx, "u", "p")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	select {
	case auth := <-q.cancelled:
		if auth != "Bearer tk-1" {
			t.Fatalf("DELETE Authorization = %q", auth)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("ticket was not cancelled with DELETE")
	}
	if _, gerr := w.creds.GetToken(context.Background()); gerr == nil {
		t.Fatal("no token may be stored after a cancelled queue wait")
	}
}

func TestLoginQueueExchangeErrorSurfaces(t *testing.T) {
	q := &queueServer{positions: []int{0}, tokenErr: 403}
	w, _ := newQueueWrapper(t, q)
	_, err := w.LoginWithPassword(context.Background(), "u", "p")
	var e *accelbyte.Error
	if !errors.As(err, &e) || e.Response == nil || e.Response.StatusCode != 403 {
		t.Fatalf("err = %v", err)
	}
}

func TestLoginQueueEmptyTicketIsErrLoginQueue(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(202)
		_, _ = w.Write([]byte(`{"position":1}`))
	}))
	defer srv.Close()
	c := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL), accelbyte.WithClientID("c"),
		accelbyte.WithServerTimeClock(accelbyte.NoOpServerTimeClock{}))
	_, err := New(c, WithJWTValidation(false)).OAuth2().LoginClient(context.Background())
	if !errors.Is(err, ErrLoginQueue) {
		t.Fatalf("err = %v", err)
	}
}

// --- JWT validation on login (Porting §19) ---

type jwtFixture struct {
	key *rsa.PrivateKey
}

func (f jwtFixture) jwks() string {
	pub := f.key.PublicKey
	b, _ := json.Marshal(map[string]any{"keys": []any{map[string]any{
		"kty": "RSA", "use": "sig", "kid": "k1",
		"n": base64.RawURLEncoding.EncodeToString(pub.N.Bytes()),
		"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(pub.E)).Bytes()),
	}}})
	return string(b)
}

func (f jwtFixture) token(t *testing.T, key *rsa.PrivateKey, exp time.Time) string {
	t.Helper()
	enc := func(v any) string { b, _ := json.Marshal(v); return base64.RawURLEncoding.EncodeToString(b) }
	msg := enc(map[string]string{"alg": "RS256", "kid": "k1"}) + "." + enc(map[string]any{"sub": "u", "exp": exp.Unix(), "iat": time.Now().Unix()})
	h := sha256.Sum256([]byte(msg))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, h[:])
	if err != nil {
		t.Fatal(err)
	}
	return msg + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func jwtServer(t *testing.T, f jwtFixture, access string, jwksHits *int) *httptest.Server {
	t.Helper()
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/iam/v3/oauth/jwks":
			mu.Lock()
			*jwksHits++
			mu.Unlock()
			_, _ = w.Write([]byte(f.jwks()))
		case "/iam/v4/oauth/token":
			_, _ = fmt.Fprintf(w, `{"access_token":%q,"refresh_token":"rt","expires_in":3600,"namespace":"game","token_type":"Bearer"}`, access)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func newJWTClient(srv *httptest.Server) *accelbyte.Client {
	return accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL), accelbyte.WithClientID("c"), accelbyte.WithClientSecret("s"),
		accelbyte.WithServerTimeClock(accelbyte.NoOpServerTimeClock{}))
}

func TestLoginValidatesJWTBeforeStore(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	f := jwtFixture{key}
	hits := 0

	good := f.token(t, key, time.Now().Add(time.Hour))
	c := newJWTClient(jwtServer(t, f, good, &hits))
	w := New(c).OAuth2() // validation on by default
	if _, err := w.LoginWithPassword(context.Background(), "u", "p"); err != nil {
		t.Fatalf("valid RS256 token rejected: %v", err)
	}
	if _, err := w.LoginClient(context.Background()); err != nil || hits != 1 {
		t.Fatalf("JWKS must be fetched once and cached for the process: hits=%d err=%v", hits, err)
	}

	// signed with another key: SignatureMismatch, nothing stored
	other, _ := rsa.GenerateKey(rand.Reader, 2048)
	bad := f.token(t, other, time.Now().Add(time.Hour))
	c2 := newJWTClient(jwtServer(t, f, bad, &hits))
	if _, err := New(c2).OAuth2().LoginWithPassword(context.Background(), "u", "p"); err == nil {
		t.Fatal("token with a bad signature must be rejected")
	}
	if _, gerr := c2.Credentials().GetToken(context.Background()); gerr == nil {
		t.Fatal("rejected token must not be stored")
	}

	// opt-out: an opaque token is accepted
	c3 := newJWTClient(jwtServer(t, f, "opaque", &hits))
	if _, err := New(c3, WithJWTValidation(false)).OAuth2().LoginWithPassword(context.Background(), "u", "p"); err != nil {
		t.Fatalf("validation off: %v", err)
	}
}

func TestJWKSFetchGoesThroughDispatch(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	f := jwtFixture{key}
	hits := 0
	access := f.token(t, key, time.Now().Add(time.Hour))
	srv := jwtServer(t, f, access, &hits)

	var mu sync.Mutex
	var jwksUA, jwksAuth string
	var jwksSeen bool
	c := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL), accelbyte.WithClientID("c"), accelbyte.WithClientSecret("s"),
		accelbyte.WithAppName("jwks-test"),
		accelbyte.WithServerTimeClock(accelbyte.NoOpServerTimeClock{}),
		accelbyte.WithPreSendHook(func(r *http.Request) {
			if r.URL.Path == "/iam/v3/oauth/jwks" {
				mu.Lock()
				jwksSeen, jwksUA, jwksAuth = true, r.Header.Get("User-Agent"), r.Header.Get("Authorization")
				mu.Unlock()
			}
		}))
	if _, err := New(c).OAuth2().LoginWithPassword(context.Background(), "u", "p"); err != nil {
		t.Fatalf("login: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !jwksSeen {
		t.Fatal("JWKS fetch bypassed Dispatch: pre-send hook never saw it")
	}
	if jwksUA != accelbyte.UserAgent() {
		t.Errorf("JWKS User-Agent = %q, want %q", jwksUA, accelbyte.UserAgent())
	}
	if jwksAuth != "" {
		t.Errorf("JWKS request must be unauthenticated, got Authorization %q", jwksAuth)
	}
}
