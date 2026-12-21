# Configuration

`base_url` and any `service_urls` override must be `https` (`wss` for WebSocket); plain `http`/`ws` is a `ConfigError` for every host, `localhost` included. The one plain-`ws` target is the AMS watchdog (default `ws://localhost:5555/watchdog`, `AMS_WATCHDOG_URL`, `WithUrl`).

To load settings from files instead, put `accelbyte_sdk_config.json` and `accelbyte_sdk_oauth.json` in the working directory (or `~/.accelbyte`) and call `config.NewClientFromFiles()`. `AB_*` env vars and `-AB*` args override the files. Load errors come back as `ConfigError: ...`:

```go
import "github.com/AccelByte/accelbyte-go-sdk/core/v2/config"

client, err := config.NewClientFromFiles() // reads ./accelbyte_sdk_config.json, then ~/.accelbyte
if err != nil {
    log.Fatal(err) // e.g. "ConfigError: base_url is required"
}
// client already has a credential manager; token refresh runs in the background.
```
