package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/xsec-labs/xsec-plugin-traffic/sidecar/internal/mcpsdk"
)

const (
	defaultListLimit     = 30
	maxListLimit         = 100
	defaultResponseBytes = 16 << 10
	maxResponseBytes     = 128 << 10 // the most host.net.proxy.traffic.get returns to a sidecar
)

type tool struct {
	descriptor *mcpsdk.Tool
	run        func(ctx context.Context, host hostCall, args json.RawMessage) (any, error)
}

func tools() []tool {
	flowID := map[string]any{"type": "string", "minLength": 1, "description": "流量编号，来自 traffic_list 的 flow_id"}
	responseBytes := map[string]any{
		"type": "integer", "minimum": 0, "maximum": maxResponseBytes, "default": defaultResponseBytes,
		"description": "最多带回多少字节的响应原文；0 表示不要响应",
	}
	return []tool{
		{describe("traffic_list", "列出当前会话抓到的 HTTP 流量，新的在前。先用它找到 flow_id，再用 traffic_get 看内容。", map[string]any{
			"search":      map[string]any{"type": "string", "description": "按地址、方法、状态等元数据搜索的文字"},
			"status":      map[string]any{"type": "array", "items": map[string]any{"enum": []string{"2xx", "3xx", "4xx", "5xx"}}, "description": "只要这些状态"},
			"in_scope":    map[string]any{"type": "boolean", "description": "只要测试范围内的目标"},
			"with_params": map[string]any{"type": "boolean", "description": "只要带参数的请求"},
			"limit":       map[string]any{"type": "integer", "minimum": 1, "maximum": maxListLimit, "default": defaultListLimit},
			"cursor":      map[string]any{"type": "string", "description": "上一页返回的 next_cursor"},
		}), listTraffic},
		{describe("traffic_get", "看一条流量的请求原文和响应原文。", map[string]any{
			"flow_id": flowID, "response_bytes": responseBytes,
		}, "flow_id"), getTraffic},
		{describe("traffic_replay", "改动一条抓到的请求后重新发送，返回新的响应。没给的部分沿用原请求；重放也会记进流量。", map[string]any{
			"flow_id":        flowID,
			"raw_request":    map[string]any{"type": "string", "description": "完整的 HTTP/1.1 请求原文：请求行、请求头、空行、正文。不填就原样重发"},
			"scheme":         map[string]any{"enum": []string{"http", "https"}},
			"host":           map[string]any{"type": "string", "description": "连接的目标主机，默认是原请求的主机"},
			"port":           map[string]any{"type": "integer", "minimum": 1, "maximum": 65535},
			"response_bytes": responseBytes,
		}, "flow_id"), replayTraffic},
		{describe("traffic_replay_attempts", "列出一条流量的重放记录。", map[string]any{"flow_id": flowID}, "flow_id"), listReplays},
	}
}

func describe(name, description string, properties map[string]any, required ...string) *mcpsdk.Tool {
	schema := map[string]any{"type": "object", "properties": properties, "additionalProperties": false}
	if len(required) > 0 {
		schema["required"] = required
	}
	return &mcpsdk.Tool{Name: name, Description: description, InputSchema: schema}
}

// flowSummary is what the Agent needs of a flow; Desktop's summary has more.
type flowSummary struct {
	FlowID        string  `json:"flow_id"`
	Timestamp     int64   `json:"timestamp"`
	Method        string  `json:"method"`
	URL           string  `json:"url"`
	Status        *int64  `json:"status"`
	ContentType   *string `json:"content_type,omitempty"`
	ResponseSize  int64   `json:"response_body_size"`
	InScope       bool    `json:"in_scope"`
	CaptureSource string  `json:"capture_source"`
}

var statusClasses = map[string]string{"2xx": "success", "3xx": "redirection", "4xx": "clientError", "5xx": "serverError"}

func listTraffic(ctx context.Context, host hostCall, args json.RawMessage) (any, error) {
	in := struct {
		Search     string   `json:"search"`
		Status     []string `json:"status"`
		InScope    bool     `json:"in_scope"`
		WithParams bool     `json:"with_params"`
		Limit      int      `json:"limit"`
		Cursor     string   `json:"cursor"`
	}{Limit: defaultListLimit}
	if err := decodeArgs(args, &in); err != nil {
		return nil, err
	}
	if in.Limit < 1 || in.Limit > maxListLimit {
		return nil, fmt.Errorf("limit 要在 1 到 %d 之间", maxListLimit)
	}
	filter := map[string]any{"limit": in.Limit}
	if in.Cursor != "" {
		filter["cursor"] = in.Cursor
	}
	if in.Search != "" {
		filter["search"] = map[string]any{"term": in.Search}
	}
	if in.InScope {
		filter["onlyInScope"] = true
	}
	if in.WithParams {
		filter["onlyParameterized"] = true
	}
	if len(in.Status) > 0 {
		classes := make([]string, len(in.Status))
		for i, s := range in.Status {
			class, ok := statusClasses[s]
			if !ok {
				return nil, fmt.Errorf("status 不支持 %q", s)
			}
			classes[i] = class
		}
		filter["statusClasses"] = classes
		filter["hideWithoutResponse"] = true // Desktop's status filter keeps flows that got no response
	}
	var page struct {
		Items      []flowSummary `json:"items"`
		NextCursor *string       `json:"next_cursor"`
	}
	if err := host.call(ctx, methodTrafficList, map[string]any{"filter": filter}, &page); err != nil {
		return nil, err
	}
	return page, nil
}

