package router

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"unicode"

	"github.com/TakashiSasaki/webmux/internal/upstream"
)

// TargetKind describes the classified type of a webmux_read target.
type TargetKind string

const (
	TargetDocumentID TargetKind = "document_id"
	TargetXStatus    TargetKind = "x_status"
	TargetXProfile   TargetKind = "x_profile"
	TargetWebURL     TargetKind = "web_url"
)

// ClassifiedTarget holds the parsed representation of a webmux_read target string.
type ClassifiedTarget struct {
	Raw        string     `json:"raw"`
	Kind       TargetKind `json:"kind"`
	URL        string     `json:"url,omitempty"`
	TweetID    string     `json:"tweet_id,omitempty"`
	Handle     string     `json:"handle,omitempty"`
	DocumentID string     `json:"document_id,omitempty"`
}

var (
	hex64Re       = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)
	tweetIDOnlyRe = regexp.MustCompile(`^\d{15,20}$`)
	handleOnlyRe  = regexp.MustCompile(`^@([A-Za-z0-9_]{1,15})$`)
	xStatusPathRe = regexp.MustCompile(`^/(?:([A-Za-z0-9_]{1,15})/status(?:es)?|i/(?:web/)?status)/(\d{10,22})(?:/.*)?$`)
	xUserPathRe   = regexp.MustCompile(`^/([A-Za-z0-9_]{1,15})/?$`)
	urlInTextRe   = regexp.MustCompile(`https?://[^\s"'<>()\[\]]+`)
)

var reservedXPaths = map[string]bool{
	"home":          true,
	"explore":       true,
	"search":        true,
	"notifications": true,
	"messages":      true,
	"settings":      true,
	"i":             true,
	"intent":        true,
	"hashtag":       true,
	"compose":       true,
	"tos":           true,
	"privacy":       true,
	"login":         true,
	"signup":        true,
	"share":         true,
}

// ShouldIncludeRealtime reports whether scope="auto" should query Yahoo! Realtime Search
// alongside SearXNG. It returns true when the query contains Japanese scripts (Hiragana,
// Katakana, Kanji) or social search operators (#hashtag, @handle, ID:, URL:).
func ShouldIncludeRealtime(query string) bool {
	q := strings.TrimSpace(query)
	if q == "" {
		return false
	}
	for _, r := range q {
		if unicode.In(r, unicode.Hiragana, unicode.Katakana, unicode.Han) ||
			(r >= 0xFF65 && r <= 0xFF9F) {
			return true
		}
	}
	lower := strings.ToLower(q)
	if strings.Contains(lower, "id:") || strings.Contains(lower, "url:") {
		return true
	}
	for _, tok := range strings.Fields(q) {
		if (strings.HasPrefix(tok, "#") || strings.HasPrefix(tok, "@")) && len(tok) > 1 {
			return true
		}
	}
	return false
}

// NormalizeSearXNGEngines rewrites unsupported DuckDuckGo HTML engine aliases ("duckduckgo",
// "!ddg", "ddg") to "duckduckgo web" so callers do not hit the blocked HTML engine route.
func NormalizeSearXNGEngines(engines []string) []string {
	if len(engines) == 0 {
		return nil
	}
	out := make([]string, 0, len(engines))
	seen := make(map[string]bool, len(engines))
	for _, e := range engines {
		trimmed := strings.TrimSpace(e)
		if trimmed == "" {
			continue
		}
		switch strings.ToLower(trimmed) {
		case "duckduckgo", "!ddg", "ddg":
			trimmed = "duckduckgo web"
		}
		if !seen[trimmed] {
			seen[trimmed] = true
			out = append(out, trimmed)
		}
	}
	return out
}

