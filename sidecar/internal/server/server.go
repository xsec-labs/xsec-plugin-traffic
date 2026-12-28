package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/xsec-labs/xsec-plugin-traffic/sidecar/internal/hostrpc"
	"github.com/xsec-labs/xsec-plugin-traffic/sidecar/internal/mcpsdk"
	"github.com/xsec-labs/xsec-plugin-traffic/sidecar/internal/replay"
	"github.com/xsec-labs/xsec-plugin-traffic/sidecar/internal/store"
)

const (
	ServerName = "xsec-traffic-mcp"
	Version    = "2.3.0"
)

// Server serves traffic capture query and replay tools over stdio MCP.
type Server struct {
	store     *store.Store
	host      *hostrpc.Client
	transport http.RoundTripper
	mcp       *mcpsdk.StdioServer
}

// Options configures a Server.
type Options struct {
	Store     *store.Store
	Host      *hostrpc.Client
	Transport http.RoundTripper
}

// New constructs a Server and registers all traffic MCP tools.
func New(opts Options) (*Server, error) {
	if opts.Store == nil {
		return nil, errors.New("server: store is required")
	}
	s := &Server{
		store:     opts.Store,
		host:      opts.Host,
		transport: opts.Transport,
	}
	s.mcp = mcpsdk.NewStdioServer(&mcpsdk.Implementation{Name: ServerName, Version: Version}, &mcpsdk.ServerOptions{
		Capabilities: &mcpsdk.ServerCapabilities{
			Tools: &mcpsdk.ToolCapabilities{},
		},
	})
	for _, tool := range toolDescriptors() {
		s.mcp.AddTool(tool, s.handleCall)
	}
	return s, nil
}

// ModeName reports whether the server runs in embedded Host RPC mode or standalone mode.
func (s *Server) ModeName() string {
	if s.host != nil {
		return "embedded"
	}
	return "standalone"
}

// Run serves MCP requests over transport until ctx is cancelled or EOF.
func (s *Server) Run(ctx context.Context, transport mcpsdk.Transport) error {
	return s.mcp.Run(ctx, transport)
}

func (s *Server) handleCall(ctx context.Context, req *mcpsdk.CallToolRequest) (*mcpsdk.CallToolResult, error) {
	scope, token, err := s.resolveScope(ctx, req)
	if err != nil {
		return toolError(err.Error()), nil
	}
	payload, err := s.dispatch(ctx, scope, token, req.Params.Name, req.Params.Arguments)
	if err != nil {
		return toolError(err.Error()), nil
	}
	return toolResult(payload)
}

func (s *Server) resolveScope(ctx context.Context, req *mcpsdk.CallToolRequest) (hostrpc.HostContext, string, error) {
	if s.host == nil {
		return hostrpc.HostContext{
			ProjectID:    "standalone",
			AssignmentID: "standalone",
			SessionID:    "standalone",
			Role:         "parent",
		}, "", nil
	}
	token := contextHandleFrom(req.Params.Meta)
	if token == "" {
		return hostrpc.HostContext{}, "", errors.New("embedded traffic-mcp requires a Host context token")
	}
	hc, err := s.host.ResolveContext(ctx, token, req.Params.Name)
	if err != nil {
		return hostrpc.HostContext{}, "", err
	}
	if hc.SessionID == "" || hc.ProjectID == "" || hc.AssignmentID == "" {
		return hostrpc.HostContext{}, "", errors.New("Host context is missing project, assignment, or session binding")
	}
	return hc, token, nil
}

func (s *Server) dispatch(ctx context.Context, scope hostrpc.HostContext, token, name string, args json.RawMessage) (any, error) {
	switch name {
	case "traffic_replay":
		return s.handleReplay(ctx, scope, token, args)
	case "traffic_replay_attempts":
		return s.handleReplayAttempts(ctx, scope, args)
	case "traffic_list":
		return s.handleList(ctx, scope, args)
	case "traffic_get":
		return s.handleGet(ctx, scope, args)
	case "traffic_ingest":
		return s.handleIngest(ctx, scope, args)
	default:
		return nil, fmt.Errorf("unknown traffic tool: %s", name)
	}
}

func (s *Server) handleReplay(ctx context.Context, scope hostrpc.HostContext, token string, rawArgs json.RawMessage) (any, error) {
	var in replay.Input
	if err := decodeStrict(rawArgs, &in); err != nil {
		return nil, err
	}
	sourceHost := ""
	if in.SourceFlowID != "" {
		if f, err := s.store.GetFlow(ctx, scope.SessionID, in.SourceFlowID); err == nil {
			sourceHost = f.Host
		}
	}
	plan, err := replay.BuildPlan(sourceHost, in)
	if err != nil {
		return nil, err
	}
	proxyCfg, browserSessionID, err := s.authorizeAndResolveProxy(ctx, token, plan.TargetURL)
	if err != nil {
		return nil, err
	}
	return s.executeAndPersistReplay(ctx, scope, in, plan, proxyCfg, browserSessionID)
}

func (s *Server) authorizeAndResolveProxy(ctx context.Context, token, targetURL string) (*replay.ProxyConfig, string, error) {
	if s.host == nil {
		return nil, "", nil
	}
	if err := s.host.AuthorizeTarget(ctx, token, targetURL); err != nil {
		return nil, "", err
	}
	ep, err := s.host.ResolveProxyEndpoint(ctx, token)
	if err != nil {
		return nil, "", err
	}
	if !ep.Active {
		return nil, "", nil
	}
	return &replay.ProxyConfig{
		Endpoint: ep.Endpoint,
		Username: ep.Username,
		Password: ep.Password,
		CAPEM:    []byte(ep.CAPEM),
	}, ep.BrowserSessionID, nil
}

