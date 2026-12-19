package router_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TakashiSasaki/webmux/internal/router"
	"github.com/TakashiSasaki/webmux/internal/upstream"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestClassificationAndNormalization(t *testing.T) {
	if !router.ShouldIncludeRealtime("東京の天気 速報") {
		t.Errorf("expected Japanese query to include realtime")
	}
	if !router.ShouldIncludeRealtime("openai #gpt6 release") {
		t.Errorf("expected hashtag query to include realtime")
	}
	if router.ShouldIncludeRealtime("rust tokio spawn blocking lifetime error") {
		t.Errorf("expected plain English technical query to skip realtime by default")
	}

	engines := router.NormalizeSearXNGEngines([]string{"duckduckgo", "bing", "!ddg"})
	if len(engines) != 2 || engines[0] != "duckduckgo web" || engines[1] != "bing" {
		t.Fatalf("unexpected normalized engines: %#v", engines)
	}

	docID := strings.Repeat("a1b2c3d4", 8)
	ctDoc, err := router.ClassifyTarget(docID)
	if err != nil || ctDoc.Kind != router.TargetDocumentID || ctDoc.DocumentID != docID {
		t.Fatalf("document_id classification failed: %+v, err=%v", ctDoc, err)
	}

	ctStatus, err := router.ClassifyTarget("https://twitter.com/example_user/status/1899999999999999999?s=20")
	if err != nil || ctStatus.Kind != router.TargetXStatus || ctStatus.TweetID != "1899999999999999999" {
		t.Fatalf("x_status classification failed: %+v, err=%v", ctStatus, err)
	}

	ctProfile, err := router.ClassifyTarget("@example_dev")
	if err != nil || ctProfile.Kind != router.TargetXProfile || ctProfile.Handle != "example_dev" {
		t.Fatalf("x_profile classification failed: %+v, err=%v", ctProfile, err)
	}

	ctWeb, err := router.ClassifyTarget("https://example.com/news/2026")
	if err != nil || ctWeb.Kind != router.TargetWebURL {
		t.Fatalf("web_url classification failed: %+v, err=%v", ctWeb, err)
	}
}

// buildMockUpstreamServer creates an httptest.Server running a real Streamable HTTP MCP backend.
func buildMockUpstreamServer(t *testing.T, name string, register func(*mcp.Server)) *httptest.Server {
	t.Helper()
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		s := mcp.NewServer(&mcp.Implementation{Name: name, Version: "v0.1.0"}, nil)
		register(s)
		return s
	}, &mcp.StreamableHTTPOptions{Stateless: true})
	return httptest.NewServer(handler)
}

