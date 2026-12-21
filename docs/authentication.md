# Authentication

## Login and tokens (IAM wrapper)

The `wrappers/iam` wrapper package (in the single `wrappers` module) simplifies session management: login, automatic refresh, and logout.

```go
import (
    wiam "github.com/AccelByte/accelbyte-go-sdk/wrappers/v2/iam"
)

w := wiam.New(client)
tok, err := w.OAuth2().LoginWithPassword(ctx, username, password)  // *accelbyte.TokenData
if err != nil {
    log.Fatal(err)
}
log.Printf("Logged in user %s; token expires in %d seconds", tok.UserID, tok.ExpiresIn)

// ... make authenticated calls; refresh is automatic ...

if err := w.OAuth2().Logout(ctx); err != nil {
    log.Fatal(err)
}
```

The wrapper automates token refresh in the background; callers need not poll. If a service call receives a 401, the SDK triggers a refresh via `TokenRejectionHandler` and retries. For multi-step flows, add a token listener: `client.Credentials().AddTokenListener(id, func(tok *accelbyte.TokenData) { ... })` (called with `nil` when the session ends).

## Manual login (client credentials)

The SDK does not store tokens by itself — hand the login response to the credential manager:

```go
import (
    "github.com/AccelByte/accelbyte-go-sdk/services/iam/v2"
)

svc := iam.New(client)

// Client-credentials login (backend service)
resp, err := svc.Oauth2().GrantToken(ctx, &iam.Oauth2GrantTokenRequest{
    GrantType: "client_credentials",
})
if err != nil {
    log.Fatal(err)
}
if resp.OK == nil { // resp.Accepted holds a login-queue ticket instead
    log.Fatal("login queued")
}
if err := client.Credentials().StoreToken(&accelbyte.TokenData{
    AccessToken: resp.OK.AccessToken,
    TokenType:   resp.OK.TokenType,
    ExpiresIn:   int(resp.OK.ExpiresIn),
    IssuedAt:    time.Now(),
}); err != nil {
    log.Fatal(err)
}

// Every call through this client now sends "Authorization: Bearer <token>"
roles, err := svc.Admin().Roles().List(ctx, &iam.AdminRolesListRequest{})
```
