package router

import (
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

// ExtractDiscoveredURLs scans a decoded Yahoo! Realtime response payload and extracts
// deduplicated post URLs and shared external links (capped at maxCount) so agents can
// follow up directly with webmux_read.
func ExtractDiscoveredURLs(data any, maxCount int) []string {
	if data == nil || maxCount <= 0 {
		return nil
	}
	seen := make(map[string]bool)
	var out []string
	add := func(u string) {
		u = strings.TrimRight(strings.TrimSpace(u), ".,;!?)]}＞」』】")
		if u == "" || seen[u] || len(out) >= maxCount {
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
		if isXHost(h) {
			// Canonicalize X status URLs and skip bare profile tracking links in discovered_urls.
			m := xStatusPathRe.FindStringSubmatch(parsed.Path)
			if len(m) != 3 {
				return
			}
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
		out = append(out, u)
	}

	var walk func(v any)
	walk = func(v any) {
		if len(out) >= maxCount {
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
	return out
}