func TestEndToEndRouterOverStreamableHTTP(t *testing.T) {
	var searxCalls atomic.Int32
	var yahooCalls atomic.Int32
	var failXScraper atomic.Bool
	var receivedOCRLang atomic.Value

	// 1. Mock SearXNG MCP
	searxSrv := buildMockUpstreamServer(t, "mock-searxng", func(s *mcp.Server) {
		type inT struct {
			Query      string   `json:"query"`
			MaxResults int      `json:"max_results,omitempty"`
			Engines    []string `json:"engines,omitempty"`
		}
		mcp.AddTool(s, &mcp.Tool{Name: "searxng_search", Description: "mock"}, func(_ context.Context, _ *mcp.CallToolRequest, in inT) (*mcp.CallToolResult, any, error) {
			searxCalls.Add(1)
			searchOutcome := "success"
			var warns []string
			if strings.Contains(in.Query, "partial") {
				searchOutcome = "partial"
				warns = []string{"duckduckgo web failed"}
			}
			b, _ := json.Marshal(map[string]any{
				"query":   in.Query,
				"engines": in.Engines,
				"results": []map[string]any{
					{"title": "Result 1", "url": "https://example.com/1"},
				},
				"search_info": map[string]any{
					"selection_mode": "japanese_web_profile",
					"cache_status":   "MISS",
					"outcome":        searchOutcome,
					"warnings":       warns,
				},
			})
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(b)}}}, nil, nil
		})
		mcp.AddTool(s, &mcp.Tool{Name: "searxng_list_engines", Description: "mock"}, func(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: `{"engines":["bing","duckduckgo web"]}`}}}, nil, nil
		})
	})
	defer searxSrv.Close()

	// 2. Mock Yahoo! Realtime MCP
	yahooSrv := buildMockUpstreamServer(t, "mock-yahoo", func(s *mcp.Server) {
		type searchIn struct {
			P       string `json:"p"`
			MD      string `json:"md,omitempty"`
			Results int    `json:"results,omitempty"`
		}
		mcp.AddTool(s, &mcp.Tool{Name: "search_realtime_posts", Description: "mock"}, func(_ context.Context, _ *mcp.CallToolRequest, in searchIn) (*mcp.CallToolResult, any, error) {
			yahooCalls.Add(1)
			b, _ := json.Marshal(map[string]any{
				"query": in.P,
				"posts": []map[string]any{
					{
						"id":               "1900000000000000123",
						"user_screen_name": "news_jp",
						"text":             "速報記事 https://example.jp/breaking",
						"detail_url":       "/realtime/search/tweet/1900000000000000123",
						"profile_image":    "https://pbs.twimg.com/profile_images/1.jpg",
						"badge":            map[string]any{"show": false},
					},
				},
			})
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(b)}}}, nil, nil
		})
		type detailIn struct {
			TweetID string `json:"tweet_id"`
			Results int    `json:"results,omitempty"`
		}
		mcp.AddTool(s, &mcp.Tool{Name: "get_realtime_post_detail", Description: "mock"}, func(_ context.Context, _ *mcp.CallToolRequest, in detailIn) (*mcp.CallToolResult, any, error) {
			b, _ := json.Marshal(map[string]any{
				"tweet_id": in.TweetID,
				"post":     map[string]any{"text": "Recovered from Yahoo Realtime fallback"},
			})
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(b)}}}, nil, nil
		})
	})
	defer yahooSrv.Close()

	// 3. Mock X-Scraper MCP
	xSrv := buildMockUpstreamServer(t, "mock-x-scraper", func(s *mcp.Server) {
		type threadIn struct {
			URL          string `json:"url"`
			IncludeMedia bool   `json:"include_media,omitempty"`
			MaxTweets    int    `json:"max_tweets,omitempty"`
			Refresh      bool   `json:"refresh,omitempty"`
		}
		mcp.AddTool(s, &mcp.Tool{Name: "read_thread", Description: "mock"}, func(_ context.Context, _ *mcp.CallToolRequest, in threadIn) (*mcp.CallToolResult, any, error) {
			if failXScraper.Load() {
				return nil, nil, errors.New("upstream x rate limit")
			}
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "Unrolled thread for " + in.URL}}}, nil, nil
		})
		type convIn struct {
			URL            string `json:"url"`
			IncludeMedia   bool   `json:"include_media,omitempty"`
			IncludeReplies bool   `json:"include_replies,omitempty"`
			MaxReplies     int    `json:"max_replies,omitempty"`
		}
		mcp.AddTool(s, &mcp.Tool{Name: "read_conversation", Description: "mock"}, func(_ context.Context, _ *mcp.CallToolRequest, _ convIn) (*mcp.CallToolResult, any, error) {
			b, _ := json.Marshal(map[string]any{
				"total_replies": 12,
				"replies": []map[string]any{
					{"id": "1", "text": "reply 1"},
					{"id": "2", "text": "reply 2"},
				},
			})
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(b)}}}, nil, nil
		})
		type userIn struct {
			Handle       string `json:"handle"`
			Count        int    `json:"count,omitempty"`
			IncludeMedia bool   `json:"include_media,omitempty"`
			Refresh      bool   `json:"refresh,omitempty"`
		}
		mcp.AddTool(s, &mcp.Tool{Name: "read_user", Description: "mock"}, func(_ context.Context, _ *mcp.CallToolRequest, in userIn) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: `{"handle":"` + in.Handle + `","bio":"Engineer"}`}}}, nil, nil
		})
		mcp.AddTool(s, &mcp.Tool{Name: "read_user_timeline", Description: "mock"}, func(_ context.Context, _ *mcp.CallToolRequest, in userIn) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: `[{"text":"hello from ` + in.Handle + `"}]`}}}, nil, nil
		})
		type mediaIn struct {
			URL          string `json:"url,omitempty"`
			ImageURL     string `json:"image_url,omitempty"`
			Lang         string `json:"lang,omitempty"`
			PhotoIndex   int    `json:"photo_index,omitempty"`
			IncludeImage bool   `json:"include_image,omitempty"`
			InlineImages bool   `json:"inline_images,omitempty"`
			Refresh      bool   `json:"refresh,omitempty"`
			OutputDir    string `json:"output_dir,omitempty"`
		}
		mcp.AddTool(s, &mcp.Tool{Name: "analyze_media", Description: "mock"}, func(_ context.Context, _ *mcp.CallToolRequest, in mediaIn) (*mcp.CallToolResult, any, error) {
			receivedOCRLang.Store(in.Lang)
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: `{"ocr_text":"extracted text"}`}}}, nil, nil
		})
		mcp.AddTool(s, &mcp.Tool{Name: "download_media", Description: "mock"}, func(_ context.Context, _ *mcp.CallToolRequest, in mediaIn) (*mcp.CallToolResult, any, error) {
			if in.OutputDir != "" {
				t.Errorf("security violation: output_dir must never be forwarded")
			}
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: `{"media":[{"url":"https://pbs.twimg.com/media/1.jpg"}]}`}}}, nil, nil
		})
	})
	defer xSrv.Close()

	// 4. Mock Crawl4AI MCP
	crawlSrv := buildMockUpstreamServer(t, "mock-crawl4ai", func(s *mcp.Server) {
		type mdIn struct {
			URL        string `json:"url"`
			Mode       string `json:"mode,omitempty"`
			Query      string `json:"query,omitempty"`
			FilterType string `json:"filter_type,omitempty"`
			ChunkSize  int    `json:"chunk_size,omitempty"`
			Offset     int    `json:"offset,omitempty"`
			CacheMode  string `json:"cache_mode,omitempty"`
		}
		mcp.AddTool(s, &mcp.Tool{Name: "md", Description: "mock"}, func(_ context.Context, _ *mcp.CallToolRequest, in mdIn) (*mcp.CallToolResult, any, error) {
			if strings.Contains(in.URL, "fail") {
				return nil, nil, errors.New(`{"error":{"code":"target_not_found","status_code":404}}`)
			}
			if in.Mode == "outline" {
				b, _ := json.Marshal(map[string]any{
					"mode":        "outline",
					"total_chars": 25000,
					"headings":    []string{"# Intro", "## Details"},
				})
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(b)}}}, nil, nil
			}
			longPrefix := strings.Repeat("a", 770) + "\n" + "[Access Ranking](https://example.com/very-long-ranking-path-that-would-cut)"
			b, _ := json.Marshal(map[string]any{
				"document_id":  strings.Repeat("a", 64),
				"markdown":     "# Article Title\nOpening summary paragraph.\n" + longPrefix,
				"source_url":   in.URL,
				"filter_type":  in.FilterType,
				"total_chars":  25000,
				"has_more":     true,
				"next_offset":  10000,
				"cache_status": "hit",
				"cached_at":    "2026-12-14T10:00:00Z",
			})
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(b)}}}, nil, nil
		})
		type crawlIn struct {
			URLs []string `json:"urls"`
		}
		mcp.AddTool(s, &mcp.Tool{Name: "crawl", Description: "mock"}, func(_ context.Context, _ *mcp.CallToolRequest, _ crawlIn) (*mcp.CallToolResult, any, error) {
			b, _ := json.Marshal(map[string]any{
				"partial_failure": true,
				"succeeded_count": 1,
				"failed_count":    1,
				"results": []map[string]any{
					{"url": "https://example.com/ok", "success": true, "status_code": 200},
					{"url": "https://example.com/404", "success": false, "status_code": 404, "error": "target_not_found"},
				},
			})
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(b)}}}, nil, nil
		})
		type docIn struct {
			DocumentID string `json:"document_id"`
			Offset     int    `json:"offset,omitempty"`
		}
		mcp.AddTool(s, &mcp.Tool{Name: "read_document", Description: "mock"}, func(_ context.Context, _ *mcp.CallToolRequest, in docIn) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: `{"document_id":"` + in.DocumentID + `","content":"page 2"}`}}}, nil, nil
		})
	})
	defer crawlSrv.Close()

	// Build webmux HTTP server connected to all 4 mock backends.
	pool := upstream.NewPool(upstream.Config{
		SearXNGURL:       searxSrv.URL,
		YahooRealtimeURL: yahooSrv.URL,
		XScraperURL:      xSrv.URL,
		Crawl4AIURL:      crawlSrv.URL,
		DefaultTimeout:   5 * time.Second,
	})
	defer func() { _ = pool.Close() }()

	rt, err := router.NewRouter(pool)
	if err != nil {
		t.Fatalf("NewRouter: %v", err)
	}
	httpHandler, err := rt.NewHTTPHandler()
	if err != nil {
		t.Fatalf("NewHTTPHandler: %v", err)
	}
	muxSrv := httptest.NewServer(httpHandler)
	defer muxSrv.Close()

	// Verify /healthz and HEAD /mcp.
	hResp, err := http.Get(muxSrv.URL + "/healthz")
	if err != nil || hResp.StatusCode != http.StatusOK {
		t.Fatalf("/healthz failed: status=%v err=%v", hResp, err)
	}
	_ = hResp.Body.Close()

	headReq, _ := http.NewRequest(http.MethodHead, muxSrv.URL+"/mcp", nil)
	headResp, err := http.DefaultClient.Do(headReq)
	if err != nil || headResp.StatusCode != http.StatusOK {
		t.Fatalf("HEAD /mcp failed: status=%v err=%v", headResp, err)
	}
	_ = headResp.Body.Close()

	// Connect a real MCP client to webmux /mcp.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "test-agent", Version: "1.0"}, nil)
	sess, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:             muxSrv.URL + "/mcp",
		DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		t.Fatalf("client.Connect to webmux: %v", err)
	}
	defer func() { _ = sess.Close() }()

	// Verify exactly 3 tools are exposed.
	toolsRes, err := sess.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	if len(toolsRes.Tools) != 3 {
		t.Fatalf("expected 3 unified tools, got %d", len(toolsRes.Tools))
	}

	// Case A: Japanese query triggers parallel SearXNG + Yahoo! Realtime fan-out and URL extraction.
	resSearchJP, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name: "webmux_search",
		Arguments: map[string]any{
			"query":   "東京 速報",
			"engines": []string{"duckduckgo"},
		},
	})
	if err != nil || resSearchJP.IsError {
		t.Fatalf("webmux_search JP failed: err=%v res=%#v", err, resSearchJP)
	}
	if searxCalls.Load() != 1 || yahooCalls.Load() != 1 {
		t.Fatalf("expected parallel fan-out (1 searx, 1 yahoo), got searx=%d yahoo=%d", searxCalls.Load(), yahooCalls.Load())
	}
	txtJP := resSearchJP.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(txtJP, "https://example.jp/breaking") ||
		!strings.Contains(txtJP, "https://example.com/1") ||
		!strings.Contains(txtJP, `"source_backend": "web"`) ||
		!strings.Contains(txtJP, `"source_backend": "realtime"`) ||
		!strings.Contains(txtJP, "duckduckgo web") ||
		!strings.Contains(txtJP, `"discovered_sources"`) ||
		!strings.Contains(txtJP, `"selection_mode": "japanese_web_profile"`) ||
		!strings.Contains(txtJP, `"domain": "example.jp"`) {
		t.Fatalf("expected web+realtime discovered_sources, selection_mode, and normalized duckduckgo web in response: %s", txtJP)
	}
	if strings.Contains(txtJP, `"detail_url"`) || strings.Contains(txtJP, `"profile_image"`) {
		t.Fatalf("expected noisy Yahoo UI fields to be stripped from realtime.posts: %s", txtJP)
	}

	// Case A2: Yahoo operator with scope='web' emits syntax warning.
	resWarn, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "webmux_search",
		Arguments: map[string]any{"query": "ID:news_jp outage", "scope": "web"},
	})
	if err != nil || resWarn.IsError {
		t.Fatalf("webmux_search syntax warning test failed: err=%v", err)
	}
	if !strings.Contains(resWarn.Content[0].(*mcp.TextContent).Text, "ID:/URL:") {
		t.Fatalf("expected Yahoo operator warning on scope=web: %s", resWarn.Content[0].(*mcp.TextContent).Text)
	}

	// Case A3: SearXNG search_info.outcome='partial' propagates to routing.outcome='partial'.
	resSearchPartial, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "webmux_search",
		Arguments: map[string]any{"query": "partial engine test", "scope": "web"},
	})
	if err != nil || resSearchPartial.IsError {
		t.Fatalf("webmux_search partial failed: err=%v", err)
	}
	partialSearchTxt := resSearchPartial.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(partialSearchTxt, `"outcome": "partial"`) || !strings.Contains(partialSearchTxt, "duckduckgo web failed") {
		t.Fatalf("expected partial outcome and warning propagated in webmux_search: %s", partialSearchTxt)
	}

	// Case B: English-only query defaults to SearXNG only.
	_, err = sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "webmux_search",
		Arguments: map[string]any{"query": "golang context cancellation"},
	})
	if err != nil || searxCalls.Load() != 4 || yahooCalls.Load() != 1 {
		t.Fatalf("expected English query to call SearXNG only; searx=%d yahoo=%d err=%v", searxCalls.Load(), yahooCalls.Load(), err)
	}

	// Case C: X status read fails on X-Scraper -> automatically falls back to Yahoo! Realtime!
	failXScraper.Store(true)
	resFallback, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "webmux_read",
		Arguments: map[string]any{"target": "https://x.com/news_jp/status/1900000000000000123"},
	})
	if err != nil || resFallback.IsError {
		t.Fatalf("expected automatic Yahoo Realtime fallback to succeed, got err=%v res=%#v", err, resFallback)
	}
	fbText := resFallback.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(fbText, `"fallback_used": true`) ||
		!strings.Contains(fbText, `"fallback_reason"`) ||
		!strings.Contains(fbText, "Recovered from Yahoo Realtime fallback") {
		t.Fatalf("expected fallback_used=true, fallback_reason, and Yahoo payload, got: %s", fbText)
	}

	// Case C2: Web URL read surfaces filter_type, cache_status, retrieved_at, total_chars, has_more, next_offset in routing.
	resWebRead, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "webmux_read",
		Arguments: map[string]any{"target": "https://example.com/long", "filter_type": "fit"},
	})
	if err != nil || resWebRead.IsError {
		t.Fatalf("webmux_read Web URL failed: err=%v", err)
	}
	webTxt := resWebRead.Content[0].(*mcp.TextContent).Text
	for _, want := range []string{`"cache_status": "hit"`, `"retrieved_at": "2026-12-14T10:00:00Z"`, `"total_chars": 25000`, `"has_more": true`, `"next_offset": 10000`, `"filter_type": "fit"`, `"continuation_hint": "webmux_read(target=` + `\"` + strings.Repeat("a", 64) + `\"` + `, offset=10000)"`} {
		if !strings.Contains(webTxt, want) {
			t.Fatalf("expected %s in webmux_read response: %s", want, webTxt)
		}
	}

	// Case C3: Mixed batch partial failure populates failed_targets and outcome='partial' in RoutingMeta.
	resBatch, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "webmux_read",
		Arguments: map[string]any{"targets": []string{"https://example.com/ok", "https://example.com/fail"}, "query": "test"},
	})
	if err != nil || resBatch.IsError {
		t.Fatalf("expected partial batch to return isError=false: err=%v res=%#v", err, resBatch)
	}
	batchTxt := resBatch.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(batchTxt, `"outcome": "partial"`) || !strings.Contains(batchTxt, `"failed_targets"`) {
		t.Fatalf("expected partial outcome and failed_targets in batch response: %s", batchTxt)
	}

	// Case C3b: Plain-web batch returns lightweight Markdown items, routing.outcome='partial', and failed_targets.
	resCrawlBatch, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "webmux_read",
		Arguments: map[string]any{"targets": []string{"https://example.com/ok", "https://example.com/fail"}},
	})
	if err != nil || resCrawlBatch.IsError {
		t.Fatalf("expected plain-web partial batch to return isError=false: err=%v res=%#v", err, resCrawlBatch)
	}
	crawlBatchTxt := resCrawlBatch.Content[0].(*mcp.TextContent).Text
	for _, want := range []string{`"outcome": "partial"`, `"succeeded_count": 1`, `"failed_count": 1`, `"https://example.com/fail":`, `"code": "target_not_found"`, `"items"`} {
		if !strings.Contains(crawlBatchTxt, want) {
			t.Fatalf("expected %s in plain-web batch response: %s", want, crawlBatchTxt)
		}
	}

	// Case C4: detail='outline' returns both headings and lead_excerpt without cutting inside a Markdown link.
	resOutline, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "webmux_read",
		Arguments: map[string]any{"target": "https://example.com/long", "detail": "outline"},
	})
	if err != nil || resOutline.IsError {
		t.Fatalf("webmux_read outline failed: err=%v", err)
	}
	outlineTxt := resOutline.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(outlineTxt, `"lead_excerpt"`) || !strings.Contains(outlineTxt, "Opening summary paragraph.") {
		t.Fatalf("expected lead_excerpt in outline response: %s", outlineTxt)
	}
	if strings.Contains(outlineTxt, "[Access Ranking](") {
		t.Fatalf("expected incomplete trailing Markdown link to be trimmed from lead_excerpt: %s", outlineTxt)
	}

	// Case C5: detail='conversation' surfaces returned_count, total_count, truncated.
	resConv, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "webmux_read",
		Arguments: map[string]any{"target": "https://x.com/news_jp/status/1900000000000000123", "detail": "conversation", "max_items": 2},
	})
	if err != nil || resConv.IsError {
		t.Fatalf("webmux_read conversation failed: err=%v res=%#v", err, resConv)
	}
	convTxt := resConv.Content[0].(*mcp.TextContent).Text
	for _, want := range []string{`"returned_count": 2`, `"total_count": 12`, `"truncated": true`} {
		if !strings.Contains(convTxt, want) {
			t.Fatalf("expected %s in conversation response: %s", want, convTxt)
		}
	}

	// Case C6: Markdown X-Scraper response normalizes footer hints and extracts cache/reply provenance.
	mdXText := "### Reply #1\nhello\n\n*... and 30 more replies (use max_replies=35 to retrieve all).*\n\n*Data fetched: 2026-12-14T12:06:36.166Z (saved response). Saved data has no expiry; use refresh=true to fetch again.*"
	mdXSrv := buildMockUpstreamServer(t, "mock-md-x", func(s *mcp.Server) {
		type convIn struct {
			URL            string `json:"url"`
			IncludeMedia   bool   `json:"include_media,omitempty"`
			IncludeReplies bool   `json:"include_replies,omitempty"`
			MaxReplies     int    `json:"max_replies,omitempty"`
		}
		mcp.AddTool(s, &mcp.Tool{Name: "read_conversation", Description: "mock"}, func(_ context.Context, _ *mcp.CallToolRequest, _ convIn) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: mdXText}}}, nil, nil
		})
	})
	defer mdXSrv.Close()

	mdPool := upstream.NewPool(upstream.Config{
		SearXNGURL:       searxSrv.URL,
		YahooRealtimeURL: yahooSrv.URL,
		XScraperURL:      mdXSrv.URL,
		Crawl4AIURL:      crawlSrv.URL,
		DefaultTimeout:   5 * time.Second,
	})
	defer func() { _ = mdPool.Close() }()
	mdRt, _ := router.NewRouter(mdPool)
	mdH, _ := mdRt.NewHTTPHandler()
	mdMux := httptest.NewServer(mdH)
	defer mdMux.Close()
	mdSess, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: mdMux.URL + "/mcp", DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatalf("connect mdMux: %v", err)
	}
	defer func() { _ = mdSess.Close() }()
	resMDConv, err := mdSess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "webmux_read",
		Arguments: map[string]any{"target": "https://x.com/news_jp/status/1900000000000000123", "detail": "conversation", "max_items": 5},
	})
	if err != nil || resMDConv.IsError {
		t.Fatalf("md conversation failed: err=%v", err)
	}
	mdConvTxt := resMDConv.Content[0].(*mcp.TextContent).Text
	for _, want := range []string{`use max_items=35`, `use force_refresh=true`, `"cache_status": "HIT"`, `"retrieved_at": "2026-12-14T12:06:36.166Z"`, `"returned_count": 5`, `"total_count": 35`, `"truncated": true`} {
		if !strings.Contains(mdConvTxt, want) {
			t.Fatalf("expected %s in normalized markdown conversation response: %s", want, mdConvTxt)
		}
	}

	// Case D: @handle combines profile + timeline in parallel.
	resProfile, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "webmux_read",
		Arguments: map[string]any{"target": "@gopher"},
	})
	if err != nil || resProfile.IsError {
		t.Fatalf("webmux_read @gopher failed: err=%v", err)
	}
	profText := resProfile.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(profText, `"profile"`) || !strings.Contains(profText, `"timeline"`) {
		t.Fatalf("expected combined profile and timeline, got: %s", profText)
	}

	// Case E: document_id routes to Crawl4AI read_document; Web URL routes to Crawl4AI md.
	docID := strings.Repeat("abcdef01", 8)
	resDoc, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "webmux_read",
		Arguments: map[string]any{"target": docID, "offset": 1000},
	})
	if err != nil || resDoc.IsError || !strings.Contains(resDoc.Content[0].(*mcp.TextContent).Text, "page 2") {
		t.Fatalf("webmux_read document_id failed: err=%v res=%#v", err, resDoc)
	}

	// Case F: webmux_inspect OCR and media.
	resInspect, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "webmux_inspect",
		Arguments: map[string]any{"url": "https://example.com/chart.png", "mode": "ocr", "lang": "eng+jpn"},
	})
	if err != nil || resInspect.IsError || !strings.Contains(resInspect.Content[0].(*mcp.TextContent).Text, "extracted text") {
		t.Fatalf("webmux_inspect ocr failed: err=%v res=%#v", err, resInspect)
	}

	if lang, ok := receivedOCRLang.Load().(string); !ok || lang != "eng+jpn" {
		t.Fatalf("expected OCR language to be forwarded unchanged, got %#v", receivedOCRLang.Load())
	}

	// Case G: Default serverInfo.icons advertises embedded data: PNG + SVG icons,
	// and static icon endpoints (/favicon.svg, /icons/icon-512.png, /server-icons.json) respond with ETag.
	initRes := sess.InitializeResult()
	if initRes == nil || initRes.ServerInfo == nil || len(initRes.ServerInfo.Icons) != 2 {
		t.Fatalf("expected 2 default serverInfo.icons, got: %#v", initRes)
	}
	if !strings.HasPrefix(initRes.ServerInfo.Icons[0].Source, "data:image/png;base64,") ||
		!strings.HasPrefix(initRes.ServerInfo.Icons[1].Source, "data:image/svg+xml;base64,") {
		t.Fatalf("expected embedded data: PNG and SVG icons, got: %#v", initRes.ServerInfo.Icons)
	}

	svgResp, err := http.Get(muxSrv.URL + "/favicon.svg")
	if err != nil || svgResp.StatusCode != http.StatusOK || svgResp.Header.Get("ETag") == "" {
		t.Fatalf("GET /favicon.svg failed: status=%v err=%v", svgResp, err)
	}
	etag := svgResp.Header.Get("ETag")
	_ = svgResp.Body.Close()

	condReq, _ := http.NewRequest(http.MethodGet, muxSrv.URL+"/favicon.svg", nil)
	condReq.Header.Set("If-None-Match", etag)
	condResp, err := http.DefaultClient.Do(condReq)
	if err != nil || condResp.StatusCode != http.StatusNotModified {
		t.Fatalf("expected 304 Not Modified with ETag, got status=%v err=%v", condResp, err)
	}
	_ = condResp.Body.Close()

	// Verify PublicBaseURL mode advertises HTTPS PNG (512x512) + SVG URLs and WebsiteURL.
	pubRt, err := router.NewRouterWithOptions(pool, router.Options{
		PublicBaseURL: "https://webmux.example.test",
	})
	if err != nil {
		t.Fatalf("NewRouterWithOptions: %v", err)
	}
	pubHandler, err := pubRt.NewHTTPHandler()
	if err != nil {
		t.Fatalf("pubRt.NewHTTPHandler: %v", err)
	}
	pubSrv := httptest.NewServer(pubHandler)
	defer pubSrv.Close()

	pubSess, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:             pubSrv.URL + "/mcp",
		DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		t.Fatalf("connect pubSrv: %v", err)
	}
	defer func() { _ = pubSess.Close() }()

	pubInfo := pubSess.InitializeResult().ServerInfo
	if pubInfo.WebsiteURL != "https://webmux.example.test/" || len(pubInfo.Icons) != 2 ||
		!strings.HasPrefix(pubInfo.Icons[0].Source, "https://webmux.example.test/icons/icon-512.png?v=") {
		t.Fatalf("unexpected public serverInfo: %#v", pubInfo)
	}
}
