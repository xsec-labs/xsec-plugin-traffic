package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/xsec-labs/xsec-plugin-traffic/sidecar/internal/hostrpc"
	"github.com/xsec-labs/xsec-plugin-traffic/sidecar/internal/mcpsdk"
	"github.com/xsec-labs/xsec-plugin-traffic/sidecar/internal/store"
)

func (s *Server) handleReplayAttempts(ctx context.Context, scope hostrpc.HostContext, rawArgs json.RawMessage) (any, error) {
	var in struct {
		SourceFlowID string `json:"sourceFlowId"`
	}
	if err := decodeStrict(rawArgs, &in); err != nil {
		return nil, err
	}
	if strings.TrimSpace(in.SourceFlowID) == "" {
		return nil, errors.New("sourceFlowId 不能为空")
	}
	attempts, err := s.store.ListAttempts(ctx, scope.SessionID, in.SourceFlowID)
	if err != nil {
		return nil, err
	}
	return map[string]any{"attempts": attempts}, nil
}

func (s *Server) handleList(ctx context.Context, scope hostrpc.HostContext, rawArgs json.RawMessage) (any, error) {
	var in struct {
		Limit int `json:"limit"`
	}
	if len(bytes.TrimSpace(rawArgs)) > 0 {
		if err := decodeStrict(rawArgs, &in); err != nil {
			return nil, err
		}
	}
	flows, err := s.store.ListFlows(ctx, scope.SessionID, in.Limit)
	if err != nil {
		return nil, err
	}
	return map[string]any{"items": flows, "nextCursor": nil}, nil
}

func (s *Server) handleGet(ctx context.Context, scope hostrpc.HostContext, rawArgs json.RawMessage) (any, error) {
	var in struct {
		FlowID string `json:"flowId"`
	}
	if err := decodeStrict(rawArgs, &in); err != nil {
		return nil, err
	}
	if strings.TrimSpace(in.FlowID) == "" {
		return nil, errors.New("flowId 不能为空")
	}
	return s.store.GetFlow(ctx, scope.SessionID, in.FlowID)
}

func (s *Server) handleIngest(ctx context.Context, scope hostrpc.HostContext, rawArgs json.RawMessage) (any, error) {
	var f store.Flow
	if err := decodeStrict(rawArgs, &f); err != nil {
		return nil, err
	}
	if f.ID == "" {
		f.ID = "flw_" + uuid.NewString()
	}
	if f.Timestamp == 0 {
		f.Timestamp = time.Now().UnixMilli()
	}
	if f.CaptureSource == "" {
		f.CaptureSource = "proxy"
	}
	f.ProjectID = scope.ProjectID
	f.AssignmentID = scope.AssignmentID
	f.SessionID = scope.SessionID
	if err := s.store.InsertFlow(ctx, f); err != nil {
		return nil, err
	}
	return map[string]any{"flow_id": f.ID}, nil
}

func toolDescriptors() []*mcpsdk.Tool {
	objSchema := map[string]any{"type": "object", "additionalProperties": true}
	return []*mcpsdk.Tool{
		{Name: "traffic_replay", Description: "Execute an authorized HTTP/1.1 traffic replay and persist the result.", InputSchema: objSchema},
		{Name: "traffic_replay_attempts", Description: "List replay attempts recorded for a source flow in the current session.", InputSchema: objSchema},
		{Name: "traffic_list", Description: "List captured and replayed flows stored in PLUGIN_DATA for the current session.", InputSchema: objSchema},
		{Name: "traffic_get", Description: "Get a single flow stored in PLUGIN_DATA for the current session.", InputSchema: objSchema},
		{Name: "traffic_ingest", Description: "Persist a captured flow into PLUGIN_DATA for the current session.", InputSchema: objSchema},
	}
}

func contextHandleFrom(meta map[string]any) string {
	for _, key := range []string{"com.xsec.desktop/contextHandle", "xsecContextHandle", "contextHandle", "hostToken"} {
		if raw, ok := meta[key].(string); ok && strings.TrimSpace(raw) != "" {
			return strings.TrimSpace(raw)
		}
	}
	return ""
}

func decodeStrict(raw json.RawMessage, dst any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		trimmed = []byte("{}")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("参数无效: %w", err)
	}
	return nil
}

func toolResult(payload any) (*mcpsdk.CallToolResult, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	return &mcpsdk.CallToolResult{
		Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: string(raw)}},
	}, nil
}

func toolError(msg string) *mcpsdk.CallToolResult {
	return &mcpsdk.CallToolResult{
		IsError: true,
		Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: msg}},
	}
}