// flow is one flow with its raw request, and the head of its raw response when asked for.
type flow struct {
	flowSummary
	RawRequest        string `json:"raw_request"`
	RawResponse       string `json:"raw_response,omitempty"`
	ResponseTruncated bool   `json:"raw_response_truncated,omitempty"`

	scheme, host string
	port         int
}

func readFlow(ctx context.Context, host hostCall, flowID string, responseBytes int) (flow, error) {
	params := map[string]any{"flowId": flowID}
	if responseBytes > 0 {
		params["responseBytes"] = responseBytes
	}
	var got struct {
		flowSummary
		Scheme           string `json:"scheme"`
		Host             string `json:"host"`
		Port             *int   `json:"port"`
		RawRequest       string `json:"rawRequest"`
		RawResponse      string `json:"rawResponse"`
		RawResponseBytes int    `json:"rawResponseBytes"`
	}
	if err := host.call(ctx, methodTrafficGet, params, &got); err != nil {
		return flow{}, err
	}
	out := flow{
		flowSummary: got.flowSummary, RawRequest: got.RawRequest, RawResponse: got.RawResponse,
		ResponseTruncated: got.RawResponseBytes > responseBytes && responseBytes > 0,
		scheme:            got.Scheme, host: got.Host,
	}
	switch {
	case got.Port != nil:
		out.port = *got.Port
	default:
		out.port = defaultPort(got.Scheme)
	}
	return out, nil
}

func defaultPort(scheme string) int {
	if scheme == "http" {
		return 80
	}
	return 443
}

func getTraffic(ctx context.Context, host hostCall, args json.RawMessage) (any, error) {
	in := struct {
		FlowID        string `json:"flow_id"`
		ResponseBytes int    `json:"response_bytes"`
	}{ResponseBytes: defaultResponseBytes}
	if err := decodeArgs(args, &in); err != nil {
		return nil, err
	}
	if err := checkFlowArgs(in.FlowID, in.ResponseBytes); err != nil {
		return nil, err
	}
	return readFlow(ctx, host, in.FlowID, in.ResponseBytes)
}

func replayTraffic(ctx context.Context, host hostCall, args json.RawMessage) (any, error) {
	in := struct {
		FlowID        string `json:"flow_id"`
		RawRequest    string `json:"raw_request"`
		Scheme        string `json:"scheme"`
		Host          string `json:"host"`
		Port          int    `json:"port"`
		ResponseBytes int    `json:"response_bytes"`
	}{ResponseBytes: defaultResponseBytes}
	if err := decodeArgs(args, &in); err != nil {
		return nil, err
	}
	if err := checkFlowArgs(in.FlowID, in.ResponseBytes); err != nil {
		return nil, err
	}
	source, err := readFlow(ctx, host, in.FlowID, 0)
	if err != nil {
		return nil, err
	}
	scheme, target, port, raw := source.scheme, source.host, source.port, source.RawRequest
	if in.Scheme != "" && in.Scheme != scheme {
		scheme, port = in.Scheme, defaultPort(in.Scheme)
	}
	if in.Host != "" {
		target = in.Host
	}
	if in.Port != 0 {
		port = in.Port
	}
	if in.RawRequest != "" {
		raw = in.RawRequest
	}
	var sent struct {
		Attempt *struct {
			ResultFlowID *string `json:"result_flow_id"`
		} `json:"attempt"`
		ResponseStatus *int64 `json:"response_status"`
	}
	err = host.call(ctx, methodTrafficReplay, map[string]any{
		"sourceFlowId": in.FlowID, "scheme": scheme, "targetHost": target, "targetPort": port, "rawRequest": raw,
	}, &sent)
	if err != nil {
		return nil, err
	}
	if sent.Attempt == nil || sent.Attempt.ResultFlowID == nil {
		// The capture proxy records the response a moment after the target answered.
		return map[string]any{
			"status": sent.ResponseStatus,
			"note":   "请求已发出，响应还没有记进流量。稍后用 traffic_replay_attempts 取 result_flow_id，再用 traffic_get 查看，不要重复发送。",
		}, nil
	}
	return readFlow(ctx, host, *sent.Attempt.ResultFlowID, in.ResponseBytes)
}

func listReplays(ctx context.Context, host hostCall, args json.RawMessage) (any, error) {
	var in struct {
		FlowID string `json:"flow_id"`
	}
	if err := decodeArgs(args, &in); err != nil {
		return nil, err
	}
	if err := checkFlowArgs(in.FlowID, 0); err != nil {
		return nil, err
	}
	var page struct {
		Items []replayAttempt `json:"items"`
	}
	params := map[string]any{"filter": map[string]any{"replayOf": in.FlowID}}
	if err := host.call(ctx, methodTrafficList, params, &page); err != nil {
		return nil, err
	}
	return page, nil
}

// replayAttempt leaves out the raw request: the flow in result_flow_id has it.
type replayAttempt struct {
	ID             string  `json:"id"`
	ResultFlowID   *string `json:"result_flow_id"`
	Scheme         string  `json:"scheme"`
	TargetHost     string  `json:"target_host"`
	TargetPort     int     `json:"target_port"`
	Status         string  `json:"status"`
	ResponseStatus *int64  `json:"response_status"`
	Error          *string `json:"error,omitempty"`
	CreatedAt      int64   `json:"created_at"`
}

func checkFlowArgs(flowID string, responseBytes int) error {
	if strings.TrimSpace(flowID) == "" {
		return errors.New("flow_id 不能为空")
	}
	if responseBytes < 0 || responseBytes > maxResponseBytes {
		return fmt.Errorf("response_bytes 要在 0 到 %d 之间", maxResponseBytes)
	}
	return nil
}

func decodeArgs(raw json.RawMessage, dst any) error {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("参数无效: %w", err)
	}
	return nil
}
