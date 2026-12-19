package router

import (
	"context"
	"fmt"

	"github.com/TakashiSasaki/webmux/internal/upstream"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func withCorrelationID[In any](
	handler func(context.Context, *mcp.CallToolRequest, In) (*mcp.CallToolResult, any, error),
) func(context.Context, *mcp.CallToolRequest, In) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, req *mcp.CallToolRequest, input In) (*mcp.CallToolResult, any, error) {
		correlatedContext, _, err := upstream.EnsureCorrelationID(ctx)
		if err != nil {
			return nil, nil, fmt.Errorf("create correlation ID: %w", err)
		}
		return handler(correlatedContext, req, input)
	}
}
