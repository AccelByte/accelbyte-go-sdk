# Architecture

## Layers

| Layer | Path | What it is |
|---|---|---|
| Core | `core/` (`accelbyte`, `auth/`, `cache/`, `config/`, `http/`, `log/`, `scheduler/`, `ws/`, `wsutil/`) | HTTP and WebSocket primitives. Interfaces + default implementations. No service code. |
| Services | `services/<module>/` | 1:1 with AGS endpoints. Generated — never edit generated files. |
| Examples | `examples/<module>/<flow>/` | Runnable, handwritten end-to-end flows. |

Available services (26): achievement, ams, basic, challenge, chat, cloudsave, csm, dshub, gametelemetry, gdpr, group, iam, inventory, leaderboard, legal, lobby, loginqueue, matchmaking, platform, reporting, seasonpass, session, sessionhistory, social, ugc, watchdog. Handwritten wrappers (login lifecycle, login-queue polling, managed WS services) live in `wrappers/`; `wrappers/` is one Go module with a package per wrapped service: `iam`, `lobby`, `chat`, `dshub`, `watchdog`.

Each service is its own Go module and never imports another service, so you only download and build the services you require.

## Services share the client's auth state

All service clients built from the same `*accelbyte.Client` share its auth state. Services never depend on each other: Lobby just needs a client that already holds a token — how that token was obtained is up to you. See [authentication.md](authentication.md).

## Layer diagram

```
┌─────────────────────────────────────────┐
│  Wrapper layer (handwritten)             │  login + queue polling, managed WS, …
├─────────────────────────────────────────┤
│  Service layer (codegen)                │  services/<svc>/ (one module each)
├─────────────────────────────────────────┤
│  Core layer                             │  core/: Client, interfaces, defaults, ws, wsutil
└─────────────────────────────────────────┘
```

**Dependency rule:** core imports nothing from services or wrappers. Services import core only, never each other. Wrapper packages (one `wrappers` module) import core and any service, never examples or another wrapper package.