// ClassifyTarget inspects a target string and classifies it as a Crawl4AI document_id,
// an X post URL/ID, an X user profile/@handle, or a general HTTP(S) Web URL.
func ClassifyTarget(raw string) (ClassifiedTarget, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ClassifiedTarget{}, fmt.Errorf("empty target")
	}

	if strings.HasPrefix(strings.ToLower(s), "doc:") {
		cand := strings.TrimSpace(s[4:])
		if hex64Re.MatchString(cand) {
			return ClassifiedTarget{
				Raw:        raw,
				Kind:       TargetDocumentID,
				DocumentID: strings.ToLower(cand),
			}, nil
		}
	}
	if hex64Re.MatchString(s) {
		return ClassifiedTarget{
			Raw:        raw,
			Kind:       TargetDocumentID,
			DocumentID: strings.ToLower(s),
		}, nil
	}

	if tweetIDOnlyRe.MatchString(s) {
		return ClassifiedTarget{
			Raw:     raw,
			Kind:    TargetXStatus,
			TweetID: s,
			URL:     "https://x.com/i/status/" + s,
		}, nil
	}

	if m := handleOnlyRe.FindStringSubmatch(s); len(m) == 2 {
		return ClassifiedTarget{
			Raw:    raw,
			Kind:   TargetXProfile,
			Handle: m[1],
			URL:    "https://x.com/" + m[1],
		}, nil
	}

	u, err := url.Parse(s)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return ClassifiedTarget{}, fmt.Errorf("unsupported target %q: expected http(s) URL, @handle, numeric tweet ID, or 64-char document_id", raw)
	}

	host := strings.ToLower(u.Hostname())
	if isXHost(host) {
		if m := xStatusPathRe.FindStringSubmatch(u.Path); len(m) == 3 {
			handle := m[1]
			tweetID := m[2]
			canonURL := fmt.Sprintf("https://x.com/i/status/%s", tweetID)
			if handle != "" {
				canonURL = fmt.Sprintf("https://x.com/%s/status/%s", handle, tweetID)
			}
			return ClassifiedTarget{
				Raw:     raw,
				Kind:    TargetXStatus,
				TweetID: tweetID,
				Handle:  handle,
				URL:     canonURL,
			}, nil
		}
		if m := xUserPathRe.FindStringSubmatch(u.Path); len(m) == 2 {
			candidate := m[1]
			if !reservedXPaths[strings.ToLower(candidate)] {
				return ClassifiedTarget{
					Raw:    raw,
					Kind:   TargetXProfile,
					Handle: candidate,
					URL:    "https://x.com/" + candidate,
				}, nil
			}
		}
	}

	return ClassifiedTarget{
		Raw:  raw,
		Kind: TargetWebURL,
		URL:  s,
	}, nil
}

func isXHost(host string) bool {
	switch host {
	case "x.com", "www.x.com", "mobile.x.com",
		"twitter.com", "www.twitter.com", "mobile.twitter.com":
		return true
	default:
		return false
	}
}

// DiscoveredSource describes an extracted URL with its domain and classified target kind.
type DiscoveredSource struct {
	URL    string     `json:"url"`
	Domain string     `json:"domain"`
	Kind   TargetKind `json:"kind"`
}

// DetectSearchSyntaxWarnings warns when Yahoo! Realtime-specific query operators are used
// with scope='web' (SearXNG only), where those operators are not evaluated natively.
func DetectSearchSyntaxWarnings(query string, resolvedScope string) []string {
	if resolvedScope != "web" {
		return nil
	}
	q := strings.TrimSpace(query)
	if q == "" {
		return nil
	}
	lower := strings.ToLower(q)
	if strings.Contains(lower, "id:") || strings.Contains(lower, "url:") {
		return []string{"query contains Yahoo! Realtime operators (ID:/URL:) while scope='web' is active; use scope='realtime' or 'both' to evaluate them"}
	}
	return nil
}

// ExtractDiscoveredURLs scans a decoded Yahoo! Realtime response payload and extracts
// deduplicated post URLs and shared external links (capped at maxCount).
func ExtractDiscoveredURLs(data any, maxCount int) []string {
	urls, _ := ExtractDiscoveredSources(data, maxCount)
	return urls
}

