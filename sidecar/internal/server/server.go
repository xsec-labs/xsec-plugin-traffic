// Package server exposes the session's captured traffic to the Agent. Desktop holds the traffic, authorizes
// targets and sends replays; the tools here only shape the arguments and the results.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/xsec-labs/xsec-plugin-traffic/sidecar/internal/mcpsdk"
	"github.com/xsec-labs/xsec-plugins/sdk/go/hostsdk"
)

const (
	ServerName = "xsec-traffic-mcp"
	Version    = "2.6.0"

	// HostTimeout covers a replay to a slow target; Desktop ends a longRunning tool call after 180 seconds.
	HostTimeout = 170 * time.Second

	methodTrafficList   = "host.net.proxy.traffic.list"
	methodTrafficGet    = "host.net.proxy.traffic.get"
	methodTrafficReplay = "host.net.proxy.traffic.replay"
)

// Server serves the traffic tools over MCP.
type Server struct {
	host *hostsdk.Client
	mcp  *mcpsdk.StdioServer
}

// New registers the tools. host answers every one of them.
func New(host *hostsdk.Client) (*Server, error) {
	if host == nil {
		return nil, errors.New("server: a Host client is required")
	}
	s := &Server{host: host, mcp: mcpsdk.NewStdioServer(
		&mcpsdk.Implementation{Name: ServerName, Version: Version},
		&mcpsdk.ServerOptions{Capabilities: &mcpsdk.ServerCapabilities{Tools: &mcpsdk.ToolCapabilities{}}},
	)}
	for _, t := range tools() {
		s.mcp.AddTool(t.descriptor, func(ctx context.Context, req *mcpsdk.CallToolRequest) (*mcpsdk.CallToolResult, error) {
			handle := hostsdk.Handle(req.Params.Meta)
			if handle == "" {
				return toolError(hostsdk.ErrNoHandle), nil
			}
			out, err := t.run(ctx, hostCall{client: s.host, handle: handle}, req.Params.Arguments)
			if err != nil {
				return toolError(err), nil
			}
			return toolResult(out)
		})
	}
	return s, nil
}

// Run serves MCP requests over transport until ctx is cancelled or EOF.
func (s *Server) Run(ctx context.Context, transport mcpsdk.Transport) error {
	return s.mcp.Run(ctx, transport)
}

// hostCall is one tool call's access to Desktop; the handle binds it to the calling session.
type hostCall struct {
	client *hostsdk.Client
	handle string
}

func (h hostCall) call(ctx context.Context, method string, params, out any) error {
	return h.client.Call(ctx, h.handle, method, params, out)
}

func toolResult(payload any) (*mcpsdk.CallToolResult, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("encode result: %w", err)
	}
	return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: string(raw)}}}, nil
}

func toolError(err error) *mcpsdk.CallToolResult {
	return &mcpsdk.CallToolResult{IsError: true, Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: err.Error()}}}
}
