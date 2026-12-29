# komp-family-mcp

An MCP server for [Komp](https://komp.family), the family screen for older relatives.
It reads the family feed and puts photos and messages on a Komp screen, using the
same API as the Komp app.

Komp has no public API: the endpoints come from the app and are described in
[docs/api.md](docs/api.md). Login, families, the feed, posting a message or a photo with a
caption, and deleting a story are confirmed against a real account.

## Tools

| Tool | What it does |
|---|---|
| `list_families` | The families on the account and their Komp screens (`frame_id`). |
| `get_feed` | The family feed, newest first: id, screen, type, text, author's first name and times. |
| `post_photo` | Put a photo on a screen, from an https URL or base64, with an optional caption. The photo is turned upright and sized like the app does (`crop`: `original`, `16:9`, `5:4`, `center`, `fit` or `none`; default `original` on screens that support it, else `center`). |
| `post_message` | Put a text message on a screen. |
| `delete_story` | Remove a photo or message. |

`family_id` and `frame_id` can be left out when the account has one family and one
Komp, or when `KOMP_FAMILY_ID` / `KOMP_FRAME_ID` are set. Stories stay for 48 hours
and show for 20 seconds at a time unless `hours_visible` / `display_seconds` are given.
`MCP_READ_ONLY=true` hides the three write tools.

## Settings

| Variable | |
|---|---|
| `KOMP_EMAIL`, `KOMP_PASSWORD` | The Komp app login (e-mail and password). |
| `KOMP_FAMILY_ID`, `KOMP_FRAME_ID` | Optional defaults. |
| `KOMP_ENVIRONMENT` | `production` (default) or `staging`. |
| `MCP_READ_ONLY` | `true` hides the write tools. |
| `MCP_AUTH_TOKEN` | Bearer token required on `/mcp`. |
| `CONFIG_TOKEN` | Token for `/config` and `/healthz?check=1`; defaults to `MCP_AUTH_TOKEN`. |
| `DATA_DIR` | Where settings saved through `/config` are kept (default `/data`). |
| `PORT`, `MCP_TRANSPORT`, `LOG_LEVEL` | `8080`, `http` (or `stdio`), `info`. |
| `OTEL_*` | Standard OpenTelemetry settings; tracing is off without an OTLP endpoint. |

Settings can also be entered on [mcp-gateway](https://github.com/Olsenius/mcp-gateway)'s
settings page. Environment variables always win. Tokens are kept in memory only.

## Running

The server runs behind mcp-gateway, which handles access. It follows the gateway's
upstream contract: `/mcp` (Streamable HTTP, stateless), `/healthz`,
`/healthz?check=1` and `/config`.

```sh
docker run -e MCP_AUTH_TOKEN=... -e KOMP_EMAIL=... -e KOMP_PASSWORD=... \
  -v komp-data:/data ghcr.io/olsenius/komp-family-mcp
```

## Development

```sh
gofmt -l . && go vet ./... && go vet -tags live ./... && go test -race ./...
```

Tests run against a fake Komp API with synthetic data. The live test is read-only
and logs only counts:

```sh
KOMP_EMAIL=... KOMP_PASSWORD=... go test -tags live -run Live -count=1 -v .
```

Photos given by URL must be https and are never fetched from loopback, private or
link-local addresses.