// ExtractDiscoveredSources scans a decoded Yahoo! Realtime response payload and returns
// both deduplicated URLs and structured source descriptors (url, domain, kind).
func ExtractDiscoveredSources(data any, maxCount int) ([]string, []DiscoveredSource) {
	if data == nil || maxCount <= 0 {
		return nil, nil
	}
	seen := make(map[string]bool)
	var urls []string
	var sources []DiscoveredSource
	add := func(u string) {
		u = strings.TrimRight(strings.TrimSpace(u), ".,;!?)]}＞」』】")
		if u == "" || len(urls) >= maxCount {
			return
		}
		parsed, err := url.Parse(u)
		if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
			return
		}
		h := strings.ToLower(parsed.Hostname())
		if strings.HasSuffix(h, "yimg.jp") || h == "t.co" || h == "pbs.twimg.com" || h == "abs.twimg.com" || h == "video.twimg.com" {
			return
		}
		kind := TargetWebURL
		if isXHost(h) {
			// Canonicalize X status URLs and skip bare profile tracking links in discovered_urls.
			m := xStatusPathRe.FindStringSubmatch(parsed.Path)
			if len(m) != 3 {
				return
			}
			kind = TargetXStatus
			if m[1] != "" {
				u = fmt.Sprintf("https://x.com/%s/status/%s", m[1], m[2])
			} else {
				u = fmt.Sprintf("https://x.com/i/status/%s", m[2])
			}
		}
		if seen[u] {
			return
		}
		seen[u] = true
		urls = append(urls, u)
		sources = append(sources, DiscoveredSource{
			URL:    u,
			Domain: h,
			Kind:   kind,
		})
	}

	var walk func(v any)
	walk = func(v any) {
		if len(urls) >= maxCount {
			return
		}
		switch val := v.(type) {
		case map[string]any:
			// Construct canonical X status URL if id and screen_name/user exist.
			idStr, _ := val["id"].(string)
			screenName, _ := val["user_screen_name"].(string)
			if screenName == "" {
				screenName, _ = val["screen_name"].(string)
			}
			if tweetIDOnlyRe.MatchString(idStr) {
				if screenName != "" {
					add(fmt.Sprintf("https://x.com/%s/status/%s", screenName, idStr))
				} else {
					add(fmt.Sprintf("https://x.com/i/status/%s", idStr))
				}
			}
			for _, k := range []string{"url", "expanded_url", "tweet_url", "link"} {
				if s, ok := val[k].(string); ok {
					add(s)
				}
			}
			for _, child := range val {
				walk(child)
			}
		case []any:
			for _, item := range val {
				walk(item)
			}
		case string:
			for _, match := range urlInTextRe.FindAllString(val, -1) {
				add(match)
			}
		}
	}
	walk(data)
	return urls, sources
}

type responseProvenance struct {
	CacheStatus   string
	RetrievedAt   string
	SelectionMode string
	SearchOutcome string
	Warnings      []string
	TotalChars    *int
	HasMore       *bool
	NextOffset    *int
	NextCursor    string
	HasMedia      *bool
	ReturnedCount *int
	TotalCount    *int
	Truncated     *bool
}

