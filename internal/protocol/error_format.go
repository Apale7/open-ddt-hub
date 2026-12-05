package protocol

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"regexp"
	"strings"
)

// HTTPStatusError represents an upstream HTTP 4xx/5xx response encountered while resolving a game entry page.
type HTTPStatusError struct {
	StatusCode int
	Host       string
	Hop        int
}

func (e *HTTPStatusError) Error() string {
	if e.Host != "" {
		return fmt.Sprintf("game play page HTTP %d (%s, hop %d)", e.StatusCode, e.Host, e.Hop)
	}
	return fmt.Sprintf("game play page HTTP %d (hop %d)", e.StatusCode, e.Hop)
}

func (e *HTTPStatusError) ErrorHost() string {
	return e.Host
}

type hostCarrier interface {
	ErrorHost() string
}

type redactedError struct {
	msg string
	err error
}

func (e *redactedError) Error() string { return e.msg }
func (e *redactedError) Unwrap() error { return e.err }

var reSensitiveInlineKV = regexp.MustCompile(`(?i)\b(pwd|password|pass|key|ticket|token|secret|cookie|session_id|auth|sign|content)=([^&\s"',;]+)`)

// SanitizeTransportError scrubs sensitive query parameters (such as key, token, pwd)
// from transport / *url.Error values while preserving errors.Is / errors.As unwrapping.
func SanitizeTransportError(err error) error {
	if err == nil {
		return nil
	}
	if ue, ok := err.(*url.Error); ok {
		cleanURL := redactURLQuery(ue.URL)
		if cleanURL == ue.URL {
			return err
		}
		return &url.Error{
			Op:  ue.Op,
			URL: cleanURL,
			Err: ue.Err,
		}
	}
	raw := err.Error()
	clean := reSensitiveInlineKV.ReplaceAllString(raw, `$1=***`)
	if clean == raw {
		return err
	}
	return &redactedError{msg: clean, err: err}
}

// IsRetryableNetworkError reports whether err looks like a transient transport failure
// (dial/read timeout, unexpected EOF, connection reset) where a single retry is safe and useful.
// Deliberately excludes context.Canceled, DNS NXDOMAIN, and active connection refused.
func IsRetryableNetworkError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	var statusErr *HTTPStatusError
	if errors.As(err, &statusErr) {
		return false
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return dnsErr.Timeout()
	}
	if isConnRefusedError(err) {
		return false
	}
	if isTimeoutError(err) || isConnResetError(err) {
		return true
	}
	return false
}

// ExtractErrorHost extracts the upstream hostname from a transport or HTTPStatusError when available.
func ExtractErrorHost(err error) string {
	if err == nil {
		return ""
	}
	var hc hostCarrier
	if errors.As(err, &hc) {
		if h := strings.TrimSpace(hc.ErrorHost()); h != "" {
			return h
		}
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		if h := hostFromURL(ue.URL); h != "" {
			return h
		}
	}
	return ""
}

func hostFromURL(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(u.Hostname())
}

// FormatLaunchError converts a low-level network/HTTP/launch error into a stable error code
// and a concise, privacy-safe Chinese headline suitable for C-end UI display.
func FormatLaunchError(stage, serverName string, err error) (code string, userMsg string) {
	if err == nil {
		return "", ""
	}
	if errors.Is(err, context.Canceled) {
		if stage == "login" {
			return "canceled", "已取消登录"
		}
		return "canceled", "已取消进服"
	}
	if errors.Is(err, ErrLaunchParamsNotFound) {
		return "launch_params_missing", "官网未返回游戏入口"
	}

	host := ExtractErrorHost(err)
	targetName, _ := buildErrorTargetName(stage, serverName, host)

	var statusErr *HTTPStatusError
	if errors.As(err, &statusErr) {
		if statusErr.StatusCode >= 500 {
			return "server_http_error", fmt.Sprintf("%s故障（%d）", targetName, statusErr.StatusCode)
		}
		return "resolve_http_error", fmt.Sprintf("官方服务器拒绝访问（%d）", statusErr.StatusCode)
	}

	if isDNSError(err) {
		return "dns_failed", "本机网络异常（DNS 失败）"
	}
	if isTimeoutError(err) {
		code := "resolve_timeout"
		if stage == "login" {
			code = "login_timeout"
		}
		return code, fmt.Sprintf("%s无响应", targetName)
	}
	if isConnRefusedError(err) {
		return "connection_refused", fmt.Sprintf("%s拒绝连接", targetName)
	}
	if isConnResetError(err) {
		return "network_reset", fmt.Sprintf("与%s连接断开", targetName)
	}

	if stage == "login" {
		return "login_network_error", fmt.Sprintf("无法连接%s", targetName)
	}
	return "resolve_failed", fmt.Sprintf("无法连接%s", targetName)
}

// ClassifyErrorOrigin categorizes a session error_code into "network" (external network/game server),
// "auth" (account/credential/login state), or "app" (local runtime/launcher) so the UI can avoid
// prompting users to report network/server outages as launcher bugs.
func ClassifyErrorOrigin(errorCode string) string {
	switch strings.TrimSpace(errorCode) {
	case "resolve_timeout", "login_timeout", "dns_failed", "connection_refused", "network_reset",
		"server_http_error", "resolve_http_error", "login_network_error", "resolve_failed",
		"edgeone_challenge":
		return "network"
	case "password_rejected", "user_not_found", "login_rejected", "not_logged_in",
		"empty_credentials", "canceled", "worker_closed":
		return "auth"
	default:
		return "app"
	}
}

func buildErrorTargetName(stage, serverName, host string) (string, bool) {
	lowHost := strings.ToLower(strings.TrimSpace(host))
	cleanServer := strings.TrimSpace(serverName)

	switch {
	case stage == "login":
		return "第七大道官网", true
	case lowHost == "www.wan.com" || lowHost == "wan.com" || lowHost == "ddt.wan.com" || strings.HasSuffix(lowHost, ".wan.com"):
		return "第七大道官网", true
	case cleanServer != "":
		if strings.HasSuffix(cleanServer, "服务器") {
			return cleanServer, false
		}
		return cleanServer + "服务器", false
	default:
		return "游戏服务器", false
	}
}

func isTimeoutError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return true
	}
	low := strings.ToLower(err.Error())
	return strings.Contains(low, "i/o timeout") ||
		strings.Contains(low, "client.timeout") ||
		strings.Contains(low, "timed out") ||
		strings.Contains(low, "did not properly respond after a period of time") ||
		strings.Contains(low, "connected host has failed to respond") ||
		strings.Contains(low, "deadline exceeded")
}

func isDNSError(err error) bool {
	if err == nil {
		return false
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) && !dnsErr.Timeout() {
		return true
	}
	low := strings.ToLower(err.Error())
	return strings.Contains(low, "no such host") || strings.Contains(low, "lookup ") && strings.Contains(low, "no such host")
}

func isConnRefusedError(err error) bool {
	if err == nil {
		return false
	}
	low := strings.ToLower(err.Error())
	return strings.Contains(low, "connection refused") ||
		strings.Contains(low, "actively refused")
}

func isConnResetError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	low := strings.ToLower(err.Error())
	return strings.Contains(low, "connection reset") ||
		strings.Contains(low, "forcibly closed") ||
		strings.Contains(low, "broken pipe") ||
		strings.Contains(low, "eof") ||
		strings.Contains(low, "tls:") ||
		strings.Contains(low, "handshake")
}
