package router

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMCPCallLogOmitsForwardedClientIP(t *testing.T) {
	const privateHeaderMarker = "PRIVATE_HEADER_SENTINEL"

	var logBuffer bytes.Buffer
	oldWriter, oldFlags := log.Writer(), log.Flags()
	log.SetOutput(&logBuffer)
	log.SetFlags(0)
	t.Cleanup(func() {
		log.SetOutput(oldWriter)
		log.SetFlags(oldFlags)
	})

	handler := wrapMCPLogging(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{}}`))
	}))
	request := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"webmux_search","arguments":{}}}`,
	))
	request.Header.Set("X-Forwarded-For", privateHeaderMarker)
	response := httptest.NewRecorder()

	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("expected HTTP 200, got %d", response.Code)
	}

	logged := logBuffer.String()
	if strings.Contains(logged, privateHeaderMarker) {
		t.Fatalf("Webmux application log leaked X-Forwarded-For: %s", logged)
	}
	var event map[string]any
	for _, line := range strings.Split(logged, "\n") {
		marker := strings.Index(line, "mcp_call ")
		if marker < 0 {
			continue
		}
		if json.Unmarshal([]byte(line[marker+len("mcp_call "):]), &event) == nil {
			break
		}
	}
	if event == nil {
		t.Fatal("expected a structured mcp_call log entry")
	}
	if _, exists := event["client"]; exists {
		t.Fatalf("Webmux application log must not contain a raw client field: %#v", event)
	}
}
