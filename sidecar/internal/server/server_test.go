package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/xsec-labs/xsec-plugin-traffic/sidecar/internal/hostrpc"
	"github.com/xsec-labs/xsec-plugin-traffic/sidecar/internal/store"
)

func TestEmbeddedTrafficReplayAuthorizesWithHostAndPersistsInPluginData(t *testing.T) {
	// 1. Real target HTTP server.
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte("echo:" + r.URL.Path + ":" + r.Host))
	}))
	defer target.Close()
	targetURL, _ := url.Parse(target.URL)
	targetPort, _ := strconv.Atoi(targetURL.Port())

	// 2. Real loopback Host RPC server simulating Desktop Host SDK v2.
	allowTarget := true
	hostSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer valid-tok" {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": 1, "error": map[string]any{"code": -32001, "message": "unauthorized"}})
			return
		}
		var req struct {
			ID     any            `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		switch req.Method {
		case hostrpc.MethodContextResolve:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": req.ID,
				"result": map[string]any{"pluginId": "com.xsec.workspace.traffic", "projectId": "prj-1", "assignmentId": "asg-1", "sessionId": "sess-1", "role": "parent"},
			})
		case hostrpc.MethodNetProxyTargetAuthorize:
			if !allowTarget {
				_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"code": -32002, "message": "target refused by host"}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"allowed": true}})
		case hostrpc.MethodNetProxyEndpointResolve:
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"active": false}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"code": -32601, "message": "unknown"}})
		}
	}))
	defer hostSrv.Close()

	// 3. Real SQLite in temp PLUGIN_DATA + real MCP server/client over in-memory transport.
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	hc, err := hostrpc.New(hostSrv.URL)
	if err != nil {
		t.Fatal(err)
	}
	srv, err := New(Options{Store: st, Host: hc})
	if err != nil {
		t.Fatal(err)
	}

	serverTransport, clientTransport := sdk.NewInMemoryTransports()
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() { _ = srv.Run(runCtx, serverTransport) }()

	client := sdk.NewClient(&sdk.Implementation{Name: "test-client", Version: "1.0"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()

	// 4. Execute traffic_replay with valid token -> succeeds & persists flow + attempt.
	res, err := session.CallTool(ctx, &sdk.CallToolParams{
		Name: "traffic_replay",
		Meta: sdk.Meta{"com.xsec.desktop/contextHandle": "valid-tok"},
		Arguments: map[string]any{
			"sourceFlowId": "flw_src_1",
			"rawRequest":   "GET /hello HTTP/1.1\r\nHost: app.test\r\n\r\n",
			"scheme":       "http",
			"targetHost":   targetURL.Hostname(),
			"targetPort":   targetPort,
		},
	})
	if err != nil {
		t.Fatalf("CallTool traffic_replay: %v", err)
	}
	if res.IsError {
		t.Fatalf("traffic_replay returned tool error: %+v", res.Content)
	}
	text := res.Content[0].(*sdk.TextContent).Text
	if !strings.Contains(text, `"status":"completed"`) || !strings.Contains(text, `"echo:/hello:app.test"`) {
		t.Fatalf("unexpected replay result: %s", text)
	}

	// 5. Verify traffic_replay_attempts returns the stored attempt.
	attRes, err := session.CallTool(ctx, &sdk.CallToolParams{
		Name:      "traffic_replay_attempts",
		Meta:      sdk.Meta{"com.xsec.desktop/contextHandle": "valid-tok"},
		Arguments: map[string]any{"sourceFlowId": "flw_src_1"},
	})
	if err != nil || attRes.IsError {
		t.Fatalf("traffic_replay_attempts failed: err=%v res=%+v", err, attRes)
	}
	if !strings.Contains(attRes.Content[0].(*sdk.TextContent).Text, `"source_flow_id":"flw_src_1"`) {
		t.Fatalf("attempts missing source_flow_id: %s", attRes.Content[0].(*sdk.TextContent).Text)
	}

	// 6. When Host refuses authorization, sidecar must fail closed without sending.
	allowTarget = false
	denied, err := session.CallTool(ctx, &sdk.CallToolParams{
		Name: "traffic_replay",
		Meta: sdk.Meta{"com.xsec.desktop/contextHandle": "valid-tok"},
		Arguments: map[string]any{
			"sourceFlowId": "flw_src_1",
			"rawRequest":   "GET /blocked HTTP/1.1\r\nHost: app.test\r\n\r\n",
			"scheme":       "http",
			"targetHost":   targetURL.Hostname(),
			"targetPort":   targetPort,
		},
	})
	if err != nil {
		t.Fatalf("CallTool denied: %v", err)
	}
	if !denied.IsError || !strings.Contains(denied.Content[0].(*sdk.TextContent).Text, "target refused by host") {
		t.Fatalf("expected fail-closed host refusal, got %+v", denied)
	}
}
