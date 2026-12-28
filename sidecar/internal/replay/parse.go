package replay

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
)

const (
	MaxRawRequestBytes = 2 << 20
	MinPort            = 1
	MaxPort            = 65535
	defaultHTTPPort    = 80
	defaultHTTPSPort   = 443
)

// Input is the validated replay request submitted to traffic-mcp.
type Input struct {
	SourceFlowID               string `json:"sourceFlowId"`
	RawRequest                 string `json:"rawRequest"`
	Scheme                     string `json:"scheme"`
	TargetHost                 string `json:"targetHost"`
	TargetPort                 uint16 `json:"targetPort"`
	ConfirmSensitiveHostChange bool   `json:"confirmSensitiveHostChange"`
}

// Header is an ordered HTTP header pair.
type Header struct {
	Name  string
	Value string
}

// ParsedRequest is the parsed HTTP/1.1 request line, headers, and body.
type ParsedRequest struct {
	Method     string
	Target     string
	Version    string
	HostHeader string
	Headers    []Header
	Body       string
}

// Plan holds the normalized target URL and parsed HTTP request ready to send.
type Plan struct {
	Scheme     string
	TargetHost string
	TargetPort uint16
	TargetURL  string
	Parsed     ParsedRequest
}

// BuildPlan validates the replay input and builds an executable replay plan.
func BuildPlan(sourceHost string, in Input) (Plan, error) {
	if len(in.RawRequest) == 0 || len(in.RawRequest) > MaxRawRequestBytes {
		return Plan{}, errors.New("原始请求不能为空且不能超过 2 MiB")
	}
	scheme := strings.ToLower(strings.TrimSpace(in.Scheme))
	if scheme != "http" && scheme != "https" {
		return Plan{}, fmt.Errorf("不支持的重放协议: %q", in.Scheme)
	}
	host := strings.TrimSpace(in.TargetHost)
	if host == "" || strings.ContainsAny(host, " \t\r\n/\\?#") {
		return Plan{}, errors.New("无效的目标主机")
	}
	if int(in.TargetPort) < MinPort || int(in.TargetPort) > MaxPort {
		return Plan{}, errors.New("目标端口必须在 1 到 65535 之间")
	}
	parsed, err := ParseRawRequest(in.RawRequest)
	if err != nil {
		return Plan{}, err
	}
	if err := checkSensitiveHostChange(sourceHost, host, parsed.Headers, in.ConfirmSensitiveHostChange); err != nil {
		return Plan{}, err
	}
	targetURL, err := buildTargetURL(scheme, host, in.TargetPort, parsed.Target)
	if err != nil {
		return Plan{}, err
	}
	return Plan{
		Scheme:     scheme,
		TargetHost: host,
		TargetPort: in.TargetPort,
		TargetURL:  targetURL,
		Parsed:     parsed,
	}, nil
}

// ParseRawRequest parses a raw HTTP/1.1 request message into line, headers, and body.
func ParseRawRequest(raw string) (ParsedRequest, error) {
	head, body := splitHeadBody(raw)
	lines := strings.Split(head, "\n")
	if len(lines) == 0 {
		return ParsedRequest{}, errors.New("原始请求缺少请求行")
	}
	method, target, version, err := parseRequestLine(strings.TrimSuffix(lines[0], "\r"))
	if err != nil {
		return ParsedRequest{}, err
	}
	headers, hostHeader, err := parseHeaders(lines[1:])
	if err != nil {
		return ParsedRequest{}, err
	}
	return ParsedRequest{
		Method:     method,
		Target:     target,
		Version:    version,
		HostHeader: hostHeader,
		Headers:    headers,
		Body:       body,
	}, nil
}

func splitHeadBody(raw string) (string, string) {
	if head, body, ok := strings.Cut(raw, "\r\n\r\n"); ok {
		return head, body
	}
	if head, body, ok := strings.Cut(raw, "\n\n"); ok {
		return head, body
	}
	return raw, ""
}

func parseRequestLine(line string) (method, target, version string, err error) {
	parts := strings.Fields(line)
	if len(parts) < 2 || len(parts) > 3 {
		return "", "", "", errors.New("请求行格式无效，应为 METHOD TARGET [HTTP/1.1]")
	}
	method = strings.ToUpper(parts[0])
	target = parts[1]
	version = "HTTP/1.1"
	if len(parts) == 3 {
		version = parts[2]
	}
	if !strings.HasPrefix(target, "/") && !strings.HasPrefix(target, "http://") && !strings.HasPrefix(target, "https://") {
		return "", "", "", errors.New("请求目标必须以 / 或 http(s):// 开头")
	}
	return method, target, version, nil
}

func parseHeaders(lines []string) ([]Header, string, error) {
	headers := make([]Header, 0, len(lines))
	var hostHeader string
	for _, rawLine := range lines {
		line := strings.TrimSuffix(rawLine, "\r")
		if line == "" {
			continue
		}
		name, val, ok := strings.Cut(line, ":")
		if !ok || strings.TrimSpace(name) == "" {
			return nil, "", fmt.Errorf("无效的请求头: %q", line)
		}
		cleanName := strings.TrimSpace(name)
		cleanVal := strings.TrimSpace(val)
		if strings.EqualFold(cleanName, "host") {
			hostHeader = cleanVal
			continue
		}
		headers = append(headers, Header{Name: cleanName, Value: cleanVal})
	}
	return headers, hostHeader, nil
}

func checkSensitiveHostChange(sourceHost, targetHost string, headers []Header, confirmed bool) error {
	if confirmed || sourceHost == "" || strings.EqualFold(strings.TrimSpace(sourceHost), targetHost) {
		return nil
	}
	for _, h := range headers {
		if strings.EqualFold(h.Name, "cookie") || strings.EqualFold(h.Name, "authorization") {
			return errors.New("目标主机已变更且包含敏感 Header（Cookie/Authorization），需要显式确认")
		}
	}
	return nil
}

func buildTargetURL(scheme, host string, port uint16, reqTarget string) (string, error) {
	authority := formatAuthority(scheme, host, port)
	pathPart := reqTarget
	if strings.HasPrefix(reqTarget, "http://") || strings.HasPrefix(reqTarget, "https://") {
		u, err := url.Parse(reqTarget)
		if err != nil {
			return "", fmt.Errorf("无效的请求目标 URL: %w", err)
		}
		pathPart = u.RequestURI()
	}
	if !strings.HasPrefix(pathPart, "/") {
		pathPart = "/" + pathPart
	}
	full := scheme + "://" + authority + pathPart
	if _, err := url.Parse(full); err != nil {
		return "", fmt.Errorf("构造重放目标 URL 失败: %w", err)
	}
	return full, nil
}

func formatAuthority(scheme, host string, port uint16) string {
	isDefault := (scheme == "http" && port == defaultHTTPPort) || (scheme == "https" && port == defaultHTTPSPort)
	if isDefault {
		if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
			return "[" + host + "]"
		}
		return host
	}
	return net.JoinHostPort(strings.Trim(host, "[]"), strconv.Itoa(int(port)))
}
