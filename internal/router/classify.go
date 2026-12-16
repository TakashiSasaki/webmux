package router

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"unicode"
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

// DiscoveredSource describes an extracted URL with its domain, target kind, and source backend.
type DiscoveredSource struct {
	URL           string     `json:"url"`
	Domain        string     `json:"domain"`
	Kind          TargetKind `json:"kind"`
	SourceBackend string     `json:"source_backend,omitempty"`
}

// DetectSearchSyntaxWarnings warns when Yahoo! Realtime-specific query operators are used
// with scope='web' (SearXNG only), where those operators are not evaluated natively.
func DetectSearchSyntaxWarnings(query string, resolvedScope string) []string {
	var warnings []string
	q := strings.TrimSpace(query)
	if q == "" {
		return nil
	}
	if direct := ExtractDirectQuerySources(q); len(direct) > 0 {
		warnings = append(warnings, fmt.Sprintf("query contains a direct URL (%s); call webmux_read(target=%q) to read its full content directly", direct[0].URL, direct[0].URL))
	}
	if resolvedScope == "web" {
		lower := strings.ToLower(q)
		if strings.Contains(lower, "id:") || strings.Contains(lower, "url:") {
			warnings = append(warnings, "query contains Yahoo! Realtime operators (ID:/URL:) while scope='web' is active; use scope='realtime' or 'both' to evaluate them")
		}
	}
	return warnings
}

// ExtractDirectQuerySources detects HTTP(S) URLs embedded in a search query so callers
// receive them immediately in discovered_sources for follow-up webmux_read calls.
func ExtractDirectQuerySources(query string) []DiscoveredSource {
	matches := urlInTextRe.FindAllString(query, -1)
	if len(matches) == 0 {
		return nil
	}
	seen := make(map[string]bool)
	var out []DiscoveredSource
	for _, raw := range matches {
		u := strings.TrimRight(strings.TrimSpace(raw), ".,;!?)]}＞」』】")
		ct, err := ClassifyTarget(u)
		if err != nil {
			continue
		}
		if seen[ct.URL] {
			continue
		}
		seen[ct.URL] = true
		parsed, _ := url.Parse(ct.URL)
		domain := ""
		if parsed != nil {
			domain = strings.ToLower(parsed.Hostname())
		}
		out = append(out, DiscoveredSource{
			URL:           ct.URL,
			Domain:        domain,
			Kind:          ct.Kind,
			SourceBackend: "query",
		})
	}
	return out
}

// ExtractDiscoveredURLs scans a decoded Yahoo! Realtime response payload and extracts
// deduplicated post URLs and shared external links (capped at maxCount).
func ExtractDiscoveredURLs(data any, maxCount int) []string {
	urls, _ := ExtractDiscoveredSources(data, maxCount)
	return urls
}