func extractProvenance(data any) responseProvenance {
	var p responseProvenance
	if s, ok := data.(string); ok {
		return extractMarkdownProvenance(s)
	}
	m, ok := data.(map[string]any)
	if !ok || m == nil {
		return p
	}

	// Check top-level and nested search_info for cache_status / retrieved_at / selection_mode.
	searchMaps := []map[string]any{m}
	if si, ok := m["search_info"].(map[string]any); ok && si != nil {
		searchMaps = append(searchMaps, si)
	}
	for _, sm := range searchMaps {
		if p.CacheStatus == "" {
			if s, ok := sm["cache_status"].(string); ok && s != "" {
				p.CacheStatus = s
			} else if cached, ok := sm["cached"].(bool); ok {
				if cached {
					p.CacheStatus = "HIT"
				} else {
					p.CacheStatus = "MISS"
				}
			}
		}
		if p.RetrievedAt == "" {
			for _, k := range []string{"retrieved_at", "cached_at", "stored_at", "fetched_at"} {
				if s, ok := sm[k].(string); ok && s != "" {
					p.RetrievedAt = s
					break
				}
			}
		}
		if p.SelectionMode == "" {
			if s, ok := sm["selection_mode"].(string); ok && s != "" {
				p.SelectionMode = s
			}
		}
		if p.SearchOutcome == "" {
			if s, ok := sm["outcome"].(string); ok && s != "" {
				p.SearchOutcome = s
			}
		}
		if len(p.Warnings) == 0 {
			if ws, ok := sm["warnings"].([]any); ok {
				for _, w := range ws {
					if s, ok := w.(string); ok && s != "" {
						p.Warnings = append(p.Warnings, s)
					}
				}
			}
		}
	}

	if n, ok := asInt(m["total_chars"]); ok {
		p.TotalChars = &n
	}
	if n, ok := asInt(m["next_offset"]); ok {
		p.NextOffset = &n
	}
	if b, ok := m["has_more"].(bool); ok {
		p.HasMore = &b
	}
	if b, ok := m["truncated"].(bool); ok {
		p.Truncated = &b
		if b && p.HasMore == nil {
			t := true
			p.HasMore = &t
		}
	}
	if s, ok := m["next_oldest_tweet_id"].(string); ok && s != "" {
		p.NextCursor = s
		if p.HasMore == nil {
			t := true
			p.HasMore = &t
		}
	}
	if b, ok := m["media_tweet"].(bool); ok && b {
		t := true
		p.HasMedia = &t
	} else if hasNonEmptySlice(m["media"]) || hasNonEmptySlice(m["images"]) || hasNonEmptySlice(m["videos"]) {
		t := true
		p.HasMedia = &t
	}

	for _, k := range []string{"total_count", "total_replies", "total_tweets", "total_results_available", "total"} {
		if n, ok := asInt(m[k]); ok {
			p.TotalCount = &n
			break
		}
	}
	for _, k := range []string{"returned_count", "total_results_returned"} {
		if n, ok := asInt(m[k]); ok {
			p.ReturnedCount = &n
			break
		}
	}
	if p.ReturnedCount == nil {
		for _, k := range []string{"replies", "tweets", "posts", "results"} {
			if s, ok := m[k].([]any); ok {
				n := len(s)
				p.ReturnedCount = &n
				break
			}
		}
	}

	return p
}

func extractLeadExcerpt(data any, maxRunes int) string {
	if data == nil || maxRunes <= 0 {
		return ""
	}
	var raw string
	switch v := data.(type) {
	case string:
		raw = v
	case map[string]any:
		for _, k := range []string{"content", "markdown", "text"} {
			if s, ok := v[k].(string); ok && strings.TrimSpace(s) != "" {
				raw = s
				break
			}
		}
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	runes := []rune(raw)
	if len(runes) > maxRunes {
		return string(runes[:maxRunes]) + "..."
	}
	return raw
}

func asInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case float64:
		return int(n), true
	case json.Number:
		if i, err := n.Int64(); err == nil {
			return int(i), true
		}
		return 0, false
	default:
		return 0, false
	}
}

func hasNonEmptySlice(v any) bool {
	s, ok := v.([]any)
	return ok && len(s) > 0
}

func applyTruncationHint(p *responseProvenance, requestedLimit int) {
	if p == nil || p.Truncated != nil || requestedLimit <= 0 || p.ReturnedCount == nil {
		return
	}
	if p.TotalCount != nil {
		tr := *p.TotalCount > *p.ReturnedCount
		p.Truncated = &tr
		if p.HasMore == nil {
			p.HasMore = &tr
		}
		return
	}
	if *p.ReturnedCount >= requestedLimit {
		tr := true
		p.Truncated = &tr
		if p.HasMore == nil {
			p.HasMore = &tr
		}
	}
}

var (
	xFetchedRe     = regexp.MustCompile(`\*Data fetched:\s*([0-9T:\.\-+Z]+)\s*\(([^)]+)\)`)
	xMoreRepliesRe = regexp.MustCompile(`and (\d+) more replies \(use (?:max_replies|max_items)=(\d+)`)
	xTopRepliesRe  = regexp.MustCompile(`Top Replies \((\d+)\)`)
	xReplyHeaderRe = regexp.MustCompile(`(?m)^### Reply #\d+`)
)

