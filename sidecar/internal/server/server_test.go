package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/xsec-labs/xsec-plugins/sdk/go/hostsdk"
)

const testHandle = "handle-1"

// fakeHost answers Host RPC calls from results and keeps the params of the last call of each method.
type fakeHost struct {
	results map[string]any
	params  map[string]map[string]any
}

func (h *fakeHost) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID     any            `json:"id"`
		Method string         `json:"method"`
		Params map[string]any `json:"params"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	h.params[req.Method] = req.Params
	reply := map[string]any{"jsonrpc": "2.0", "id": req.ID}
	result, ok := h.results[req.Method]
	if byFlow, perFlow := result.(map[string]map[string]any); perFlow {
		result = byFlow[req.Params["flowId"].(string)]
	}
	switch {
	case r.Header.Get("Authorization") != "Bearer "+testHandle:
		reply["error"] = map[string]any{"code": -32001, "message": "unauthorized"}
	case !ok:
		reply["error"] = map[string]any{"code": -32002, "message": "target refused by host"}
	default:
		reply["result"] = result
	}
	_ = json.NewEncoder(w).Encode(reply)
}

func connect(t *testing.T, results map[string]any) (*fakeHost, *sdk.ClientSession) {
	t.Helper()
	host := &fakeHost{results: results, params: map[string]map[string]any{}}
	web := httptest.NewServer(host)
	t.Cleanup(web.Close)
	client, err := hostsdk.New(web.URL+"/plugin-host-rpc", HostTimeout)
	if err != nil {
		t.Fatal(err)
	}
	srv, err := New(client)
	if err != nil {
		t.Fatal(err)
	}
	serverSide, clientSide := sdk.NewInMemoryTransports()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = srv.Run(ctx, serverSide) }()
	session, err := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, clientSide, nil)
	if err != nil {
		t.Fatal(err)
	}
	return host, session
}

func call(t *testing.T, session *sdk.ClientSession, name string, args map[string]any) (map[string]any, string) {
	t.Helper()
	res, err := session.CallTool(context.Background(), &sdk.CallToolParams{
		Name: name, Arguments: args, Meta: sdk.Meta{hostsdk.ContextHandleMetaKey: testHandle},
	})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	text := res.Content[0].(*sdk.TextContent).Text
	if res.IsError {
		return nil, text
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("%s returned %q: %v", name, text, err)
	}
	return out, ""
}

func sourceAndResult() map[string]map[string]any {
	return map[string]map[string]any{
		"flw_1": {"flow_id": "flw_1", "scheme": "https", "host": "app.test", "port": 8443, "rawRequest": "GET /a HTTP/1.1\r\nHost: app.test\r\n\r\n"},
		"flw_2": {"flow_id": "flw_2", "scheme": "http", "host": "app.test", "port": nil, "status": 403, "rawRequest": "GET /b HTTP/1.1\r\n\r\n",
			"rawResponse": "HTTP/1.1 403", "rawResponseBytes": 5000},
	}
}

func TestListTurnsArgumentsIntoTheHostsFilter(t *testing.T) {
	host, session := connect(t, map[string]any{methodTrafficList: map[string]any{
		"items":       []any{map[string]any{"flow_id": "flw_1", "url": "https://app.test/a", "sha256": "not for the Agent"}},
		"next_cursor": "c2",
	}})
	got, msg := call(t, session, "traffic_list", map[string]any{
		"search": "login", "status": []string{"4xx", "5xx"}, "in_scope": true, "with_params": true, "limit": 5, "cursor": "c1",
	})
	if msg != "" || got["next_cursor"] != "c2" {
		t.Fatalf("traffic_list = %v, error %q", got, msg)
	}
	item := got["items"].([]any)[0].(map[string]any)
	if _, extra := item["sha256"]; item["flow_id"] != "flw_1" || extra {
		t.Fatalf("item = %v; want the short summary", item)
	}
	want := map[string]any{"filter": map[string]any{
		"search": map[string]any{"term": "login"}, "statusClasses": []any{"clientError", "serverError"}, "hideWithoutResponse": true,
		"onlyInScope": true, "onlyParameterized": true, "limit": 5.0, "cursor": "c1",
	}}
	if !reflect.DeepEqual(host.params[methodTrafficList], want) {
		t.Fatalf("filter = %v; want %v", host.params[methodTrafficList], want)
	}
}

func TestReplayKeepsWhatTheCallerDidNotChange(t *testing.T) {
	host, session := connect(t, map[string]any{
		methodTrafficGet:    sourceAndResult(),
		methodTrafficReplay: map[string]any{"attempt": map[string]any{"result_flow_id": "flw_2"}},
	})
	got, msg := call(t, session, "traffic_replay", map[string]any{"flow_id": "flw_1", "response_bytes": 12})
	if msg != "" || got["flow_id"] != "flw_2" || got["raw_response"] != "HTTP/1.1 403" || got["raw_response_truncated"] != true {
		t.Fatalf("traffic_replay = %v, error %q; want the new flow with the head of its response", got, msg)
	}
	want := map[string]any{"sourceFlowId": "flw_1", "scheme": "https", "targetHost": "app.test", "targetPort": 8443.0,
		"rawRequest": "GET /a HTTP/1.1\r\nHost: app.test\r\n\r\n"}
	if !reflect.DeepEqual(host.params[methodTrafficReplay], want) {
		t.Fatalf("sent %v; want the source request %v", host.params[methodTrafficReplay], want)
	}

	if _, msg := call(t, session, "traffic_replay", map[string]any{"flow_id": "flw_1", "scheme": "http", "raw_request": "GET /x HTTP/1.1\r\n\r\n"}); msg != "" {
		t.Fatal(msg)
	}
	if sent := host.params[methodTrafficReplay]; sent["scheme"] != "http" || sent["targetPort"] != 80.0 || sent["rawRequest"] != "GET /x HTTP/1.1\r\n\r\n" {
		t.Fatalf("sent %v; want the new request on port 80", sent)
	}
}

func TestReplayWithoutACapturedResponseTellsTheAgentNotToResend(t *testing.T) {
	_, session := connect(t, map[string]any{
		methodTrafficGet:    sourceAndResult(),
		methodTrafficReplay: map[string]any{"attempt": nil, "response_status": 200, "capture_pending": true},
	})
	got, msg := call(t, session, "traffic_replay", map[string]any{"flow_id": "flw_1"})
	if note, _ := got["note"].(string); msg != "" || got["status"] != 200.0 || !strings.Contains(note, "不要重复发送") {
		t.Fatalf("traffic_replay = %v, error %q", got, msg)
	}
}

func TestReplayReportsTheHostsRefusal(t *testing.T) {
	_, session := connect(t, map[string]any{methodTrafficGet: sourceAndResult()})
	if got, msg := call(t, session, "traffic_replay", map[string]any{"flow_id": "flw_1"}); !strings.Contains(msg, "target refused by host") {
		t.Fatalf("traffic_replay = %v, error %q; want the refusal", got, msg)
	}
}

func TestReplayAttemptsOfOneFlow(t *testing.T) {
	host, session := connect(t, map[string]any{methodTrafficList: map[string]any{
		"items": []any{map[string]any{"id": "rpl_1", "result_flow_id": "flw_2", "target_port": 443, "request_raw": "long"}},
	}})
	got, msg := call(t, session, "traffic_replay_attempts", map[string]any{"flow_id": "flw_1"})
	if msg != "" || got["items"].([]any)[0].(map[string]any)["result_flow_id"] != "flw_2" {
		t.Fatalf("traffic_replay_attempts = %v, error %q", got, msg)
	}
	if want := map[string]any{"filter": map[string]any{"replayOf": "flw_1"}}; !reflect.DeepEqual(host.params[methodTrafficList], want) {
		t.Fatalf("params = %v; want %v", host.params[methodTrafficList], want)
	}
}
