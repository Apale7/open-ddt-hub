package theme

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

const (
	MaxCSSBytes = 256 * 1024
)

var (
	reCodeFenceCSS  = regexp.MustCompile("(?is)```\\s*css\\b[^\\n]*\\n([\\s\\S]*?)```")
	reCodeFenceAny  = regexp.MustCompile("(?s)```[^\\n]*\\n([\\s\\S]*?)```")
	reMetaTagLine   = regexp.MustCompile(`(?i)^\s*(?:/\*+|\*+)?\s*@(name|author|description|mode)\s*[:：]?\s*(.+?)\s*(?:\*/)?\s*$`)
	reCSSVarDecl    = regexp.MustCompile(`(?is)(--ddt-[a-z0-9-]+)\s*:\s*([^;{}]+)\s*[;}]`)
	reCSSImport     = regexp.MustCompile(`(?i)@import\b`)
	reCSSExpr       = regexp.MustCompile(`(?i)expression\s*\(`)
	reCSSMozBinding = regexp.MustCompile(`(?i)-moz-binding\s*:`)
	reCSSBehavior   = regexp.MustCompile(`(?i)\bbehavior\s*:`)
	reURLFunc       = regexp.MustCompile(`(?is)url\s*\(\s*([^)]*)\)`)
	reHex3          = regexp.MustCompile(`^#[0-9a-fA-F]{3}$`)
	reHex6          = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)
	reHex8          = regexp.MustCompile(`^#[0-9a-fA-F]{8}$`)
)

// ParsedCSS contains sanitized user CSS along with extracted metadata and Win32 native tokens.
type ParsedCSS struct {
	RawCSS      string
	WrappedCSS  string
	Name        string
	Author      string
	Description string
	Mode        string // "light" | "dark"
	Native      NativeTheme
}

// ExtractCSSFromText extracts a CSS snippet from either raw CSS or an AI Markdown reply containing ```css ... ``` blocks.
func ExtractCSSFromText(raw string) string {
	s := strings.TrimPrefix(raw, "\uFEFF")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return ""
	}

	if matches := reCodeFenceCSS.FindAllStringSubmatch(s, -1); len(matches) > 0 {
		best := ""
		for _, m := range matches {
			if len(m) > 1 && len(strings.TrimSpace(m[1])) > len(best) {
				best = strings.TrimSpace(m[1])
			}
		}
		if best != "" {
			return best
		}
	}

	if matches := reCodeFenceAny.FindAllStringSubmatch(s, -1); len(matches) > 0 {
		for _, m := range matches {
			if len(m) > 1 {
				cand := strings.TrimSpace(m[1])
				if strings.Contains(cand, "{") && strings.Contains(cand, "}") {
					return cand
				}
			}
		}
	}

	return trimmed
}

