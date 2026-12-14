package router

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestExtractLeadExcerptMarkdownLinkAndOrphanHeading(t *testing.T) {
	input := "本文の最初の段落です。重要なポイントがここに書かれています。\n\n## [アクセスランキング（エンタメ）](https://news.yahoo.co.jp/ranking/access/entertainment/long-url)"
	got := extractLeadExcerpt(input, 55)
	if strings.Contains(got, "[アクセスランキング") || strings.Contains(got, "##") || strings.Contains(got, "https://") {
		t.Fatalf("expected incomplete markdown link and orphan heading to be trimmed, got: %q", got)
	}
	if !strings.Contains(got, "本文の最初の段落です。") {
		t.Fatalf("expected opening paragraph to remain, got: %q", got)
	}
	// Also verify pre-truncated chunk (len(runes) <= maxRunes) still trims incomplete trailing link.
	gotPreTruncated := extractLeadExcerpt(input[:len(input)-10], 500)
	if strings.Contains(gotPreTruncated, "[アクセスランキング") || strings.Contains(gotPreTruncated, "##") {
		t.Fatalf("expected pre-truncated chunk to also trim incomplete markdown link, got: %q", gotPreTruncated)
	}
}

func TestCompactRealtimePayloadRecursiveAndTrackingParams(t *testing.T) {
	raw := map[string]any{
		"posts": []any{
			map[string]any{
				"id":         "20001",
				"url":        "https://x.com/alice/status/20001?utm_source=yjrealtime&utm_medium=search",
				"user_url":   "https://x.com/alice?utm_source=yjrealtime&utm_medium=search",
				"badge":      "blue",
				"detail_url": "https://search.yahoo.co.jp/realtime/search?p=test",
				"media": []any{
					map[string]any{
						"type": "image",
						"item": map[string]any{
							"mediaUrl":          "https://pbs.twimg.com/media/abc.jpg",
							"thumbnailImageUrl": "https://rts-pctr.c.yimg.jp/thumb.jpg",
							"metaImageUrl":      "https://rts-pctr.c.yimg.jp/meta.jpg",
						},
					},
				},
				"quoted_tweet": map[string]any{
					"id":           "20002",
					"detailUrl":    "https://search.yahoo.co.jp/realtime/search?p=quote",
					"profileImage": "https://pbs.twimg.com/profile_images/xyz.jpg",
					"badge":        "gold",
					"url":          "https://x.com/bob/status/20002?utm_source=yjrealtime",
				},
			},
		},
	}

	compacted := compactRealtimePayload(raw)
	b, err := json.Marshal(compacted)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	s := string(b)
	for _, forbidden := range []string{
		"detail_url", "detailUrl", "profileImage", "badge",
		"thumbnailImageUrl", "metaImageUrl", "utm_source", "utm_medium",
	} {
		if strings.Contains(s, forbidden) {
			t.Fatalf("expected %q to be stripped from compacted realtime payload, got: %s", forbidden, s)
		}
	}
	if !strings.Contains(s, `"https://x.com/alice/status/20001"`) || !strings.Contains(s, `"https://x.com/bob/status/20002"`) {
		t.Fatalf("expected clean post and quoted_tweet URLs to remain, got: %s", s)
	}
}

func TestExtractDiscoveredSourcesIgnoresMentionsAndThumbnails(t *testing.T) {
	rtData := map[string]any{
		"posts": []any{
			map[string]any{
				"id":               "2132319920574939587",
				"user_screen_name": "YahooNewsTopics",
				"url":              "https://x.com/YahooNewsTopics/status/2132319920574939587?utm_source=yjrealtime&utm_medium=search",
				"text":             "解説記事 https://example.com/article?utm_source=yjrealtime&utm_medium=search と https://x.com/i/status/2132319920574939587",
				"mentions": []any{
					map[string]any{
						"id":          "1751499187202781184",
						"screen_name": "some_mentioned_user",
					},
				},
				"media": []any{
					map[string]any{
						"item": map[string]any{
							"thumbnailImageUrl": "https://img.youtube.com/vi/dQw4w9WgXcQ/hqdefault.jpg",
							"metaImageUrl":      "https://rts-pctr.c.yimg.jp/huge.jpg",
						},
					},
				},
			},
		},
	}

	urls, sources := ExtractDiscoveredSourcesFromResults(nil, rtData, 25)
	joined := strings.Join(urls, "\n")
	if strings.Contains(joined, "1751499187202781184") {
		t.Fatalf("mentions[].id must not be converted into x.com status URL: %v", urls)
	}
	if strings.Contains(joined, "img.youtube.com") || strings.Contains(joined, "rts-pctr.c.yimg.jp") {
		t.Fatalf("thumbnail URLs must not be included in discovered_sources: %v", urls)
	}
	if strings.Contains(joined, "utm_source") {
		t.Fatalf("utm_* tracking params must be stripped: %v", urls)
	}
	if strings.Contains(joined, "x.com/i/status/2132319920574939587") {
		t.Fatalf("duplicate /i/status/<id> should be deduplicated against handle URL: %v", urls)
	}
	if len(sources) != 2 {
		t.Fatalf("expected exactly 2 deduplicated sources (tweet + article), got %d: %#v", len(sources), sources)
	}
}

func TestParseErrorValueUnwrapsNestedError(t *testing.T) {
	raw := `{"error":{"code":"target_not_found","message":"HTTP 404","status_code":404,"retryable":false},"operation_id":"op-123"}`
	got := parseErrorValue(raw)
	m, ok := got.(map[string]any)
	if !ok {
		t.Fatalf("expected map, got %T", got)
	}
	if _, nested := m["error"]; nested {
		t.Fatalf("expected outer error wrapper to be unwrapped, got: %#v", m)
	}
	if m["code"] != "target_not_found" || m["operation_id"] != "op-123" {
		t.Fatalf("expected code=target_not_found and operation_id=op-123, got: %#v", m)
	}
}

func TestDirectURLWarningAndDiscoveryFromQuery(t *testing.T) {
	q := "https://x.com/YahooNewsTopics/status/2132319920574939587"
	warnings := DetectSearchSyntaxWarnings(q, "both")
	if len(warnings) == 0 || !strings.Contains(warnings[0], "webmux_read") {
		t.Fatalf("expected webmux_read guidance warning for direct X URL in query, got: %v", warnings)
	}
	sources := ExtractDirectQuerySources(q)
	if len(sources) != 1 || sources[0].Kind != TargetXStatus || sources[0].SourceBackend != "query" {
		t.Fatalf("expected direct x_status source from query, got: %#v", sources)
	}
}
