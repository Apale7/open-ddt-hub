package diaglog

import (
	"os"
	"regexp"
	"strings"
)

var (
	reUserPath   = regexp.MustCompile(`(?i)[a-z]:\\users\\[^\\/\s"']+`)
	reSecretKV   = regexp.MustCompile(`(?i)\b(pwd|password|pass|key|ticket|token|secret|cookie|session_id|access_key|secret_key|auth|authorization)=([^&\s"',;]+)`)
	reJSONSecret = regexp.MustCompile(`(?i)"(password|pwd|pass|token|secret|cookie|cookie_map|access_key|secret_key|session_id)"\s*:\s*"[^"]*"`)
	reHeaderSec  = regexp.MustCompile(`(?i)\b(Cookie|Set-Cookie|Authorization|X-DDTHub-Token|X-DDTHub-UI-Token|X-DDTHub-Bridge-Sig)\s*:\s*[^\r\n]+`)
)

// SanitizeLine strips control newlines, redacts local usernames and sensitive credentials,
// and bounds line length to maxRunes (if maxRunes > 0).
func SanitizeLine(s string, maxRunes int) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\t", " ")
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	s = redactSensitive(s)
	if maxRunes > 0 {
		runes := []rune(s)
		if len(runes) > maxRunes {
			s = string(runes[:maxRunes-1]) + "…"
		}
	}
	return s
}

// SanitizeMultiline sanitizes each line while preserving newlines (useful for stack traces and log tails).
// If maxBytes > 0 and the resulting text exceeds maxBytes, only the tail is retained.
func SanitizeMultiline(raw string, maxBytes int) string {
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	raw = strings.ReplaceAll(raw, "\r", "\n")
	if maxBytes > 0 && len(raw) > maxBytes*2 {
		// Trim overly large inputs before line-by-line regex scanning while keeping plenty of tail context.
		raw = raw[len(raw)-maxBytes*2:]
		if nl := strings.IndexByte(raw, '\n'); nl >= 0 && nl < 256 {
			raw = raw[nl+1:]
		}
	}
	lines := strings.Split(raw, "\n")
	var b strings.Builder
	b.Grow(len(raw))
	for _, ln := range lines {
		trimmed := strings.TrimRight(ln, " \t")
		if trimmed == "" {
			continue
		}
		b.WriteString(redactSensitive(trimmed))
		b.WriteByte('\n')
	}
	out := strings.TrimRight(b.String(), "\n")
	if maxBytes > 0 && len(out) > maxBytes {
		out = out[len(out)-maxBytes:]
		if nl := strings.IndexByte(out, '\n'); nl >= 0 {
			out = out[nl+1:]
		}
		out = "... (older log entries truncated) ...\n" + out
	}
	return out
}

func redactSensitive(s string) string {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		s = replaceCaseInsensitive(s, home, "%UserProfile%")
	}
	s = reUserPath.ReplaceAllString(s, `%UserProfile%`)
	s = reHeaderSec.ReplaceAllString(s, `$1: ***`)
	s = reJSONSecret.ReplaceAllString(s, `"$1":"***"`)
	s = reSecretKV.ReplaceAllString(s, `$1=***`)
	return s
}

func replaceCaseInsensitive(src, oldSub, newSub string) string {
	if oldSub == "" {
		return src
	}
	lowerSrc := strings.ToLower(src)
	lowerOld := strings.ToLower(oldSub)
	var b strings.Builder
	start := 0
	for {
		idx := strings.Index(lowerSrc[start:], lowerOld)
		if idx < 0 {
			b.WriteString(src[start:])
			break
		}
		b.WriteString(src[start : start+idx])
		b.WriteString(newSub)
		start += idx + len(oldSub)
	}
	return b.String()
}
