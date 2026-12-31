# Changelog

All notable changes to `veiled.go` are documented in this file.

## [0.2.0] - 2026-12-31

### Added
- Full Go 1.23 REST v10 `Client` covering Users (`@me` + data-URI avatar), Guilds, Channels, Messages CRUD + multipart uploads, Polls (create/voters/expire), Application Commands & Permissions v2, Members (`guilds.join`, `flags`, timeouts, bulk-ban, prune), Soundboard CRUD + float volume + send, AutoMod CRUD, Audit Logs, Stage Instances, Webhooks CRUD + execute, Role Connections Metadata, and Monetization / Test Entitlements.
- Automatic `429 Retry-After` backoff and URL-encoded `X-Audit-Log-Reason` request options.
- Zero-dependency RFC 6455 WebSocket client (`ws.go`) and raw Gateway v10 client (`gateway.go`) with persistent `zlib-stream` decompression, `HELLO`, `IDENTIFY`, `HEARTBEAT`/`HEARTBEAT_ACK`, `RESUME`, `REQUEST_GUILD_MEMBERS`, and `VOICE_STATE_UPDATE`.
- Ed25519 interaction signature verification (`ed25519.go`).
- Zero-code-change `discordgo` compatibility helper (`compat/discordgo`).
- Runnable open-source reference bot (`examples/reference-bot/main.go`).
- Comprehensive in-process HTTP + WebSocket `zlib-stream` conformance test suite.
- GitHub Actions CI, GitHub Pages guide deployment, and release workflows.

## [0.1.0] - 2026-12-31

### Added
- Initial minimal REST session scaffold (`veiled.New`).
