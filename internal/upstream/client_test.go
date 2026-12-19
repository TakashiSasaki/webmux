package upstream

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const testCorrelationMetaKey = "webmux.moukaeritai.work/correlation_id"

func TestPoolCallToolPropagatesCorrelationAndLogsSafeBackendError(t *testing.T) {
	privateMarker := "PRIVATE_QUERY_SENTINEL"
	observedID := make(chan string, 1)
	backendHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		server := mcp.NewServer(&mcp.Implementation{Name: "fake-searxng", Version: "1"}, nil)
		type searchInput struct {
			Query string `json:"query"`
		}
		mcp.AddTool(server, &mcp.Tool{Name: "searxng_search"}, func(_ context.Context, req *mcp.CallToolRequest, _ searchInput) (*mcp.CallToolResult, any, error) {
			if id, ok := req.Params.Meta[testCorrelationMetaKey].(string); ok {
				observedID <- id
			} else {
				observedID <- ""
			}
			errorData := map[string]any{
				"error": map[string]any{
					"code":        "UPSTREAM_RATE_LIMITED",
					"reason":      "provider_rate_limited",
					"status_code": 429,
					"retryable":   true,
					"message":     privateMarker + " https://private.example/search?q=" + privateMarker,
				},
			}
			return &mcp.CallToolResult{
				IsError:           true,
				StructuredContent: errorData,
				Content:           []mcp.Content{&mcp.TextContent{Text: privateMarker}},
			}, nil, nil
		})
		return server
	}, &mcp.StreamableHTTPOptions{Stateless: true})
	backend := httptest.NewServer(backendHandler)
	defer backend.Close()

	pool := NewPool(Config{SearXNGURL: backend.URL, DefaultTimeout: 5 * time.Second})
	defer func() { _ = pool.Close() }()

	var logBuffer bytes.Buffer
	oldWriter, oldFlags := log.Writer(), log.Flags()
	log.SetOutput(&logBuffer)
	log.SetFlags(0)
	t.Cleanup(func() {
		log.SetOutput(oldWriter)
		log.SetFlags(oldFlags)
	})

	out, err := pool.CallTool(context.Background(), BackendSearXNG, "searxng_search", map[string]any{"query": privateMarker})
	if err != nil {
		t.Fatalf("CallTool returned transport error: %v", err)
	}
	if out == nil || !out.IsError {
		t.Fatalf("expected an upstream tool error, got %#v", out)
	}

	var correlationID string
	select {
	case correlationID = <-observedID:
	case <-time.After(2 * time.Second):
		t.Fatal("upstream MCP handler did not receive the tool call")
	}
	if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(correlationID) {
		t.Fatalf("expected opaque 128-bit correlation id in upstream MCP metadata, got %q", correlationID)
	}

	var backendEvent map[string]any
	for _, line := range strings.Split(logBuffer.String(), "\n") {
		marker := strings.Index(line, "backend_call ")
		if marker < 0 {
			continue
		}
		if json.Unmarshal([]byte(line[marker+len("backend_call "):]), &backendEvent) == nil {
			break
		}
	}
	if backendEvent == nil {
		t.Fatal("expected a structured backend_call log entry")
	}
	if backendEvent["correlation_id"] != correlationID {
		t.Fatalf("log correlation ID did not match downstream metadata: %#v", backendEvent)
	}
	if backendEvent["backend"] != string(BackendSearXNG) || backendEvent["tool"] != "searxng_search" {
		t.Fatalf("expected backend and tool names in log: %#v", backendEvent)
	}
	if backendEvent["outcome"] != "tool_error" || backendEvent["error_code"] != "UPSTREAM_RATE_LIMITED" || backendEvent["error_reason"] != "provider_rate_limited" {
		t.Fatalf("expected normalized error code/reason in log: %#v", backendEvent)
	}
	if backendEvent["status_code"] != float64(429) || backendEvent["retryable"] != true {
		t.Fatalf("expected safe HTTP status and retryability in log: %#v", backendEvent)
	}
	if strings.Contains(logBuffer.String(), privateMarker) || strings.Contains(logBuffer.String(), "private.example") {
		t.Fatal("backend log leaked tool arguments, URLs, or error message content")
	}
}

func TestBackendCallLogNormalizesUnknownStructuredErrorFields(t *testing.T) {
	const privateMarker = "PRIVATE_QUERY_SENTINEL"
	const correlationID = "fedcba9876543210fedcba9876543210"
	const operationID = "0123456789abcdef0123456789abcdef"

	var logBuffer bytes.Buffer
	oldWriter, oldFlags := log.Writer(), log.Flags()
	log.SetOutput(&logBuffer)
	log.SetFlags(0)
	t.Cleanup(func() {
		log.SetOutput(oldWriter)
		log.SetFlags(oldFlags)
	})

	logBackendCall(correlationID, BackendCrawl4AI, "crawl4ai_search", &CallOutput{
		IsError: true,
		StructuredContent: map[string]any{
			"error": map[string]any{
				"code":         "UPSTREAM_PRIVATE_QUERY_SENTINEL",
				"reason":       "provider_PRIVATE_QUERY_SENTINEL",
				"status_code":  500,
				"retryable":    false,
				"operation_id": operationID,
			},
		},
	}, nil, time.Millisecond)

	var backendEvent map[string]any
	for _, line := range strings.Split(logBuffer.String(), "\n") {
		marker := strings.Index(line, "backend_call ")
		if marker < 0 {
			continue
		}
		if json.Unmarshal([]byte(line[marker+len("backend_call "):]), &backendEvent) == nil {
			break
		}
	}
	if backendEvent == nil {
		t.Fatal("expected a structured backend_call log entry")
	}
	if strings.Contains(logBuffer.String(), privateMarker) {
		t.Fatalf("backend log leaked a backend-provided error token: %s", logBuffer.String())
	}
	if backendEvent["error_code"] != "upstream_tool_error" || backendEvent["error_reason"] != "unclassified" {
		t.Fatalf("expected generic fields for unknown backend error tokens, got %#v", backendEvent)
	}
	if strings.Contains(logBuffer.String(), operationID) {
		t.Fatalf("backend log leaked backend operation ID value: %s", logBuffer.String())
	}
	if _, exists := backendEvent["backend_operation_id"]; exists {
		t.Fatalf("backend operation ID must not be logged: %#v", backendEvent)
	}
	if backendEvent["correlation_id"] != correlationID {
		t.Fatalf("expected the common correlation ID to remain in the log: %#v", backendEvent)
	}
}
