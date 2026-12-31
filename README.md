# veiled.go

Official Go 1.23 Bot API v10 & Gateway v10 SDK for [Veiled](https://veiled.lol), with zero external dependencies and a drop-in `discordgo` compatibility transport.

[![CI](https://github.com/veiled-official/veiled.go/actions/workflows/ci.yml/badge.svg)](https://github.com/veiled-official/veiled.go/actions/workflows/ci.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/veiled-official/veiled.go.svg)](https://pkg.go.dev/github.com/veiled-official/veiled.go)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

## Features

- **Zero external dependencies** — built purely on Go 1.23 stdlib (`net/http`, `compress/zlib`, `crypto/ed25519`, `encoding/json`, `mime/multipart`, and a built-in RFC 6455 WebSocket client).
- **Full REST v10 coverage** — Users (`@me` + data-URI avatar), Guilds, Channels, Messages CRUD + multipart file uploads, Polls (create/voters/expire), Application Commands & Permissions v2, Members (`guilds.join`, `flags`, timeouts, bulk-ban, prune), Soundboard (CRUD + float volume + send), AutoMod CRUD, Audit Logs, Stage Instances, Webhooks CRUD + execute, Role Connections Metadata, and Monetization / Test Entitlements.
- **Automatic Rate Limit Handling** — Transparent `429 Retry-After` exponential/header backoff and URL-encoded `X-Audit-Log-Reason` support.
- **Raw Gateway v10 (`zlib-stream`)** — Persistent `zlib-stream` transport decompression, `HELLO`, `IDENTIFY`, `HEARTBEAT` / `HEARTBEAT_ACK`, `RESUME`, `REQUEST_GUILD_MEMBERS`, and `VOICE_STATE_UPDATE`.
- **Ed25519 Interaction Verification** — `VerifyInteractionSignature` and `VerifyInteractionRequest` for HTTP interaction webhooks.
- **Zero-Code-Change `discordgo` Compatibility** — `compat/discordgo` rewrites `discord.com/api/v10` → `api.veiled.lol/api/v10` and `cdn.discordapp.com` → `cdn.veiled.lol`.

## Installation

```bash
go get github.com/veiled-official/veiled.go
```

## Quick Start

```go
package main

import (
	"context"
	"encoding/json"
	"log"

	veiled "github.com/veiled-official/veiled.go"
)

func main() {
	ctx := context.Background()
	client := veiled.NewClient("YOUR_BOT_TOKEN")

	me, err := client.GetCurrentUser(ctx)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("Logged in as %s (%s)", me.Username, me.ID)

	gw := veiled.NewGatewayClient(veiled.GatewayConfig{
		Token:   "YOUR_BOT_TOKEN",
		Intents: veiled.IntentGuilds | veiled.IntentGuildMessages | veiled.IntentMessageContent,
		OnDispatch: func(event string, data json.RawMessage) {
			log.Printf("event=%s", event)
		},
	})
	if err := gw.Connect(ctx); err != nil {
		log.Fatal(err)
	}
	defer gw.Close()
}
```

## Zero-Code-Change `discordgo` Migration

```go
import (
	"net/http"

	vcompat "github.com/veiled-official/veiled.go/compat/discordgo"
)

// Wrap any existing *http.Client (e.g. discordgo.Session.Client):
session.Client = vcompat.PatchHTTPClient(session.Client, "", "")

// Or get endpoint overrides + RoundTripper directly:
cfg := vcompat.PatchEndpoints("https://api.veiled.lol/api/v10", "wss://gateway.veiled.lol/?v=10&encoding=json&compress=zlib-stream")
httpClient := &http.Client{Transport: cfg.Transport}
```

## Reference Bot

See [examples/reference-bot/main.go](examples/reference-bot/main.go) for a complete runnable bot with REST v10, Gateway v10 (`zlib-stream`), slash command registration, and Ed25519 webhook verification.

## Testing

```bash
go vet ./...
go build ./...
go test -v -race ./...
```

## License

MIT — see [LICENSE](LICENSE).
