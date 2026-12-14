# webmux development guidelines

Follow `/data/AGENTS.md` and `/data/webmux/AGENTS.md` when working on this host.

- Default transport is STDIO (`webmux` with no `-http` flag and empty `WEBMUX_HTTP`); STDOUT must carry only MCP protocol messages, while operational logs go to STDERR.
- Pass `-http 127.0.0.1:<port>` (or `WEBMUX_HTTP`) to serve Streamable HTTP at `/mcp` and health status at `/healthz`.
- Stamp custom builds with SemVer 2.0.0 build metadata (`v0.1.0+local.<short-sha>[.dirty]`) via `make build` and verify `./bin/webmux -version`.
- Keep all host-specific backend addresses configurable via environment variables or CLI flags with `127.0.0.1` defaults; never commit secrets, tokens, or private tunnel IDs.
- Run `make check` (`gofmt`, `go vet`, `go test -race ./...`) before committing.
