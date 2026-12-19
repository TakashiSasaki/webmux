package upstream

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/TakashiSasaki/webmux/internal/version"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// BackendName identifies one of the managed upstream MCP backends.
type BackendName string

const (
	BackendSearXNG       BackendName = "searxng"
	BackendYahooRealtime BackendName = "yahoo-realtime"
	BackendXScraper      BackendName = "x-scraper"
	BackendCrawl4AI      BackendName = "crawl4ai"
)

// Config holds the Streamable HTTP MCP endpoints and timeouts for upstream services.
type Config struct {
	SearXNGURL       string
	YahooRealtimeURL string
	XScraperURL      string
	Crawl4AIURL      string
	DefaultTimeout   time.Duration
}

// DefaultConfig returns a Config populated from environment variables with
// localhost defaults matching the host deployment layout.
func DefaultConfig() Config {
	return Config{
		SearXNGURL:       envOrDefault("WEBMUX_SEARXNG_URL", "http://127.0.0.1:8781/mcp"),
		YahooRealtimeURL: envOrDefault("WEBMUX_YAHOO_REALTIME_URL", "http://127.0.0.1:8799/mcp"),
		XScraperURL:      envOrDefault("WEBMUX_X_SCRAPER_URL", "http://127.0.0.1:8782/mcp"),
		Crawl4AIURL:      envOrDefault("WEBMUX_CRAWL4AI_URL", "http://127.0.0.1:8784/mcp"),
		DefaultTimeout:   45 * time.Second,
	}
}

