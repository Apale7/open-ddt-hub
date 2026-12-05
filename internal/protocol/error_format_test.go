package protocol

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"
	"testing"
)

func TestSanitizeTransportErrorRedactsSensitiveQueryParams(t *testing.T) {
	rawURL := "http://s3000.ddt.7road.net/Default.aspx?user=10023423133&key={5EDC90DA-D3FE-4200-7D8B-3594EE70B9B6}&site=7road_1004"
	orig := &url.Error{
		Op:  "Get",
		URL: rawURL,
		Err: context.DeadlineExceeded,
	}

	clean := SanitizeTransportError(orig)
	if clean == nil {
		t.Fatal("expected non-nil error")
	}
	msg := clean.Error()
	if strings.Contains(msg, "5EDC90DA") {
		t.Fatalf("sensitive key leaked in sanitized error: %s", msg)
	}
	if !strings.Contains(msg, "key=***") {
		t.Fatalf("expected key=*** marker in sanitized error, got: %s", msg)
	}
	if !errors.Is(clean, context.DeadlineExceeded) {
		t.Fatalf("expected errors.Is(DeadlineExceeded) preserved, got: %v", clean)
	}
	if host := ExtractErrorHost(clean); host != "s3000.ddt.7road.net" {
		t.Fatalf("ExtractErrorHost = %q, want s3000.ddt.7road.net", host)
	}
}

func TestFormatLaunchErrorCases(t *testing.T) {
	winTimeoutErr := fmt.Errorf("request game play page (hop 3): %w", SanitizeTransportError(&url.Error{
		Op:  "Get",
		URL: "http://s3000.ddt.7road.net/Default.aspx?user=10023423133&key={SECRET-KEY-999}&site=7road_1004",
		Err: errors.New("dial tcp 114.117.137.29:80: connectex: A connection attempt failed because the connected party did not properly respond after a period of time, or established connection failed because connected host has failed to respond."),
	}))

	code, msg := FormatLaunchError("resolve", "经典 5 区", winTimeoutErr)
	if code != "resolve_timeout" {
		t.Fatalf("code = %q, want resolve_timeout", code)
	}
	if strings.Contains(msg, "SECRET-KEY-999") {
		t.Fatalf("secret leaked in user message: %s", msg)
	}
	if msg != "经典 5 区服务器无响应" {
		t.Fatalf("user message = %q, want %q", msg, "经典 5 区服务器无响应")
	}

	// Portal login timeout should attribute to 第七大道官网
	loginTimeoutErr := &url.Error{
		Op:  "Get",
		URL: "https://www.wan.com/",
		Err: context.DeadlineExceeded,
	}
	code, msg = FormatLaunchError("login", "经典 5 区", loginTimeoutErr)
	if code != "login_timeout" || msg != "第七大道官网无响应" {
		t.Fatalf("unexpected login timeout formatting: code=%q msg=%q", code, msg)
	}

	// DNS error
	dnsErr := &url.Error{
		Op:  "Get",
		URL: "http://s3000.ddt.7road.net/Default.aspx",
		Err: &net.DNSError{Err: "no such host", Name: "s3000.ddt.7road.net", IsNotFound: true},
	}
	code, msg = FormatLaunchError("resolve", "经典 5 区", dnsErr)
	if code != "dns_failed" || msg != "本机网络异常（DNS 失败）" {
		t.Fatalf("unexpected dns formatting: code=%q msg=%q", code, msg)
	}

	// Connection refused
	refusedErr := &url.Error{
		Op:  "Get",
		URL: "http://s3000.ddt.7road.net/Default.aspx",
		Err: errors.New("dial tcp 114.117.137.29:80: connectex: No connection could be made because the target machine actively refused it."),
	}
	code, msg = FormatLaunchError("resolve", "经典 5 区", refusedErr)
	if code != "connection_refused" || msg != "经典 5 区服务器拒绝连接" {
		t.Fatalf("unexpected refused formatting: code=%q msg=%q", code, msg)
	}

	// Connection reset / EOF
	resetErr := &url.Error{
		Op:  "Get",
		URL: "http://s3000.ddt.7road.net/Default.aspx",
		Err: io.ErrUnexpectedEOF,
	}
	code, msg = FormatLaunchError("resolve", "经典 5 区", resetErr)
	if code != "network_reset" || msg != "与经典 5 区服务器连接断开" {
		t.Fatalf("unexpected reset formatting: code=%q msg=%q", code, msg)
	}

	// Upstream HTTP 502
	http502 := &HTTPStatusError{StatusCode: 502, Host: "s3000.ddt.7road.net", Hop: 3}
	code, msg = FormatLaunchError("resolve", "经典 5 区", http502)
	if code != "server_http_error" || msg != "经典 5 区服务器故障（502）" {
		t.Fatalf("unexpected http502 formatting: code=%q msg=%q", code, msg)
	}

	// Verify ClassifyErrorOrigin splits network/auth from app faults cleanly
	if got := ClassifyErrorOrigin("resolve_timeout"); got != "network" {
		t.Fatalf("ClassifyErrorOrigin(resolve_timeout) = %q, want network", got)
	}
	if got := ClassifyErrorOrigin("edgeone_challenge"); got != "network" {
		t.Fatalf("ClassifyErrorOrigin(edgeone_challenge) = %q, want network", got)
	}
	if got := ClassifyErrorOrigin("password_rejected"); got != "auth" {
		t.Fatalf("ClassifyErrorOrigin(password_rejected) = %q, want auth", got)
	}
	if got := ClassifyErrorOrigin("flash_host_failed"); got != "app" {
		t.Fatalf("ClassifyErrorOrigin(flash_host_failed) = %q, want app", got)
	}
}

func TestIsRetryableNetworkError(t *testing.T) {
	if !IsRetryableNetworkError(context.DeadlineExceeded) {
		t.Fatal("DeadlineExceeded should be retryable")
	}
	if !IsRetryableNetworkError(io.ErrUnexpectedEOF) {
		t.Fatal("ErrUnexpectedEOF should be retryable")
	}
	if IsRetryableNetworkError(context.Canceled) {
		t.Fatal("Canceled must not be retryable")
	}
	if IsRetryableNetworkError(errors.New("dial tcp 127.0.0.1:80: connectex: actively refused it")) {
		t.Fatal("connection refused must not be retryable")
	}
	if IsRetryableNetworkError(&net.DNSError{Err: "no such host", IsNotFound: true}) {
		t.Fatal("DNS NXDOMAIN must not be retryable")
	}
	if IsRetryableNetworkError(&HTTPStatusError{StatusCode: 502, Host: "s3000.ddt.7road.net", Hop: 3}) {
		t.Fatal("HTTP status error must not be retryable")
	}
}
