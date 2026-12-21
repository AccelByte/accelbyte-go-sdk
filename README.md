# AccelByte Go SDK v2

Pure Go SDK for AccelByte Game Services (AGS). Multi-module (core plus one module per service), zero engine dependency — requires Go 1.24+.

## What this is

Modular SDK: `core/` holds the HTTP and WebSocket primitives and `*accelbyte.Client`. Each AGS service is its own `services/<svc>/` module (generated, 26 today). `wrappers/` holds handwritten login lifecycle and managed WebSocket services. Services import core only, never each other, so you build only the services you use. Details: [docs/architecture.md](docs/architecture.md).

## Requirements

- Go 1.24+ (with an older `go` command and the default `GOTOOLCHAIN=auto`, Go downloads the 1.24 toolchain on first use)
- `nhooyr.io/websocket` v1.8.x (WebSocket transport — added automatically via `go get`)

## Install

```bash
go get github.com/AccelByte/accelbyte-go-sdk/core/v2
go get github.com/AccelByte/accelbyte-go-sdk/wrappers/v2         # login wrapper (wrappers/iam), managed WebSocket services
go get github.com/AccelByte/accelbyte-go-sdk/services/<svc>/v2   # e.g. services/iam/v2
```

### Using a local clone

The modules pin each other at `v2.0.0` and the committed `go.mod` files have no `replace` lines. To build against a local clone, run `scripts/gen-go-work.sh` inside it (it writes a `go.work` that replaces every pinned module with the local tree), or add the same `go.work` or `replace` directives to your own project for every module you import, directly or indirectly (the login wrapper also needs `iam` and `loginqueue`).

## Quick start

### Create the SDK

One `*accelbyte.Client` = one identity (a backend service or one player). `NewClient` fills in defaults for every executor you don't set; swap in richer implementations with `With*` options.

`NewClient` installs an in-memory credential manager with automatic token refresh. Pass `WithCredentialManager` only to customise token storage or the scheduler.

```go
import (
    accelbyte "github.com/AccelByte/accelbyte-go-sdk/core/v2"
    "github.com/AccelByte/accelbyte-go-sdk/core/v2/auth"
    sdklog "github.com/AccelByte/accelbyte-go-sdk/core/v2/log"
    "github.com/AccelByte/accelbyte-go-sdk/core/v2/scheduler"
)

client := accelbyte.NewClient(
    accelbyte.WithBaseURL("https://<your-env>.accelbyte.io"),
    accelbyte.WithNamespace("mygame"),
    accelbyte.WithClientID("my-client-id"),
    accelbyte.WithClientSecret("my-secret"), // omit for a public (player) client
    // Optional: customise token storage or the refresh scheduler (the default already refreshes).
    accelbyte.WithCredentialManager(auth.NewDefaultCredentialManager(scheduler.NewDefaultScheduler(), nil, nil)),
    // Optional. ConsoleLogger logs every level (no level filter yet);
    // for production, bring your own Logger with level filtering.
    accelbyte.WithLogger(sdklog.NewConsoleLogger()),
)
```

Settings can also come from JSON files and `AB_*` env vars; see [docs/configuration.md](docs/configuration.md).

### Log in

Log in with the IAM wrapper (`wrappers/iam`). Token refresh is automatic; callers need not poll.

```go
import (
    "context"
    "log"

    wiam "github.com/AccelByte/accelbyte-go-sdk/wrappers/v2/iam"
)

ctx := context.Background()
w := wiam.New(client)
tok, err := w.OAuth2().LoginWithPassword(ctx, username, password) // *accelbyte.TokenData
if err != nil {
    log.Fatal(err)
}
```

Logout, token listeners, and the manual client-credentials flow: [docs/authentication.md](docs/authentication.md).

### Call a service

Services are constructed from the client (flat: `iam.New(client)`, `lobby.NewLobbyWsService(client, conn)`). Every call through the client sends the token from the login above.

```go
import (
    "github.com/AccelByte/accelbyte-go-sdk/services/iam/v2"
)

svc := iam.New(client)
roles, err := svc.Admin().Roles().List(ctx, &iam.AdminRolesListRequest{})
```

Go has no nullable value types, so optional request fields are pointers (`*string`, `*int64`, ...): `nil` means "not set". Go cannot take the address of a literal, so use `accelbyte.Ptr` to set one inline:

```go
req := &lobby.AdminFriendsListRequest{Namespace: ns, UserId: uid, Limit: accelbyte.Ptr(int64(20))}
```

From Go 1.26 the built-in `new(int64(20))` does the same; `accelbyte.Ptr` stays for older Go versions.

## Examples

Runnable, end-to-end flows live in the [`examples/`](examples/) module. Setup and details: [docs/examples.md](docs/examples.md).

- [`examples/iam/login`](examples/iam/login/main.go) — manual IAM flows: client-credentials login, password login, profile fetch, logout
- [`examples/iam/wrapper-login`](examples/iam/wrapper-login/main.go) — wrapper login: automatic token refresh, player password login, profile fetch, logout
- [`examples/lobby/friends`](examples/lobby/friends/main.go) — two players connect to the Lobby WebSocket, send and accept a friend request

## Where to read next

- [docs/configuration.md](docs/configuration.md) — config files, `AB_*` env vars, `-AB*` args, base URL rules
- [docs/authentication.md](docs/authentication.md) — IAM wrapper login and refresh, token listeners, logout, manual client-credentials grant
- [docs/architecture.md](docs/architecture.md) — layers, service list, module graph, dependency rule
- [docs/examples.md](docs/examples.md) — running the examples and their `config.json` files

## Build and test

```bash
scripts/gen-go-work.sh   # generates the gitignored go.work
scripts/gate.sh          # build + vet every module
cd core && go test ./...
```

Tests are offline. Flows that need a live environment are examples, not tests (see [docs/examples.md](docs/examples.md)).

## Codegen

`services/` is generated from the AGS OpenAPI and WebSocket specs. Generated files start with `// Code generated by accelbyte-codegen. DO NOT EDIT.` and are never edited by hand. Handwritten files in `services/` (tests) have no header and are never touched by codegen. Steps: [docs/architecture.md](docs/architecture.md).

## License

Copyright (c) 2026 AccelByte, Inc. Licensed under the MIT License. See [LICENSE.md](LICENSE.md).
