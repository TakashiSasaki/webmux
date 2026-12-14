# webmux

`webmux` is a complementary Web and social retrieval **MCP Router / Multiplexer** written in Go.

When an AI agent's built-in Web search (Google / Bing) returns shallow snippets, encounters HTTP 403 blocks, or cannot inspect X (Twitter) threads, image OCR, and Japanese real-time social reactions, `webmux` consolidates four specialized MCP backends (~21 underlying tools) into **3 unified high-level tools**, read-only metadata resources, and an embedded **`Skills over MCP` (`io.modelcontextprotocol/skills`, SEP-2640)** playbook.

## Architecture

```text
MCP Client (Claude / ChatGPT Tunnel / Gemini / Antigravity / Codex / Hermes)
        │  (STDIO or Stateless Streamable HTTP /mcp + Skills over MCP)
        ▼
    [ webmux ]
        ├──► SearXNG MCP          (127.0.0.1:8781/mcp)  Meta-web search & engine catalog
        ├──► Yahoo! Realtime MCP  (127.0.0.1:8799/mcp)  Recent Japanese X post search & post fallback
        ├──► X-Scraper MCP        (127.0.0.1:8782/mcp)  X tweets, unrolled threads, profiles, trends, OCR
        └──► Crawl4AI MCP         (127.0.0.1:8784/mcp)  Full Markdown, PDFs, screenshots, CSS/JSON extract
```

## Unified Tool Surface (3 Tools)

1. **`webmux_search`** — Multi-source discovery:
   - `scope="auto"` (default) automatically fans out **in parallel** to SearXNG and Yahoo! Realtime Search when a query contains Japanese text, `#hashtags`, or `@handles` (returning organic web results, real-time social posts, and deduplicated `discovered_sources` in one turn), while defaulting to SearXNG for English-only queries.
   - Also supports `scope="web"`, `"realtime"`, `"both"`, and `"x_trends"`.
   - Normalizes bare `"duckduckgo"` engine names to `"duckduckgo web"`.

2. **`webmux_read`** — Format-aware content reader:
   - Accepts a single `target` or batch `targets` containing Web/PDF URLs, X post URLs or numeric tweet IDs, X profile URLs or `@handles`, or 64-char hex Crawl4AI `document_id` tokens.
   - Unrolls X author threads by default (`detail="conversation"` adds top replies; `detail="post"` reads a single post) and **automatically falls back to Yahoo! Realtime Search (`get_realtime_post_detail`)** if primary X retrieval fails.
   - Combines X `read_user` profile + `read_user_timeline` recent posts in parallel for `@handle` targets.
   - Continues reading saved Crawl4AI `document_id` chunks without re-fetching over the network.

3. **`webmux_inspect`** — Visual capture, media, OCR & structured DOM extraction:
   - `mode="ocr"` (Tesseract OCR on X post images or any direct image URL), `"media"` (X post media URLs without arbitrary host filesystem writes), `"screenshot"`, `"pdf"`, `"selector"`, `"json"`, and `"html"`.

## Skills over MCP (`io.modelcontextprotocol/skills`, SEP-2640)

`webmux` declares `"io.modelcontextprotocol/skills": {"directoryRead": true}` in its server capabilities (`initialize` and `server/discover`) and implements:

- `skills/list` & `skills/get` (complete file manifests with `sha256:` digests and byte sizes)
- `resources/read` (`skill://webmux/SKILL.md`, `skill://webmux/references/backends.md`, plus `webmux://backends` and `webmux://engines`)
- `resources/directory/read` (`skill://webmux`, `skill://webmux/references`)

## MCP Server Icons

`webmux` implements the MCP `Implementation.Icons` (`serverInfo.icons`) specification across both `initialize` and `server/discover`:

- **Zero-config default (STDIO & localhost HTTP)**: Advertises embedded RFC 2397 `data:` URIs (`48x48` PNG first, scalable `favicon.svg` second) so any MCP client renders the `webmux` icon immediately without requiring an external web server.
- **Public HTTPS deployment (`-public-url` / `WEBMUX_PUBLIC_URL`)**: Sets `serverInfo.websiteUrl` and advertises cache-busted HTTPS icon URLs (`<public-url>/icons/icon-512.png?v=<hash>` and `<public-url>/favicon.svg?v=<hash>`), while also serving `/favicon.svg`, `/favicon.ico`, `/icons/*`, and `/server-icons.json` directly on its HTTP listener.
- **Custom override (`-server-icons-file` / `WEBMUX_SERVER_ICONS_FILE`)**: Loads an explicit `[]mcp.Icon` JSON array from disk.

## Configuration

| Flag | Environment Variable | Default |
| --- | --- | --- |
| `-http` | `WEBMUX_HTTP` | *(empty = STDIO transport)* |
| `-public-url` | `WEBMUX_PUBLIC_URL` | *(empty = embedded `data:` URI icons)* |
| `-server-icons-file` | `WEBMUX_SERVER_ICONS_FILE` | *(empty)* |
| `-searxng-url` | `WEBMUX_SEARXNG_URL` | `http://127.0.0.1:8781/mcp` |
| `-yahoo-realtime-url` | `WEBMUX_YAHOO_REALTIME_URL` | `http://127.0.0.1:8799/mcp` |
| `-x-scraper-url` | `WEBMUX_X_SCRAPER_URL` | `http://127.0.0.1:8782/mcp` |
| `-crawl4ai-url` | `WEBMUX_CRAWL4AI_URL` | `http://127.0.0.1:8784/mcp` |
| `-timeout` | — | `45s` |
| `-version` | — | Prints `v0.1.0+local.<short-sha>[.dirty]` |

## Build & Test

```bash
make build
./bin/webmux -version
make check
```
