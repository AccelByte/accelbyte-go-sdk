# Examples

Complete, runnable flows live in the `examples/` module:

| Example | Shows |
|---|---|
| [`examples/iam/login`](../examples/iam/login/main.go) | Manual IAM flows: client-credentials login, password login, profile fetch, logout |
| [`examples/iam/wrapper-login`](../examples/iam/wrapper-login/main.go) | Wrapper-based login: automatic token refresh, player password login, profile fetch, logout |
| [`examples/lobby/friends`](../examples/lobby/friends/main.go) | Two players connect to the Lobby WebSocket, send and accept a friend request |

Each example reads its settings from a `config.json` in its folder:

```bash
cd examples/lobby/friends
cp config.example.json config.json   # fill in base_url, namespace, client ids and secret
go run .
```

`config.json` holds a client secret and is gitignored — never commit it. The examples create throwaway test users and delete them at the end.

Examples are not tests: they need a live environment and credentials. See [configuration.md](configuration.md) for the SDK's own config loading.