func envOrDefault(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

// ImageBlock carries an inline multimodal image returned by an upstream MCP tool.
type ImageBlock struct {
	Data     []byte `json:"-"`
	MIMEType string `json:"mime_type"`
}

// CallOutput represents a normalized upstream MCP tool response.
type CallOutput struct {
	Backend           BackendName    `json:"backend"`
	Tool              string         `json:"tool"`
	IsError           bool           `json:"is_error,omitempty"`
	Data              any            `json:"data,omitempty"`
	StructuredContent any            `json:"structured_content,omitempty"`
	Images            []ImageBlock   `json:"images,omitempty"`
	Meta              map[string]any `json:"meta,omitempty"`
	DurationMs        int64          `json:"duration_ms"`
}

// Caller abstracts upstream MCP tool invocation for production and testing.
type Caller interface {
	CallTool(ctx context.Context, backend BackendName, tool string, args map[string]any) (*CallOutput, error)
	Endpoints() map[BackendName]string
}

type backendConn struct {
	endpoint string
	mu       sync.Mutex
	session  *mcp.ClientSession
}

// Pool manages reusable MCP client sessions to the upstream Streamable HTTP servers.
type Pool struct {
	cfg        Config
	httpClient *http.Client
	backends   map[BackendName]*backendConn
}

// NewPool creates a new upstream MCP client pool.
func NewPool(cfg Config) *Pool {
	timeout := cfg.DefaultTimeout
	if timeout <= 0 {
		timeout = 45 * time.Second
	}
	cfg.DefaultTimeout = timeout

	transport := &http.Transport{
		MaxIdleConns:        64,
		MaxIdleConnsPerHost: 16,
		IdleConnTimeout:     90 * time.Second,
	}

	return &Pool{
		cfg: cfg,
		httpClient: &http.Client{
			Transport: transport,
		},
		backends: map[BackendName]*backendConn{
			BackendSearXNG:       {endpoint: cfg.SearXNGURL},
			BackendYahooRealtime: {endpoint: cfg.YahooRealtimeURL},
			BackendXScraper:      {endpoint: cfg.XScraperURL},
			BackendCrawl4AI:      {endpoint: cfg.Crawl4AIURL},
		},
	}
}

// Endpoints returns the configured endpoint URLs by backend name.
func (p *Pool) Endpoints() map[BackendName]string {
	out := make(map[BackendName]string, len(p.backends))
	for k, v := range p.backends {
		out[k] = v.endpoint
	}
	return out
}

// Close closes any active cached MCP client sessions.
func (p *Pool) Close() error {
	for _, bc := range p.backends {
		bc.mu.Lock()
		sess := bc.session
		bc.session = nil
		bc.mu.Unlock()
		if sess != nil {
			_ = sess.Close()
		}
	}
	return nil
}

func (p *Pool) getOrConnect(ctx context.Context, bc *backendConn) (*mcp.ClientSession, error) {
	bc.mu.Lock()
	if bc.session != nil {
		sess := bc.session
		bc.mu.Unlock()
		return sess, nil
	}
	bc.mu.Unlock()

	client := mcp.NewClient(&mcp.Implementation{
		Name:    "webmux",
		Version: version.String(),
	}, nil)

	ct := &mcp.StreamableClientTransport{
		Endpoint:             bc.endpoint,
		HTTPClient:           p.httpClient,
		DisableStandaloneSSE: true,
		MaxRetries:           1,
	}
	sess, err := client.Connect(ctx, ct, nil)
	if err != nil {
		return nil, err
	}

	bc.mu.Lock()
	if bc.session == nil {
		bc.session = sess
		bc.mu.Unlock()
		return sess, nil
	}
	existing := bc.session
	bc.mu.Unlock()
	_ = sess.Close()
	return existing, nil
}

func (p *Pool) invalidateSession(bc *backendConn, target *mcp.ClientSession) {
	bc.mu.Lock()
	if bc.session == target {
		bc.session = nil
	}
	bc.mu.Unlock()
	if target != nil {
		_ = target.Close()
	}
}

// CallTool invokes a tool on the named upstream MCP backend, reconnecting once if a
// cached session encounters a stale transport error. Each call carries an opaque
// correlation ID in MCP _meta and emits a privacy-safe backend_call log record.
func (p *Pool) CallTool(ctx context.Context, backend BackendName, tool string, args map[string]any) (*CallOutput, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	started := time.Now()
	callCtx := ctx
	var cancel context.CancelFunc
	if _, hasDeadline := ctx.Deadline(); !hasDeadline && p.cfg.DefaultTimeout > 0 {
		callCtx, cancel = context.WithTimeout(ctx, p.cfg.DefaultTimeout)
		defer cancel()
	}
	callCtx, correlationID, idErr := EnsureCorrelationID(callCtx)
	if idErr != nil {
		callErr := fmt.Errorf("generate correlation ID: %w", idErr)
		logBackendCall("", backend, tool, nil, callErr, time.Since(started))
		return nil, callErr
	}

	out, callErr := p.callTool(callCtx, backend, tool, args)
	logBackendCall(correlationID, backend, tool, out, callErr, time.Since(started))
	return out, callErr
}

func (p *Pool) callTool(ctx context.Context, backend BackendName, tool string, args map[string]any) (*CallOutput, error) {
	bc, ok := p.backends[backend]
	if !ok || strings.TrimSpace(bc.endpoint) == "" {
		return nil, fmt.Errorf("backend %q is not configured", backend)
	}

	sess, err := p.getOrConnect(ctx, bc)
	if err != nil {
		return nil, fmt.Errorf("connect %s (%s): %w", backend, bc.endpoint, err)
	}

	params := &mcp.CallToolParams{
		Meta:      mcp.Meta{CorrelationMetaKey: correlationIDFromContext(ctx)},
		Name:      tool,
		Arguments: args,
	}
	start := time.Now()
	res, err := sess.CallTool(ctx, params)
	if err != nil && ctx.Err() == nil {
		// Reconnect once in case the upstream stateless/stateful session reset.
		p.invalidateSession(bc, sess)
		sess, err = p.getOrConnect(ctx, bc)
		if err != nil {
			return nil, fmt.Errorf("reconnect %s (%s): %w", backend, bc.endpoint, err)
		}
		res, err = sess.CallTool(ctx, params)
	}
	if err != nil {
		return nil, fmt.Errorf("call %s.%s: %w", backend, tool, err)
	}

	return NormalizeCallToolResult(backend, tool, res, time.Since(start)), nil
}

func logBackendCall(correlationID string, backend BackendName, tool string, out *CallOutput, err error, duration time.Duration) {
	entry := map[string]any{
		"event":       "backend_call",
		"backend":     backend,
		"tool":        tool,
		"outcome":     "success",
		"duration_ms": duration.Milliseconds(),
	}
	if IsValidCorrelationID(correlationID) {
		entry["correlation_id"] = correlationID
	}
	if err != nil {
		entry["outcome"] = "rpc_error"
		code, reason, retryable := safeTransportError(err)
		entry["error_code"] = code
		entry["error_reason"] = reason
		entry["retryable"] = retryable
	} else if out == nil {
		entry["outcome"] = "empty_response"
		entry["error_code"] = "upstream_empty_response"
		entry["error_reason"] = "empty_response"
	} else if out.IsError {
		entry["outcome"] = "tool_error"
		for key, value := range safeBackendErrorFields(out) {
			entry[key] = value
		}
	}
	encoded, marshalErr := json.Marshal(entry)
	if marshalErr == nil {
		log.Printf("backend_call %s", encoded)
	}
}

// These identifiers are fixed values emitted by the owned upstreams. Unknown
// backend-provided tokens fall back to the generic fields below.
var safeBackendErrorCodes = map[string]struct{}{
	"BACKEND_CONFIGURATION":      {},
	"BACKEND_HTTP_ERROR":         {},
	"BACKEND_UNAVAILABLE":        {},
	"ENGINE_UNAVAILABLE":         {},
	"ENGINE_UNSUPPORTED":         {},
	"INTERNAL_ERROR":             {},
	"INVALID_ARGUMENTS":          {},
	"INVALID_BACKEND_RESPONSE":   {},
	"MISSING_RESULTS":            {},
	"QUERY_TOO_LONG":             {},
	"UPSTREAM_ACCESS_DENIED":     {},
	"UPSTREAM_API_ERROR":         {},
	"UPSTREAM_CAPTCHA":           {},
	"UPSTREAM_ENGINE_FAILURE":    {},
	"UPSTREAM_QUERY_UNSUPPORTED": {},
	"UPSTREAM_RATE_LIMITED":      {},
	"UPSTREAM_TIMEOUT":           {},
	"invalid_tweet_url":          {},
	"profile_unavailable":        {},
	"rate_limited":               {},
	"upstream_cancelled":         {},
	"upstream_error":             {},
	"upstream_http_error":        {},
	"upstream_timeout":           {},
	"upstream_transport_error":   {},
}

var safeBackendErrorReasons = map[string]struct{}{
	"context_cancelled":     {},
	"cooldown_active":       {},
	"deadline_exceeded":     {},
	"http_status":           {},
	"invalid_target":        {},
	"provider_rate_limited": {},
	"request_failed":        {},
	"upstream_500":          {},
}

func safeBackendErrorFields(out *CallOutput) map[string]any {
	fields := map[string]any{
		"error_code":   "upstream_tool_error",
		"error_reason": "unclassified",
	}
	if out == nil {
		return fields
	}
	candidates := []any{out.StructuredContent, out.Data, out.Meta}
	for _, candidate := range candidates {
		root, ok := candidate.(map[string]any)
		if !ok {
			continue
		}
		for _, key := range []string{"error", "searxng.moukaeritai.work/error"} {
			if nested, ok := root[key].(map[string]any); ok {
				root = nested
				break
			}
		}
		if code := safeErrorToken(root["code"], safeBackendErrorCodes); code != "" {
			fields["error_code"] = code
		}
		if reason := safeErrorToken(root["reason"], safeBackendErrorReasons); reason != "" {
			fields["error_reason"] = reason
		}
		if status, ok := safeHTTPStatus(root["status_code"]); ok {
			fields["status_code"] = status
		}
		if retryable, ok := root["retryable"].(bool); ok {
			fields["retryable"] = retryable
		}
	}
	return fields
}

func safeErrorToken(value any, allowed map[string]struct{}) string {
	token, ok := value.(string)
	if !ok {
		return ""
	}
	if _, ok := allowed[token]; !ok {
		return ""
	}
	return token
}

func safeHTTPStatus(value any) (int, bool) {
	var status int
	switch number := value.(type) {
	case int:
		status = number
	case int32:
		status = int(number)
	case int64:
		status = int(number)
	case float64:
		if number != float64(int(number)) {
			return 0, false
		}
		status = int(number)
	case json.Number:
		parsed, err := number.Int64()
		if err != nil {
			return 0, false
		}
		status = int(parsed)
	default:
		return 0, false
	}
	return status, status >= 100 && status <= 599
}

// NormalizeCallToolResult extracts structured or JSON-decoded data from an MCP CallToolResult
// so router responses remain clean structured JSON rather than double-encoded JSON strings.
func NormalizeCallToolResult(backend BackendName, tool string, res *mcp.CallToolResult, elapsed time.Duration) *CallOutput {
	out := &CallOutput{
		Backend:    backend,
		Tool:       tool,
		DurationMs: elapsed.Milliseconds(),
	}
	if res == nil {
		return out
	}
	out.IsError = res.IsError
	if len(res.Meta) > 0 {
		out.Meta = res.Meta
	}

	if res.StructuredContent != nil {
		out.StructuredContent = res.StructuredContent
		if backend != BackendXScraper {
			out.Data = res.StructuredContent
			return out
		}
	}

	var texts []string
	var extraBlocks []map[string]any
	for _, c := range res.Content {
		switch v := c.(type) {
		case *mcp.TextContent:
			texts = append(texts, v.Text)
		case *mcp.ImageContent:
			out.Images = append(out.Images, ImageBlock{
				Data:     v.Data,
				MIMEType: v.MIMEType,
			})
		default:
			raw, err := json.Marshal(c)
			if err == nil {
				var decoded any
				if json.Unmarshal(raw, &decoded) == nil {
					extraBlocks = append(extraBlocks, map[string]any{
						"type":    "content",
						"content": decoded,
					})
				}
			}
		}
	}

	if len(texts) == 1 && len(extraBlocks) == 0 {
		trimmed := strings.TrimSpace(texts[0])
		if (strings.HasPrefix(trimmed, "{") && strings.HasSuffix(trimmed, "}")) ||
			(strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]")) {
			var parsed any
			if err := json.Unmarshal([]byte(trimmed), &parsed); err == nil {
				out.Data = parsed
				return out
			}
		}
		out.Data = texts[0]
		return out
	}

	if len(extraBlocks) == 0 {
		out.Data = strings.Join(texts, "\n")
		return out
	}

	out.Data = map[string]any{
		"text":   strings.Join(texts, "\n"),
		"blocks": extraBlocks,
	}
	return out
}