// ExtractDiscoveredSourcesFromResults extracts deduplicated URLs and structured sources
// from both SearXNG (web) and Yahoo! Realtime (realtime) payloads.
func ExtractDiscoveredSourcesFromResults(webData any, rtData any, maxCount int) ([]string, []DiscoveredSource) {
	if maxCount <= 0 {
		return nil, nil
	}
	seen := make(map[string]bool)
	var urls []string
	var sources []DiscoveredSource

	add := func(u string, backend string) {
		u = strings.TrimRight(strings.TrimSpace(u), ".,;!?)]}＞」』】")
		if u == "" || len(urls) >= maxCount {
			return
		}
		u = stripTrackingParams(u)
		parsed, err := url.Parse(u)
		if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
			return
		}
		h := strings.ToLower(parsed.Hostname())
		if strings.HasSuffix(h, "yimg.jp") || h == "t.co" || h == "pbs.twimg.com" || h == "abs.twimg.com" || h == "video.twimg.com" ||
			h == "img.youtube.com" || h == "i.ytimg.com" {
			return
		}
		if backend == "realtime" {
			lp := strings.ToLower(parsed.Path)
			for _, ext := range []string{".jpg", ".jpeg", ".png", ".gif", ".webp", ".svg"} {
				if strings.HasSuffix(lp, ext) {
					return
				}
			}
		}
		kind := TargetWebURL
		var tweetID string
		if isXHost(h) {
			m := xStatusPathRe.FindStringSubmatch(parsed.Path)
			if len(m) != 3 {
				return
			}
			kind = TargetXStatus
			tweetID = m[2]
			if m[1] != "" {
				u = fmt.Sprintf("https://x.com/%s/status/%s", m[1], m[2])
			} else {
				u = fmt.Sprintf("https://x.com/i/status/%s", m[2])
			}
		}
		if tweetID != "" {
			if seen["tweet:"+tweetID] {
				return
			}
			seen["tweet:"+tweetID] = true
		}
		if seen[u] {
			return
		}
		seen[u] = true
		urls = append(urls, u)
		sources = append(sources, DiscoveredSource{
			URL:           u,
			Domain:        h,
			Kind:          kind,
			SourceBackend: backend,
		})
	}

	if wm, ok := webData.(map[string]any); ok && wm != nil {
		for _, listKey := range []string{"result", "results"} {
			if arr, ok := wm[listKey].([]any); ok {
				for _, item := range arr {
					if im, ok := item.(map[string]any); ok {
						if u, ok := im["url"].(string); ok {
							add(u, "web")
						}
					}
				}
			}
		}
	}

	var extractPost func(pm map[string]any)
	extractPost = func(pm map[string]any) {
		if pm == nil || len(urls) >= maxCount {
			return
		}
		// Prefer explicit tweet URL (which usually includes the author handle) or build from post id + handle.
		if u, ok := pm["url"].(string); ok && u != "" {
			add(u, "realtime")
		}
		idStr, _ := pm["id"].(string)
		screenName, _ := pm["user_screen_name"].(string)
		if screenName == "" {
			screenName, _ = pm["screen_name"].(string)
		}
		if tweetIDOnlyRe.MatchString(idStr) {
			if screenName != "" {
				add(fmt.Sprintf("https://x.com/%s/status/%s", screenName, idStr), "realtime")
			} else {
				add(fmt.Sprintf("https://x.com/i/status/%s", idStr), "realtime")
			}
		}
		for _, k := range []string{"expanded_url", "tweet_url", "link"} {
			if s, ok := pm[k].(string); ok {
				add(s, "realtime")
			}
		}
		if rawURLs, ok := pm["urls"].([]any); ok {
			for _, uItem := range rawURLs {
				switch uv := uItem.(type) {
				case string:
					add(uv, "realtime")
				case map[string]any:
					for _, uk := range []string{"expanded_url", "url", "link"} {
						if s, ok := uv[uk].(string); ok {
							add(s, "realtime")
						}
					}
				}
			}
		}
		for _, tk := range []string{"text", "body"} {
			if txt, ok := pm[tk].(string); ok && txt != "" {
				for _, match := range urlInTextRe.FindAllString(txt, -1) {
					add(match, "realtime")
				}
			}
		}
		if qt, ok := pm["quoted_tweet"].(map[string]any); ok {
			extractPost(qt)
		}
	}

	if rtm, ok := rtData.(map[string]any); ok && rtm != nil {
		if posts, ok := rtm["posts"].([]any); ok {
			for _, item := range posts {
				if pm, ok := item.(map[string]any); ok {
					extractPost(pm)
				}
			}
		} else {
			extractPost(rtm)
		}
	} else if rta, ok := rtData.([]any); ok {
		for _, item := range rta {
			if pm, ok := item.(map[string]any); ok {
				extractPost(pm)
			}
		}
	}
	return urls, sources
}

// ExtractDiscoveredSources scans a decoded Yahoo! Realtime response payload and returns
// both deduplicated URLs and structured source descriptors (url, domain, kind).
func ExtractDiscoveredSources(data any, maxCount int) ([]string, []DiscoveredSource) {
	return ExtractDiscoveredSourcesFromResults(nil, data, maxCount)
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
	DocumentID    string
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

	if s, ok := m["document_id"].(string); ok && s != "" {
		p.DocumentID = s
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
	truncated := len(runes) > maxRunes
	cut := raw
	if truncated {
		cut = string(runes[:maxRunes])
	}

	cleaned := trimIncompleteMarkdownLink(cut)
	cleaned = trimTrailingOrphanHeading(cleaned)
	cleaned = strings.TrimRight(cleaned, " \t\r\n")
	if cleaned == "" {
		return ""
	}
	if truncated || cleaned != raw {
		return cleaned + "..."
	}
	return cleaned
}

// trimIncompleteMarkdownLink scans s for Markdown links [text](url) and trims back
// to the opening '[' if s ends inside an unclosed '[' or ']('.
func trimIncompleteMarkdownLink(s string) string {
	openBracket := -1
	inParen := false
	parenDepth := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
			continue
		}
		if inParen {
			switch s[i] {
			case '(':
				parenDepth++
			case ')':
				parenDepth--
				if parenDepth == 0 {
					inParen = false
					openBracket = -1
				}
			}
			continue
		}
		if openBracket >= 0 {
			if s[i] == ']' {
				if i+1 < len(s) && s[i+1] == '(' {
					inParen = true
					parenDepth = 1
					i++
				} else {
					openBracket = -1
				}
			}
			continue
		}
		if s[i] == '[' {
			openBracket = i
		}
	}
	if openBracket >= 0 {
		return strings.TrimRight(s[:openBracket], " \t\r\n")
	}
	return s
}

