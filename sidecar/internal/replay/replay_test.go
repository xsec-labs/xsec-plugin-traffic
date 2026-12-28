package replay

import (
	"bytes"
	"compress/gzip"
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
)

func TestBuildPlanValidatesAndGuardsSensitiveHostChange(t *testing.T) {
	raw := "GET /api/me HTTP/1.1\r\nHost: app.example.com\r\nCookie: sid=secret\r\n\r\n"
	_, err := BuildPlan("app.example.com", Input{
		RawRequest: raw, Scheme: "https", TargetHost: "other.example.com", TargetPort: 443,
	})
	if err == nil || !strings.Contains(err.Error(), "敏感 Header") {
		t.Fatalf("expected sensitive host change error, got %v", err)
	}

	plan, err := BuildPlan("app.example.com", Input{
		RawRequest: raw, Scheme: "https", TargetHost: "other.example.com", TargetPort: 8443, ConfirmSensitiveHostChange: true,
	})
	if err != nil {
		t.Fatalf("confirmed host change failed: %v", err)
	}
	if plan.TargetURL != "https://other.example.com:8443/api/me" {
		t.Fatalf("TargetURL = %q, want https://other.example.com:8443/api/me", plan.TargetURL)
	}
	if plan.Parsed.HostHeader != "app.example.com" {
		t.Fatalf("HostHeader = %q, want app.example.com", plan.Parsed.HostHeader)
	}
}

func TestSendDirectNoRedirectAndGzipDecode(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redirect":
			w.Header().Set("Location", "/final")
			w.WriteHeader(http.StatusFound)
			_, _ = w.Write([]byte("moved"))
		case "/gzip":
			var buf bytes.Buffer
			gz := gzip.NewWriter(&buf)
			_, _ = gz.Write([]byte(`{"ok":true}`))
			_ = gz.Close()
			w.Header().Set("Content-Encoding", "gzip")
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(buf.Bytes())
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	u, _ := url.Parse(srv.URL)
	port, _ := strconv.Atoi(u.Port())

	// Redirect must not be followed.
	plan, err := BuildPlan("", Input{
		RawRequest: "GET /redirect HTTP/1.1\r\nHost: target.local\r\n\r\n",
		Scheme:     "http", TargetHost: u.Hostname(), TargetPort: uint16(port),
	})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := Send(context.Background(), plan, "rpl_1", nil, nil)
	if err != nil {
		t.Fatalf("Send redirect: %v", err)
	}
	if resp.Status != http.StatusFound || resp.Body != "moved" {
		t.Fatalf("redirect resp = (%d, %q), want (302, moved)", resp.Status, resp.Body)
	}

	// Gzip response must be decoded.
	gzPlan, err := BuildPlan("", Input{
		RawRequest: "GET /gzip HTTP/1.1\r\nHost: target.local\r\n\r\n",
		Scheme:     "http", TargetHost: u.Hostname(), TargetPort: uint16(port),
	})
	if err != nil {
		t.Fatal(err)
	}
	gzResp, err := Send(context.Background(), gzPlan, "rpl_2", nil, nil)
	if err != nil {
		t.Fatalf("Send gzip: %v", err)
	}
	if gzResp.Status != http.StatusOK || gzResp.Body != `{"ok":true}` {
		t.Fatalf("gzip resp = (%d, %q), want (200, {\"ok\":true})", gzResp.Status, gzResp.Body)
	}
}

func TestCaptureBodyRespectsEncodingLayerCap(t *testing.T) {
	wire := []byte("raw-wire-bytes")
	body, truncated := CaptureBody("gzip, gzip, gzip, gzip, gzip", wire)
	if truncated || body != "raw-wire-bytes" {
		t.Fatalf("5-layer encoding got (%q, %v), want raw wire bytes without decoding", body, truncated)
	}
}