// ValidateAndParseCSS validates syntax balance, blocks unsafe remote URLs/directives,
// extracts metadata & native Win32 color tokens, and wraps the stylesheet inside @layer user-theme.
func ValidateAndParseCSS(input string) (*ParsedCSS, error) {
	clean := ExtractCSSFromText(input)
	if clean == "" {
		return nil, errors.New("CSS 内容不能为空")
	}
	if len(clean) > MaxCSSBytes {
		return nil, fmt.Errorf("CSS 体积超过限制（最大 %d KB）", MaxCSSBytes/1024)
	}

	noComments, err := stripCommentsAndCheckSyntax(clean)
	if err != nil {
		return nil, err
	}

	if reCSSImport.MatchString(noComments) {
		return nil, errors.New("为保证离线稳定性与安全，不支持 @import，请将全部样式写在同一份 CSS 中")
	}
	if reCSSExpr.MatchString(noComments) || reCSSMozBinding.MatchString(noComments) || reCSSBehavior.MatchString(noComments) {
		return nil, errors.New("CSS 中包含不受支持的脚本绑定表达式")
	}
	if err := validateURLs(noComments); err != nil {
		return nil, err
	}

	parsed := &ParsedCSS{
		RawCSS:     clean,
		WrappedCSS: "@layer user-theme {\n" + clean + "\n}\n",
		Native:     DefaultLightNative(),
	}

	extractCommentMetadata(clean, parsed)

	// Infer dark mode if dark titlebar or color-scheme is declared
	var inferredDark bool
	var explicitColorScheme string
	var explicitDarkTitlebar string

	for _, m := range reCSSVarDecl.FindAllStringSubmatch(noComments, -1) {
		if len(m) < 3 {
			continue
		}
		name := strings.ToLower(strings.TrimSpace(m[1]))
		val := strings.TrimSpace(m[2])
		switch name {
		case "--ddt-color-scheme":
			if strings.EqualFold(val, "dark") {
				explicitColorScheme = "dark"
			} else if strings.EqualFold(val, "light") {
				explicitColorScheme = "light"
			}
		case "--ddt-native-dark-titlebar":
			explicitDarkTitlebar = strings.ToLower(val)
		case "--ddt-native-sash":
			if hex, ok := normalizeHexColor(val); ok {
				parsed.Native.SashColor = hex
			}
		case "--ddt-native-sash-hot":
			if hex, ok := normalizeHexColor(val); ok {
				parsed.Native.SashHotColor = hex
			}
		case "--ddt-native-stage-bg":
			if hex, ok := normalizeHexColor(val); ok {
				parsed.Native.StageBgColor = hex
			}
		case "--ddt-native-stage-title":
			if hex, ok := normalizeHexColor(val); ok {
				parsed.Native.StageTitleColor = hex
			}
		case "--ddt-native-stage-sub":
			if hex, ok := normalizeHexColor(val); ok {
				parsed.Native.StageSubColor = hex
			}
		case "--ddt-native-ruler-bg":
			if hex, ok := normalizeHexColor(val); ok {
				parsed.Native.RulerBgColor = hex
			}
		case "--ddt-native-ruler-border":
			if hex, ok := normalizeHexColor(val); ok {
				parsed.Native.RulerBorderColor = hex
			}
		case "--ddt-native-ruler-tick":
			if hex, ok := normalizeHexColor(val); ok {
				parsed.Native.RulerTickColor = hex
			}
		case "--ddt-native-ruler-text":
			if hex, ok := normalizeHexColor(val); ok {
				parsed.Native.RulerTextColor = hex
			}
		case "--ddt-native-ruler-center":
			if hex, ok := normalizeHexColor(val); ok {
				parsed.Native.RulerCenterColor = hex
			}
		}
	}

	if explicitDarkTitlebar == "1" || explicitDarkTitlebar == "true" || explicitDarkTitlebar == "yes" {
		inferredDark = true
	} else if explicitColorScheme == "dark" {
		inferredDark = true
	} else if parsed.Mode == "dark" {
		inferredDark = true
	}

	if parsed.Mode == "" {
		if inferredDark {
			parsed.Mode = "dark"
		} else {
			parsed.Mode = "light"
		}
	}
	parsed.Native.DarkTitlebar = parsed.Mode == "dark" || explicitDarkTitlebar == "1" || explicitDarkTitlebar == "true"
	if explicitDarkTitlebar == "0" || explicitDarkTitlebar == "false" {
		parsed.Native.DarkTitlebar = false
	}

	// If dark mode is declared without explicit native stage/sash overrides, lift defaults to dark native palette
	// so users who only set dark CSS variables don't get jarring bright borders on the Win32 sash/stage.
	if parsed.Mode == "dark" {
		defLight := DefaultLightNative()
		defDark := DefaultDarkNative()
		if parsed.Native.SashColor == defLight.SashColor {
			parsed.Native.SashColor = defDark.SashColor
		}
		if parsed.Native.SashHotColor == defLight.SashHotColor {
			parsed.Native.SashHotColor = defDark.SashHotColor
		}
		if parsed.Native.StageBgColor == defLight.StageBgColor {
			parsed.Native.StageBgColor = defDark.StageBgColor
		}
		if parsed.Native.StageTitleColor == defLight.StageTitleColor {
			parsed.Native.StageTitleColor = defDark.StageTitleColor
		}
		if parsed.Native.StageSubColor == defLight.StageSubColor {
			parsed.Native.StageSubColor = defDark.StageSubColor
		}
		if parsed.Native.RulerBgColor == defLight.RulerBgColor {
			parsed.Native.RulerBgColor = defDark.RulerBgColor
		}
		if parsed.Native.RulerBorderColor == defLight.RulerBorderColor {
			parsed.Native.RulerBorderColor = defDark.RulerBorderColor
		}
		if parsed.Native.RulerTickColor == defLight.RulerTickColor {
			parsed.Native.RulerTickColor = defDark.RulerTickColor
		}
		if parsed.Native.RulerTextColor == defLight.RulerTextColor {
			parsed.Native.RulerTextColor = defDark.RulerTextColor
		}
		if parsed.Native.RulerCenterColor == defLight.RulerCenterColor {
			parsed.Native.RulerCenterColor = defDark.RulerCenterColor
		}
	}

	return parsed, nil
}