var orphanHeadingLineRe = regexp.MustCompile(`^\s*#{1,6}(\s+.*|\s*)$`)

// trimTrailingOrphanHeading removes a trailing Markdown heading line that has no body
// text following it (provided there is preceding content).
func trimTrailingOrphanHeading(s string) string {
	for {
		trimmed := strings.TrimRight(s, " \t\r\n")
		nl := strings.LastIndexByte(trimmed, '\n')
		if nl <= 0 {
			return trimmed
		}
		lastLine := trimmed[nl+1:]
		if orphanHeadingLineRe.MatchString(lastLine) {
			s = trimmed[:nl]
			continue
		}
		return trimmed
	}
}

// stripTrackingParams removes utm_* query parameters from HTTP(S) URLs.
func stripTrackingParams(raw string) string {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.RawQuery == "" {
		return raw
	}
	q := parsed.Query()
	changed := false
	for k := range q {
		if strings.HasPrefix(strings.ToLower(k), "utm_") {
			q.Del(k)
			changed = true
		}
	}
	if !changed {
		return raw
	}
	parsed.RawQuery = q.Encode()
	return parsed.String()
}

// compactRealtimePayload recursively strips verbose Yahoo! internal UI/avatar fields and
// utm_* tracking parameters from realtime.posts (including quoted_tweet and media[].item).
func compactRealtimePayload(data any) any {
	m, ok := data.(map[string]any)
	if !ok || m == nil {
		return data
	}
	posts, ok := m["posts"].([]any)
	if !ok {
		return data
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	trimmedPosts := make([]any, 0, len(posts))
	for _, item := range posts {
		trimmedPosts = append(trimmedPosts, sanitizeRealtimeValue(item))
	}
	out["posts"] = trimmedPosts
	return out
}

func sanitizeRealtimeValue(v any) any {
	switch val := v.(type) {
	case map[string]any:
		if val == nil {
			return nil
		}
		out := make(map[string]any, len(val))
		for k, child := range val {
			switch k {
			case "detail_url", "detailUrl", "detail_quote_url", "detailQuoteUrl",
				"hashtag_urls", "hashtagUrls", "badge",
				"profile_image", "profileImage",
				"thumbnailImageUrl", "thumbnail_image_url",
				"metaImageUrl", "meta_image_url",
				"display_name_color", "displayNameColor",
				"user_icon_url", "userIconUrl", "icon_url", "iconUrl":
				continue
			}
			out[k] = sanitizeRealtimeValue(child)
		}
		return out
	case []any:
		out := make([]any, 0, len(val))
		for _, item := range val {
			out = append(out, sanitizeRealtimeValue(item))
		}
		return out
	case string:
		if (strings.HasPrefix(val, "http://") || strings.HasPrefix(val, "https://")) && strings.Contains(val, "utm_") {
			return stripTrackingParams(val)
		}
		return val
	default:
		return v
	}
}

// parseErrorValue decodes a JSON error string into a structured object when valid,
// preventing double-escaped JSON strings and redundant {"error": {...}} nesting.
func parseErrorValue(raw string) any {
	trimmed := strings.TrimSpace(raw)
	if strings.HasPrefix(trimmed, "{") && strings.HasSuffix(trimmed, "}") {
		var parsed any
		if json.Unmarshal([]byte(trimmed), &parsed) == nil {
			if m, ok := parsed.(map[string]any); ok {
				if inner, ok := m["error"].(map[string]any); ok && (len(m) == 1 || (len(m) == 2 && m["operation_id"] != nil)) {
					if opID, hasOp := m["operation_id"]; hasOp {
						if _, exists := inner["operation_id"]; !exists {
							inner["operation_id"] = opID
						}
					}
					return inner
				}
			}
			return parsed
		}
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
