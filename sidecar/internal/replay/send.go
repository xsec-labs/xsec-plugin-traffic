package replay

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
)

const (
	MaxResponseBytes        = 16 << 20
	MaxCaptureBodyBytes     = 256 << 10
	MaxEncodingLayers       = 4
	DefaultReplayTimeout    = 45 * time.Second
	replayHeaderName        = "x-xsec-replay-id"
)

// ProxyConfig configures an optional authenticated MITM proxy for replay.
type ProxyConfig struct {
	Endpoint string
	Username string
	Password string
	CAPEM    []byte
}

// Response captures the executed replay response with decoded body and wire metadata.
type Response struct {
	Status        int64       `json:"status"`
	Reason        string      `json:"reason"`
	Proto         string      `json:"proto"`
	Headers       [][2]string `json:"headers"`
	ContentType   string      `json:"contentType"`
	Body          string      `json:"body"`
	BodySize      int64       `json:"bodySize"`
	BodyTruncated bool        `json:"bodyTruncated"`
	DurationMs    int64       `json:"durationMs"`
}

// Send executes the replay plan either directly or via proxyCfg (when non-nil).
func Send(ctx context.Context, plan Plan, replayID string, proxyCfg *ProxyConfig, transport http.RoundTripper) (Response, error) {
	rt, err := resolveTransport(proxyCfg, transport)
	if err != nil {
		return Response{}, err
	}
	client := &http.Client{
		Transport:     rt,
		Timeout:       DefaultReplayTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	req, err := buildHTTPRequest(ctx, plan, replayID, proxyCfg != nil)
	if err != nil {
		return Response{}, err
	}
	started := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return Response{}, err
	}
	defer resp.Body.Close()
	return readResponse(resp, started)
}

func resolveTransport(proxyCfg *ProxyConfig, override http.RoundTripper) (http.RoundTripper, error) {
	if override != nil {
		return override, nil
	}
	if proxyCfg == nil {
		return &http.Transport{
			DisableKeepAlives:  true,
			DisableCompression: true,
			TLSNextProto:       map[string]func(string, *tls.Conn) http.RoundTripper{},
		}, nil
	}
	return newProxyTransport(*proxyCfg)
}

func newProxyTransport(cfg ProxyConfig) (*http.Transport, error) {
	proxyURL, err := url.Parse(cfg.Endpoint)
	if err != nil {
		return nil, err
	}
	if cfg.Username != "" || cfg.Password != "" {
		proxyURL.User = url.UserPassword(cfg.Username, cfg.Password)
	}
	tr := &http.Transport{
		Proxy:              http.ProxyURL(proxyURL),
		DisableKeepAlives:  true,
		DisableCompression: true,
	}
	if len(cfg.CAPEM) > 0 {
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(cfg.CAPEM) {
			return nil, errors.New("无效的代理 CA PEM 证书")
		}
		tr.TLSClientConfig = &tls.Config{RootCAs: pool}
	}
	return tr, nil
}

func buildHTTPRequest(ctx context.Context, plan Plan, replayID string, viaProxy bool) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, plan.Parsed.Method, plan.TargetURL, strings.NewReader(plan.Parsed.Body))
	if err != nil {
		return nil, err
	}
	for _, h := range plan.Parsed.Headers {
		req.Header.Add(h.Name, h.Value)
	}
	if plan.Parsed.HostHeader != "" {
		req.Host = plan.Parsed.HostHeader
	}
	if viaProxy && replayID != "" {
		req.Header.Set(replayHeaderName, replayID)
	}
	return req, nil
}

func readResponse(resp *http.Response, started time.Time) (Response, error) {
	wire, err := io.ReadAll(io.LimitReader(resp.Body, MaxResponseBytes+1))
	if err != nil {
		return Response{}, err
	}
	if len(wire) > MaxResponseBytes {
		return Response{}, errors.New("重放响应超过 16 MiB 安全上限")
	}
	encoding := strings.Join(resp.Header.Values("Content-Encoding"), ",")
	body, truncated := CaptureBody(encoding, wire)
	reason := strings.TrimSpace(strings.TrimPrefix(resp.Status, strconv.Itoa(resp.StatusCode)))
	return Response{
		Status:        int64(resp.StatusCode),
		Reason:        reason,
		Proto:         resp.Proto,
		Headers:       sortedPairs(resp.Header),
		ContentType:   resp.Header.Get("Content-Type"),
		Body:          body,
		BodySize:      int64(len(wire)),
		BodyTruncated: truncated,
		DurationMs:    time.Since(started).Milliseconds(),
	}, nil
}

// CaptureBody decodes supported Content-Encoding layers with bounded memory and truncates to MaxCaptureBodyBytes.
func CaptureBody(encoding string, wire []byte) (string, bool) {
	data, ok := decodeBody(encoding, wire, MaxCaptureBodyBytes+1)
	if !ok {
		data = wire
	}
	truncated := false
	if len(data) > MaxCaptureBodyBytes {
		truncated = true
		data = data[:MaxCaptureBodyBytes]
	}
	return strings.ToValidUTF8(string(data), ""), truncated
}

func decodeBody(encoding string, wire []byte, limit int64) ([]byte, bool) {
	layers, ok := parseEncodingLayers(encoding)
	if !ok {
		return nil, false
	}
	data := wire
	for i := len(layers) - 1; i >= 0; i-- {
		bound := int64(MaxResponseBytes) + 1
		if i == 0 {
			bound = limit
		}
		out, err := decodeLayer(layers[i], data, bound)
		if err != nil {
			return nil, false
		}
		if i > 0 && int64(len(out)) > MaxResponseBytes {
			return nil, false
		}
		data = out
	}
	return data, true
}

func parseEncodingLayers(encoding string) ([]string, bool) {
	var layers []string
	for part := range strings.SplitSeq(encoding, ",") {
		name := strings.ToLower(strings.TrimSpace(part))
		if name == "" || name == "identity" {
			continue
		}
		if len(layers) == MaxEncodingLayers {
			return nil, false
		}
		layers = append(layers, name)
	}
	return layers, true
}

func decodeLayer(name string, data []byte, limit int64) ([]byte, error) {
	switch name {
	case "gzip", "x-gzip":
		r, err := gzip.NewReader(bytes.NewReader(data))
		if err != nil {
			return nil, err
		}
		defer r.Close()
		return io.ReadAll(io.LimitReader(r, limit))
	case "deflate":
		if out, err := decodeZlib(data, limit); err == nil {
			return out, nil
		}
		r := flate.NewReader(bytes.NewReader(data))
		defer r.Close()
		return io.ReadAll(io.LimitReader(r, limit))
	case "zstd":
		d, err := zstd.NewReader(bytes.NewReader(data),
			zstd.WithDecoderConcurrency(1),
			zstd.WithDecoderMaxWindow(MaxResponseBytes),
			zstd.WithDecoderMaxMemory(MaxResponseBytes))
		if err != nil {
			return nil, err
		}
		defer d.Close()
		return io.ReadAll(io.LimitReader(d, limit))
	}
	return nil, errors.New("不支持的内容编码: " + name)
}

func decodeZlib(data []byte, limit int64) ([]byte, error) {
	r, err := zlib.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return io.ReadAll(io.LimitReader(r, limit))
}

func sortedPairs(h http.Header) [][2]string {
	names := make([]string, 0, len(h))
	for name := range h {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([][2]string, 0, len(names))
	for _, name := range names {
		for _, v := range h[name] {
			out = append(out, [2]string{name, v})
		}
	}
	return out
}