// stripCommentsAndCheckSyntax verifies balanced comments, strings, braces and parens so malformed AI CSS
// cannot leak out of @layer user-theme { ... }.
func stripCommentsAndCheckSyntax(src string) (string, error) {
	var out strings.Builder
	out.Grow(len(src))

	inComment := false
	var quote byte
	braceDepth := 0
	parenDepth := 0

	for i := 0; i < len(src); i++ {
		c := src[i]
		if inComment {
			if c == '*' && i+1 < len(src) && src[i+1] == '/' {
				inComment = false
				i++
				out.WriteByte(' ')
			}
			continue
		}
		if quote != 0 {
			out.WriteByte(c)
			if c == '\\' && i+1 < len(src) {
				i++
				out.WriteByte(src[i])
				continue
			}
			if c == quote {
				quote = 0
			} else if c == '\n' {
				return "", errors.New("CSS 字符串引号未正确闭合，请检查代码是否被截断")
			}
			continue
		}

		if c == '/' && i+1 < len(src) && src[i+1] == '*' {
			inComment = true
			i++
			continue
		}
		if c == '\'' || c == '"' {
			quote = c
			out.WriteByte(c)
			continue
		}
		switch c {
		case '{':
			braceDepth++
		case '}':
			braceDepth--
			if braceDepth < 0 {
				return "", errors.New("CSS 中出现多余的右花括号 }，请检查语法")
			}
		case '(':
			parenDepth++
		case ')':
			parenDepth--
			if parenDepth < 0 {
				return "", errors.New("CSS 中出现多余的右括号 )，请检查语法")
			}
		}
		out.WriteByte(c)
	}

	if inComment {
		return "", errors.New("CSS 注释 /* ... */ 未闭合，请检查 AI 输出是否被截断")
	}
	if quote != 0 {
		return "", errors.New("CSS 字符串引号未闭合，请检查 AI 输出是否被截断")
	}
	if braceDepth != 0 {
		return "", errors.New("CSS 花括号 { } 未闭合，请检查 AI 输出是否被截断")
	}
	if parenDepth != 0 {
		return "", errors.New("CSS 圆括号 ( ) 未闭合，请检查语法")
	}
	return out.String(), nil
}

