package hostrpc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"time"
)

const (
	EnvRPCURL            = "XSEC_HOST_RPC_URL"
	EnvLegacyRPCEndpoint = "XSEC_PLUGIN_HOST_RPC_ENDPOINT"

	MethodContextResolve          = "host.context.resolve"
	MethodNetProxyTrafficGet      = "host.net.proxy.traffic.get"
	MethodNetProxyTargetAuthorize = "host.net.proxy.target.authorize"
	MethodNetProxyEndpointResolve = "host.net.proxy.endpoint.resolve"

	defaultTimeout  = 15 * time.Second
	maxResponseSize = 2 << 20
)

// RPCError represents a JSON-RPC 2.0 error returned by the Desktop Host.
type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *RPCError) Error() string {
	return fmt.Sprintf("host rpc error %d: %s", e.Code, e.Message)
}

// HostContext is the verified identity returned by host.context.resolve.
type HostContext struct {
	PluginID        string   `json:"pluginId"`
	ProjectID       string   `json:"projectId"`
	SessionID       string   `json:"sessionId"`
	AssignmentID    string   `json:"assignmentId"`
	LeaseGeneration int64    `json:"leaseGeneration"`
	Role            string   `json:"role"`
	Scopes          []string `json:"scopes"`
	AllowedTools    []string `json:"allowedTools"`
}

// ProxyEndpoint is returned by host.net.proxy.endpoint.resolve.
type ProxyEndpoint struct {
	Active           bool   `json:"active"`
	BrowserSessionID string `json:"browserSessionId,omitempty"`
	Endpoint         string `json:"endpoint,omitempty"`
	Username         string `json:"username,omitempty"`
	Password         string `json:"password,omitempty"`
	CAPEM            string `json:"caPem,omitempty"`
}

// Client invokes Host SDK v2 methods over Desktop's loopback /plugin-host-rpc endpoint.
type Client struct {
	endpoint   string
	httpClient *http.Client
	nextID     atomic.Int64
}

// EndpointFromEnv returns the configured Host RPC URL when running embedded in Desktop.
func EndpointFromEnv() (string, bool) {
	if v, ok := os.LookupEnv(EnvRPCURL); ok {
		return strings.TrimSpace(v), true
	}
	if v, ok := os.LookupEnv(EnvLegacyRPCEndpoint); ok {
		return strings.TrimSpace(v), true
	}
	return "", false
}

// New validates endpoint (must be loopback http) and returns a Client.
func New(endpoint string) (*Client, error) {
	trimmed := strings.TrimSpace(endpoint)
	if trimmed == "" {
		return nil, errors.New("hostrpc: endpoint is required")
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Scheme != "http" || !isLoopbackHost(u.Hostname()) {
		return nil, fmt.Errorf("hostrpc: invalid loopback endpoint %q", trimmed)
	}
	return &Client{
		endpoint: trimmed,
		httpClient: &http.Client{
			Timeout: defaultTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}, nil
}

func isLoopbackHost(host string) bool {
	return host == "127.0.0.1" || host == "::1" || host == "localhost"
}

// CallWithToken invokes a Host SDK v2 JSON-RPC method using the per-call bearer token.
func (c *Client) CallWithToken(ctx context.Context, token, method string, params any) (json.RawMessage, error) {
	bearer := strings.TrimSpace(token)
	if bearer == "" {
		return nil, errors.New("hostrpc: bearer token is required")
	}
	payload, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      c.nextID.Add(1),
		"method":  method,
		"params":  params,
	})
	if err != nil {
		return nil, fmt.Errorf("hostrpc: marshal %s: %w", method, err)
	}
	return c.post(ctx, bearer, method, payload)
}

func (c *Client) post(ctx context.Context, bearer, method string, body []byte) (json.RawMessage, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("hostrpc: build %s request: %w", method, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+bearer)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("hostrpc: %s transport error: %w", method, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseSize+1))
	if err != nil {
		return nil, fmt.Errorf("hostrpc: read %s response: %w", method, err)
	}
	if len(raw) > maxResponseSize {
		return nil, fmt.Errorf("hostrpc: %s response exceeds limit", method)
	}
	return decodeRPCResult(method, resp.StatusCode, raw)
}

func decodeRPCResult(method string, status int, raw []byte) (json.RawMessage, error) {
	var env struct {
		Result json.RawMessage `json:"result"`
		Error  *RPCError       `json:"error"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("hostrpc: %s HTTP %d invalid JSON: %w", method, status, err)
	}
	if env.Error != nil {
		return nil, env.Error
	}
	if status < 200 || status >= 300 {
		return nil, fmt.Errorf("hostrpc: %s failed with HTTP %d", method, status)
	}
	return env.Result, nil
}

// ResolveContext validates the per-call token and returns the trusted Host context.
func (c *Client) ResolveContext(ctx context.Context, token, tool string) (HostContext, error) {
	raw, err := c.CallWithToken(ctx, token, MethodContextResolve, map[string]any{"tool": tool})
	if err != nil {
		return HostContext{}, err
	}
	var out HostContext
	if err := json.Unmarshal(raw, &out); err != nil {
		return HostContext{}, fmt.Errorf("hostrpc: decode context: %w", err)
	}
	return out, nil
}

// AuthorizeTarget asks Desktop Host to authorize a replay target URL for the token's scope.
func (c *Client) AuthorizeTarget(ctx context.Context, token, targetURL string) error {
	raw, err := c.CallWithToken(ctx, token, MethodNetProxyTargetAuthorize, map[string]any{"targetUrl": targetURL})
	if err != nil {
		return err
	}
	var out struct {
		Allowed bool `json:"allowed"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || !out.Allowed {
		return errors.New("hostrpc: target authorization did not return allowed=true")
	}
	return nil
}

// ResolveProxyEndpoint asks Desktop Host whether a live managed browser proxy is active.
func (c *Client) ResolveProxyEndpoint(ctx context.Context, token string) (ProxyEndpoint, error) {
	raw, err := c.CallWithToken(ctx, token, MethodNetProxyEndpointResolve, map[string]any{})
	if err != nil {
		return ProxyEndpoint{}, err
	}
	var out ProxyEndpoint
	if err := json.Unmarshal(raw, &out); err != nil {
		return ProxyEndpoint{}, fmt.Errorf("hostrpc: decode proxy endpoint: %w", err)
	}
	return out, nil
}
