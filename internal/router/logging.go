package router

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/TakashiSasaki/webmux/internal/upstream"
)

type rpcLogMeta struct {
	ID      any      `json:"id,omitempty"`
	Method  string   `json:"method"`
	Tool    string   `json:"tool,omitempty"`
	ArgKeys []string `json:"arg_keys,omitempty"`
}

type statusCaptureWriter struct {
	http.ResponseWriter
	status int
	sample bytes.Buffer
}

func (w *statusCaptureWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusCaptureWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	if w.sample.Len() < 4096 {
		rem := 4096 - w.sample.Len()
		if len(b) > rem {
			_, _ = w.sample.Write(b[:rem])
		} else {
			_, _ = w.sample.Write(b)
		}
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusCaptureWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func isQuietLoggingEnabled() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv("MCP_LOG_QUIET")))
	return v == "1" || v == "true" || v == "yes"
}

// wrapMCPLogging logs MCP JSON-RPC calls to stderr without ever recording argument values.
// When MCP_LOG_QUIET=1, routine 2xx discovery/handshake calls are suppressed while all
// tools/call invocations and any HTTP/RPC/tool errors are always logged.
func wrapMCPLogging(next http.Handler) http.Handler {
	quiet := isQuietLoggingEnabled()

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			next.ServeHTTP(w, r)
			return
		}

		start := time.Now()
		bodyBytes, err := io.ReadAll(io.LimitReader(r.Body, 2<<20))
		_ = r.Body.Close()
		if err != nil {
			http.Error(w, "failed to read request body", http.StatusBadRequest)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(bodyBytes))

		meta := parseRPCLogMeta(bodyBytes)
		correlationID := ""
		if meta.Method == "tools/call" || meta.Method == "resources/read" {
			correlatedContext, id, idErr := upstream.EnsureCorrelationID(r.Context())
			if idErr != nil {
				log.Printf("correlation_id_generation_failed method=%s", meta.Method)
			} else {
				r = r.WithContext(correlatedContext)
				correlationID = id
			}
		}
		rec := &statusCaptureWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)

		outcome := classifyOutcome(rec.status, rec.sample.Bytes())
		if quiet && rec.status < 400 && outcome == "ok" && isRoutineDiscoveryMethod(meta.Method) {
			return
		}

		entry := map[string]any{
			"method":  meta.Method,
			"http":    rec.status,
			"outcome": outcome,
			"ms":      time.Since(start).Milliseconds(),
		}
		if correlationID != "" {
			entry["correlation_id"] = correlationID
		}
		if meta.ID != nil {
			entry["id"] = meta.ID
		}
		if meta.Tool != "" {
			entry["tool"] = meta.Tool
		}
		if len(meta.ArgKeys) > 0 {
			entry["arg_keys"] = meta.ArgKeys
		}

		if encoded, mErr := json.Marshal(entry); mErr == nil {
			log.Printf("mcp_call %s", string(encoded))
		}
	})
}

func parseRPCLogMeta(raw []byte) rpcLogMeta {
	var envelope struct {
		ID     any             `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return rpcLogMeta{Method: "invalid_json"}
	}
	meta := rpcLogMeta{
		ID:     envelope.ID,
		Method: envelope.Method,
	}
	if envelope.Method == "tools/call" && len(envelope.Params) > 0 {
		var tp struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if json.Unmarshal(envelope.Params, &tp) == nil {
			meta.Tool = tp.Name
			if len(tp.Arguments) > 0 {
				keys := make([]string, 0, len(tp.Arguments))
				for k := range tp.Arguments {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				meta.ArgKeys = keys
			}
		}
	}
	return meta
}

func classifyOutcome(status int, sample []byte) string {
	if status >= 400 {
		return "http_error"
	}
	if bytes.Contains(sample, []byte(`"isError":true`)) || bytes.Contains(sample, []byte(`"isError": true`)) {
		return "tool_error"
	}
	if bytes.Contains(sample, []byte(`"jsonrpc":"2.0","error":`)) || bytes.Contains(sample, []byte(`"error":{"code":`)) {
		return "rpc_error"
	}
	return "ok"
}

func isRoutineDiscoveryMethod(method string) bool {
	switch method {
	case "initialize", "notifications/initialized", "server/discover",
		"tools/list", "resources/list", "skills/list", "ping":
		return true
	default:
		return false
	}
}