func validateURLs(noComments string) error {
	for _, m := range reURLFunc.FindAllStringSubmatch(noComments, -1) {
		if len(m) < 2 {
			continue
		}
		rawArg := strings.TrimSpace(m[1])
		rawArg = strings.Trim(rawArg, `"'`)
		rawArg = strings.TrimSpace(rawArg)
		if rawArg == "" {
			continue
		}
		lower := strings.ToLower(rawArg)
		if strings.HasPrefix(lower, "#") || strings.HasPrefix(lower, "/api/theme/") {
			continue
		}
		if strings.HasPrefix(lower, "data:") {
			if !strings.HasPrefix(lower, "data:image/png") &&
				!strings.HasPrefix(lower, "data:image/jpeg") &&
				!strings.HasPrefix(lower, "data:image/jpg") &&
				!strings.HasPrefix(lower, "data:image/webp") &&
				!strings.HasPrefix(lower, "data:image/gif") &&
				!strings.HasPrefix(lower, "data:image/svg+xml") {
				return errors.New("data: 资源仅支持图片格式 (png/jpg/webp/gif/svg)")
			}
			if strings.HasPrefix(lower, "data:image/svg+xml") && (strings.Contains(lower, "<script") || strings.Contains(lower, "onload=")) {
				return errors.New("SVG data URI 中不允许包含脚本")
			}
			continue
		}
		if strings.HasPrefix(lower, "http://") ||
			strings.HasPrefix(lower, "https://") ||
			strings.HasPrefix(lower, "//") ||
			strings.HasPrefix(lower, "file:") ||
			strings.HasPrefix(lower, "javascript:") ||
			strings.HasPrefix(lower, "vbscript:") {
			return errors.New("为防止断网空白与安全风险，CSS 不允许引用外网或本机绝对路径 url()；本地壁纸请直接在设置中上传并使用 var(--ddt-wallpaper)")
		}
		return fmt.Errorf("不支持的 CSS url(%s)，壁纸请使用 var(--ddt-wallpaper) 或内联 SVG data URI", truncateRunes(rawArg, 48))
	}
	return nil
}

func normalizeHexColor(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if reHex6.MatchString(s) {
		return strings.ToUpper(s), true
	}
	if reHex3.MatchString(s) {
		r, g, b := s[1], s[2], s[3]
		return strings.ToUpper(fmt.Sprintf("#%c%c%c%c%c%c", r, r, g, g, b, b)), true
	}
	if reHex8.MatchString(s) {
		return strings.ToUpper(s[:7]), true
	}
	return "", false
}

func extractCommentMetadata(clean string, parsed *ParsedCSS) {
	lines := strings.Split(clean, "\n")
	limit := len(lines)
	if limit > 60 {
		limit = 60
	}
	for _, line := range lines[:limit] {
		m := reMetaTagLine.FindStringSubmatch(line)
		if len(m) < 3 {
			continue
		}
		k := strings.ToLower(strings.TrimSpace(m[1]))
		v := strings.TrimSpace(strings.TrimSuffix(m[2], "*/"))
		if v == "" {
			continue
		}
		switch k {
		case "name":
			if parsed.Name == "" {
				parsed.Name = truncateRunes(v, 36)
			}
		case "author":
			if parsed.Author == "" {
				parsed.Author = truncateRunes(v, 32)
			}
		case "description":
			if parsed.Description == "" {
				parsed.Description = truncateRunes(v, 100)
			}
		case "mode":
			if strings.EqualFold(v, "dark") {
				parsed.Mode = "dark"
			} else if strings.EqualFold(v, "light") {
				parsed.Mode = "light"
			}
		}
	}
}

func truncateRunes(s string, maxLen int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= maxLen {
		return string(r)
	}
	return string(r[:maxLen])
}

// upsertCSSNameMetadata replaces an existing @name metadata comment in the header (first 60 lines)
// or prepends `/* @name <name> */` so an explicit user-provided name persists across disk reloads.
func upsertCSSNameMetadata(cleanCSS, displayName string) string {
	safeName := strings.NewReplacer("*/", "", "\r", "", "\n", "").Replace(displayName)
	safeName = strings.TrimSpace(safeName)
	if safeName == "" {
		return cleanCSS
	}

	lines := strings.Split(cleanCSS, "\n")
	limit := len(lines)
	if limit > 60 {
		limit = 60
	}
	for i := 0; i < limit; i++ {
		m := reMetaTagLine.FindStringSubmatch(lines[i])
		if len(m) < 3 || !strings.EqualFold(m[1], "name") {
			continue
		}
		idx := strings.Index(strings.ToLower(lines[i]), "@name")
		if idx < 0 {
			continue
		}
		prefix := lines[i][:idx]
		suffix := ""
		if strings.HasSuffix(strings.TrimSpace(lines[i]), "*/") {
			suffix = " */"
		}
		lines[i] = prefix + "@name " + safeName + suffix
		return strings.Join(lines, "\n")
	}
	return fmt.Sprintf("/* @name %s */\n%s", safeName, cleanCSS)
}