func extractMarkdownProvenance(text string) responseProvenance {
	var p responseProvenance
	if m := xFetchedRe.FindStringSubmatch(text); len(m) == 3 {
		p.RetrievedAt = m[1]
		if strings.Contains(strings.ToLower(m[2]), "saved") {
			p.CacheStatus = "HIT"
		} else {
			p.CacheStatus = "fetched"
		}
	}
	if m := xMoreRepliesRe.FindStringSubmatch(text); len(m) == 3 {
		var more, total int
		_, _ = fmt.Sscanf(m[1], "%d", &more)
		_, _ = fmt.Sscanf(m[2], "%d", &total)
		if total > 0 {
			p.TotalCount = &total
			ret := total - more
			if ret >= 0 {
				p.ReturnedCount = &ret
			}
			tr := more > 0
			p.Truncated = &tr
			p.HasMore = &tr
		}
	} else if m := xTopRepliesRe.FindStringSubmatch(text); len(m) == 2 {
		var total int
		_, _ = fmt.Sscanf(m[1], "%d", &total)
		if total > 0 {
			p.TotalCount = &total
		}
	}
	if p.ReturnedCount == nil {
		if replies := xReplyHeaderRe.FindAllString(text, -1); len(replies) > 0 {
			n := len(replies)
			p.ReturnedCount = &n
		}
	}
	return p
}

// normalizeXScraperMarkdown rewrites upstream X-Scraper footer hints to match webmux_read's
// parameter names (max_items and force_refresh) so clients do not send unsupported arguments.
func normalizeXScraperMarkdown(data any) any {
	s, ok := data.(string)
	if !ok {
		return data
	}
	s = strings.ReplaceAll(s, "use max_replies=", "use max_items=")
	s = strings.ReplaceAll(s, "use refresh=true", "use force_refresh=true")
	return s
}

func extractCrawlBatchMeta(data any, totalURLs int, durationMs int64) RoutingMeta {
	meta := RoutingMeta{
		TargetKind:        TargetWebURL,
		BackendsQueried:   []upstream.BackendName{upstream.BackendCrawl4AI},
		BackendsSucceeded: []upstream.BackendName{upstream.BackendCrawl4AI},
		BatchCount:        totalURLs,
		SucceededCount:    totalURLs,
		Outcome:           "success",
		DurationMs:        durationMs,
	}
	m, ok := data.(map[string]any)
	if !ok || m == nil {
		return meta
	}
	if n, ok := asInt(m["succeeded_count"]); ok {
		meta.SucceededCount = n
	}
	if n, ok := asInt(m["failed_count"]); ok {
		meta.FailedCount = n
	}
	partial, _ := m["partial_failure"].(bool)
	failedTargets := make(map[string]string)
	if results, ok := m["results"].([]any); ok {
		for _, item := range results {
			rm, ok := item.(map[string]any)
			if !ok || rm == nil {
				continue
			}
			succ, hasSucc := rm["success"].(bool)
			errMsg, _ := rm["error"].(string)
			statusCode, _ := asInt(rm["status_code"])
			if (hasSucc && !succ) || errMsg != "" || statusCode >= 400 {
				u, _ := rm["url"].(string)
				if u == "" {
					u = "unknown_url"
				}
				if errMsg == "" {
					if statusCode >= 400 {
						errMsg = fmt.Sprintf("HTTP %d", statusCode)
					} else {
						errMsg = "crawl failed"
					}
				}
				failedTargets[u] = errMsg
			}
		}
	}
	if len(failedTargets) > 0 {
		meta.FailedTargets = failedTargets
		if meta.FailedCount == 0 {
			meta.FailedCount = len(failedTargets)
		}
	}
	if meta.SucceededCount == 0 && meta.FailedCount > 0 {
		meta.Outcome = "error"
	} else if partial || meta.FailedCount > 0 {
		meta.Outcome = "partial"
	}
	return meta
}
