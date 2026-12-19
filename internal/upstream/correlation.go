package upstream

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net"
	"regexp"
)

// CorrelationMetaKey is the namespaced MCP _meta key used to carry an opaque
// Webmux request identifier to downstream backends. It is tracing metadata, not
// authentication or authorization data.
const CorrelationMetaKey = "webmux.moukaeritai.work/correlation_id"

type correlationIDContextKey struct{}

var correlationIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

// NewCorrelationID returns an opaque, random 128-bit identifier with no input-derived data.
func NewCorrelationID() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

// IsValidCorrelationID accepts only the lowercase 128-bit hex form produced by NewCorrelationID.
func IsValidCorrelationID(id string) bool {
	return correlationIDPattern.MatchString(id)
}

// EnsureCorrelationID returns a context containing a valid correlation ID,
// generating a fresh ID when none is present or the context value is invalid.
func EnsureCorrelationID(ctx context.Context) (context.Context, string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if id, ok := ctx.Value(correlationIDContextKey{}).(string); ok && IsValidCorrelationID(id) {
		return ctx, id, nil
	}
	id, err := NewCorrelationID()
	if err != nil {
		return ctx, "", err
	}
	return context.WithValue(ctx, correlationIDContextKey{}, id), id, nil
}

func correlationIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	id, _ := ctx.Value(correlationIDContextKey{}).(string)
	if !IsValidCorrelationID(id) {
		return ""
	}
	return id
}

func safeTransportError(err error) (code, reason string, retryable bool) {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "upstream_timeout", "deadline_exceeded", true
	case errors.Is(err, context.Canceled):
		return "upstream_cancelled", "context_cancelled", false
	}
	var networkError net.Error
	if errors.As(err, &networkError) {
		return "upstream_transport_error", "network_error", true
	}
	return "upstream_mcp_error", "rpc_or_transport_error", true
}