func (s *Server) executeAndPersistReplay(
	ctx context.Context,
	scope hostrpc.HostContext,
	in replay.Input,
	plan replay.Plan,
	proxyCfg *replay.ProxyConfig,
	browserSessionID string,
) (any, error) {
	replayID := "rpl_" + uuid.NewString()
	now := time.Now().UnixMilli()
	resp, sendErr := replay.Send(ctx, plan, replayID, proxyCfg, s.transport)
	completed := time.Now().UnixMilli()
	if sendErr != nil {
		return nil, s.recordFailedAttempt(ctx, scope, replayID, browserSessionID, in, plan, now, completed, sendErr)
	}
	flow := buildReplayFlow(scope, in.SourceFlowID, plan, resp, now)
	if err := s.store.InsertFlow(ctx, flow); err != nil {
		return nil, fmt.Errorf("保存重放结果流量失败: %w", err)
	}
	attempt := buildCompletedAttempt(scope, replayID, browserSessionID, flow.ID, in, plan, resp, now, completed)
	if err := s.store.InsertAttempt(ctx, attempt); err != nil {
		return nil, fmt.Errorf("保存重放记录失败: %w", err)
	}
	return map[string]any{"attempt": attempt, "result": flow}, nil
}

func (s *Server) recordFailedAttempt(
	ctx context.Context,
	scope hostrpc.HostContext,
	replayID, browserSessionID string,
	in replay.Input,
	plan replay.Plan,
	createdAt, completedAt int64,
	cause error,
) error {
	dur := completedAt - createdAt
	errText := cause.Error()
	var browserPtr *string
	if browserSessionID != "" {
		browserPtr = &browserSessionID
	}
	_ = s.store.InsertAttempt(ctx, store.Attempt{
		ID: replayID, SessionID: scope.SessionID, AssignmentID: scope.AssignmentID,
		SourceFlowID: in.SourceFlowID, BrowserSessionID: browserPtr,
		Scheme: plan.Scheme, TargetHost: plan.TargetHost, TargetPort: int64(plan.TargetPort),
		HostHeader: plan.Parsed.HostHeader, RequestRaw: in.RawRequest,
		Status: "failed", DurationMs: &dur, Error: &errText,
		CreatedAt: createdAt, CompletedAt: &completedAt,
	})
	return fmt.Errorf("重放失败：%w", cause)
}

func buildReplayFlow(scope hostrpc.HostContext, sourceFlowID string, plan replay.Plan, resp replay.Response, ts int64) store.Flow {
	parsedURL, _ := url.Parse(plan.TargetURL)
	reqHeaders := make([][2]string, 0, len(plan.Parsed.Headers)+1)
	if plan.Parsed.HostHeader != "" {
		reqHeaders = append(reqHeaders, [2]string{"Host", plan.Parsed.HostHeader})
	}
	for _, h := range plan.Parsed.Headers {
		reqHeaders = append(reqHeaders, [2]string{h.Name, h.Value})
	}
	status := resp.Status
	return store.Flow{
		ID:                    "flw_" + uuid.NewString(),
		ProjectID:             scope.ProjectID,
		AssignmentID:          scope.AssignmentID,
		SessionID:             scope.SessionID,
		Timestamp:             ts,
		Scheme:                plan.Scheme,
		Host:                  strings.ToLower(plan.TargetHost),
		Port:                  int64(plan.TargetPort),
		Method:                plan.Parsed.Method,
		URL:                   plan.TargetURL,
		Path:                  parsedURL.EscapedPath(),
		Query:                 parsedURL.RawQuery,
		HTTPVersion:           resp.Proto,
		RequestHeaders:        reqHeaders,
		RequestBody:           plan.Parsed.Body,
		RequestBodySize:       int64(len(plan.Parsed.Body)),
		ResponseStatus:        &status,
		ResponseReason:        resp.Reason,
		ResponseHeaders:       resp.Headers,
		ResponseBody:          resp.Body,
		ResponseBodySize:      resp.BodySize,
		ResponseBodyTruncated: resp.BodyTruncated,
		ContentType:           resp.ContentType,
		DurationMs:            resp.DurationMs,
		CaptureSource:         "replay",
		SourceFlowID:          sourceFlowID,
	}
}

func buildCompletedAttempt(
	scope hostrpc.HostContext,
	replayID, browserSessionID, resultFlowID string,
	in replay.Input,
	plan replay.Plan,
	resp replay.Response,
	createdAt, completedAt int64,
) store.Attempt {
	status := resp.Status
	dur := resp.DurationMs
	var browserPtr *string
	if browserSessionID != "" {
		browserPtr = &browserSessionID
	}
	return store.Attempt{
		ID: replayID, SessionID: scope.SessionID, AssignmentID: scope.AssignmentID,
		SourceFlowID: in.SourceFlowID, ResultFlowID: &resultFlowID, BrowserSessionID: browserPtr,
		Scheme: plan.Scheme, TargetHost: plan.TargetHost, TargetPort: int64(plan.TargetPort),
		HostHeader: plan.Parsed.HostHeader, RequestRaw: in.RawRequest,
		Status: "completed", ResponseStatus: &status, DurationMs: &dur,
		CreatedAt: createdAt, CompletedAt: &completedAt,
	}
}
