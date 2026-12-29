# Working in komp-family-mcp

- Read the workspace AGENTS.md first when working from mcp-workspace.
- Go, single `main` package. Run `gofmt`, `go vet ./...`, `go vet -tags live ./...`,
  `go vet -tags livewrite ./...` and `go test -race ./...` before committing; CI runs the same.
- Tests use the fake API in `fake_test.go` with synthetic data. Values starting with `private-`
  must never appear in tool output, errors or spans; keep the `assertNoPrivate` checks.
- The live test (`-tags live`) is read-only and logs only counts. Never post, change or delete
  stories on a real account without the account owner's explicit request: they appear on a real
  person's screen. The write test (`-tags livewrite`, `task komp:live:write`) posts, checks and
  deletes, with a one-hour lifetime as a fallback; run it only on such a request.
- Never print or log e-mail, password, tokens, surnames, media URLs or serial numbers from the
  real API. Tool output may include family and screen names and authors' first names.
- Komp has no public API. docs/api.md records what the server relies on; mark what is confirmed
  and update it when behaviour changes. Derive new endpoints from the app bundle.
- Spans name Komp requests by route template. Never add ids, query strings, bodies or headers.
- Keep the server stateless over MCP. Only tokens are cached, in memory.
- Photo downloads must stay https-only and refuse private addresses (`image.go`).
