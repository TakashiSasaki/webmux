package router_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TakashiSasaki/webmux/internal/router"
	"github.com/TakashiSasaki/webmux/internal/upstream"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const testWebmuxCorrelationKey = "webmux.moukaeritai.work/correlation_id"

type observedBackendCorrelation struct {
	backend string
	id      string
}

type synchronizedLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *synchronizedLogBuffer) Write(data []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(data)
}

func (b *synchronizedLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestWebmuxSharesOpaqueCorrelationAcrossBackendFanout(t *testing.T) {
	t.Setenv("MCP_LOG_QUIET", "1")
	const querySentinel = "PRIVATE_QUERY_SENTINEL"
	const clientSuppliedID = "fedcba9876543210fedcba9876543210"
	observed := make(chan observedBackendCorrelation, 2)

	searx := buildMockUpstreamServer(t, "mock-searxng", func(server *mcp.Server) {
		type searchInput struct {
			Query      string   `json:"query"`
			MaxResults int      `json:"max_results,omitempty"`
			Engines    []string `json:"engines,omitempty"`
		}
		mcp.AddTool(server, &mcp.Tool{Name: "searxng_search"}, func(_ context.Context, req *mcp.CallToolRequest, _ searchInput) (*mcp.CallToolResult, any, error) {
			observed <- observedBackendCorrelation{backend: "searxng", id: stringMetaValue(req.Params.Meta, testWebmuxCorrelationKey)}
			payload := `{"results":[{"title":"fixture","url":"https://do-not-log.example/path"}],"search_info":{"outcome":"success"}}`
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: payload}}}, nil, nil
		})
	})
	defer searx.Close()

	yahoo := buildMockUpstreamServer(t, "mock-yahoo-realtime", func(server *mcp.Server) {
		type searchInput struct {
			P       string `json:"p"`
			MD      string `json:"md,omitempty"`
			Results int    `json:"results,omitempty"`
		}
		mcp.AddTool(server, &mcp.Tool{Name: "search_realtime_posts"}, func(_ context.Context, req *mcp.CallToolRequest, _ searchInput) (*mcp.CallToolResult, any, error) {
			observed <- observedBackendCorrelation{backend: "yahoo-realtime", id: stringMetaValue(req.Params.Meta, testWebmuxCorrelationKey)}
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: `{"posts":[]}`}}}, nil, nil
		})
	})
	defer yahoo.Close()

	pool := upstream.NewPool(upstream.Config{
		SearXNGURL:       searx.URL,
		YahooRealtimeURL: yahoo.URL,
		DefaultTimeout:   5 * time.Second,
	})
	defer func() { _ = pool.Close() }()
	rt, err := router.NewRouter(pool)
	if err != nil {
		t.Fatalf("NewRouter: %v", err)
	}
	handler, err := rt.NewHTTPHandler()
	if err != nil {
		t.Fatalf("NewHTTPHandler: %v", err)
	}
	webmux := httptest.NewServer(handler)
	defer webmux.Close()

	logs := &synchronizedLogBuffer{}
	oldWriter, oldFlags := log.Writer(), log.Flags()
	log.SetOutput(logs)
	log.SetFlags(0)
	t.Cleanup(func() {
		log.SetOutput(oldWriter)
		log.SetFlags(oldFlags)
	})

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "correlation-test", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: webmux.URL + "/mcp", DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatalf("connect webmux: %v", err)
	}
	defer func() { _ = session.Close() }()

	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Meta:      mcp.Meta{testWebmuxCorrelationKey: clientSuppliedID},
		Name:      "webmux_search",
		Arguments: map[string]any{"query": querySentinel, "scope": "both", "engines": []string{"bing"}},
	})
	if err != nil || result == nil || result.IsError {
		var errorCode string
		failedBackendCount := 0
		if result != nil && len(result.Content) > 0 {
			if text, ok := result.Content[0].(*mcp.TextContent); ok {
				var payload map[string]any
				if json.Unmarshal([]byte(text.Text), &payload) == nil {
					if errorFields, ok := payload["error"].(map[string]any); ok {
						errorCode, _ = errorFields["code"].(string)
					}
					if routing, ok := payload["routing"].(map[string]any); ok {
						if failed, ok := routing["backends_failed"].(map[string]any); ok {
							failedBackendCount = len(failed)
						}
					}
				}
			}
		}
		t.Fatalf("webmux_search failed: transport_error=%t error_code=%q failed_backend_count=%d", err != nil, errorCode, failedBackendCount)
	}

	seen := make(map[string]string, 2)
	for range 2 {
		select {
		case item := <-observed:
			seen[item.backend] = item.id
		case <-time.After(2 * time.Second):
			t.Fatal("both backends did not receive the tool call")
		}
	}
	id := seen["searxng"]
	if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(id) || seen["yahoo-realtime"] != id {
		t.Fatalf("expected one generated ID shared by both backends, got %#v", seen)
	}
	if id == clientSuppliedID {
		t.Fatal("webmux reused an untrusted client-supplied correlation ID")
	}

	var webmuxCall map[string]any
	backendEvents := make(map[string]map[string]any)
	for _, line := range strings.Split(logs.String(), "\n") {
		for _, marker := range []string{"mcp_call ", "backend_call "} {
			position := strings.Index(line, marker)
			if position < 0 {
				continue
			}
			var event map[string]any
			if json.Unmarshal([]byte(line[position+len(marker):]), &event) != nil {
				continue
			}
			if marker == "mcp_call " && event["method"] == "tools/call" && event["tool"] == "webmux_search" {
				webmuxCall = event
			}
			if marker == "backend_call " && event["correlation_id"] == id {
				if backend, ok := event["backend"].(string); ok {
					backendEvents[backend] = event
				}
			}
		}
	}
	if webmuxCall == nil || webmuxCall["correlation_id"] != id {
		t.Fatalf("webmux mcp_call log did not share backend correlation ID: %#v", webmuxCall)
	}
	if len(backendEvents) != 2 {
		t.Fatalf("expected a backend_call record for each backend, got %#v", backendEvents)
	}
	if strings.Contains(logs.String(), querySentinel) || strings.Contains(logs.String(), "do-not-log.example") || strings.Contains(logs.String(), clientSuppliedID) {
		t.Fatal("correlation logs leaked the search term, URL, or client-provided metadata")
	}
}

func stringMetaValue(meta mcp.Meta, key string) string {
	value, _ := meta[key].(string)
	return value
}
