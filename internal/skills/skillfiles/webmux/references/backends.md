# Webmux Backend Capabilities & Routing Reference

`webmux` multiplexes four local MCP backends behind three unified tools (`webmux_search`, `webmux_read`, `webmux_inspect`) and read-only MCP resources (`webmux://backends`, `webmux://engines`).

## Backend Summary

1. **SearXNG (`searxng`)**
   - Role: Multi-engine web meta-search (`general`, `news`, `science`, `it`, etc.).
   - Engines: Read `webmux://engines` to inspect enabled and selectable engines. Always use `"duckduckgo web"` rather than the unsupported HTML `"duckduckgo"` engine.
   - Caching: Responses include `cache_status` (`HIT`/`MISS`) and `retrieved_at`; pass `force_refresh=true` to bypass cached search pages.

2. **Yahoo! Realtime Search (`yahoo-realtime`)**
   - Role: Keyword search over very recent, primarily Japanese-language X (Twitter) posts, plus post/reply fallback (`get_realtime_post_detail`).
   - Query operators supported in `query`: `OR`, `-exclude`, `ID:username`, `@username`, `#hashtag`, `URL:domain`.
   - Sort modes: `sort="latest"` (chronological, default) or `sort="hot"` (trending). Use `oldest_tweet_id` from a prior response to page backward.

3. **X-Scraper (`x-scraper`)**
   - Role: Direct retrieval of X posts, unrolled author threads, conversation replies, user profiles, timelines, trends, media URLs, and Tesseract OCR (`analyze_media`).
   - Caching: Posts and profiles are cached persistently; pass `force_refresh=true` for live refresh.

4. **Crawl4AI (`crawl4ai`)**
   - Role: Headless browser & HTTP retrieval of Web pages and PDFs into bounded Markdown, outlines, CSS/JSON extractions, screenshots, and PDFs with SSRF-safe egress protections.
   - Caching: Defaults to `cache_mode="bypass"` (live fetch). Pass `cache_mode="enabled"` or `"read_only"` when repeat fast-path reads are desired. Long pages return a 64-character hex `document_id` and `next_offset` for zero-network continuation via `webmux_read(target=<document_id>, offset=<next_offset>)`.
