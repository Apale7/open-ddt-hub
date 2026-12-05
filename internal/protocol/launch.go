package protocol

import (
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strings"
	"time"
)

var ErrLaunchParamsNotFound = errors.New("未能在进服页面中解析出 Flash 启动参数")

const maxPlayRedirectHops = 6

var (
	reObjectTagFull = regexp.MustCompile(`(?is)<object\b([^>]*)>(.*?)</object>`)
	reParamTag      = regexp.MustCompile(`(?is)<param\b([^>]*)/?>`)
	reEmbedTag      = regexp.MustCompile(`(?is)<embed\b([^>]*)/?>`)
	reIframeTag     = regexp.MustCompile(`(?is)<i?frame\b([^>]*)/?>`)
	reMetaRefresh   = regexp.MustCompile(`(?is)<meta[^>]+http-equiv\s*=\s*["']?refresh["']?[^>]+content\s*=\s*["'][^"']*url\s*=\s*([^"'\s;>]+)`)
	reAttrKV        = regexp.MustCompile(`([a-zA-Z0-9_:-]+)\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'=<>` + "`" + `]+))`)
	reSWFObjectCall = regexp.MustCompile(`(?is)swfobject\.embedSWF\s*\(\s*["']([^"']+\.swf[^"']*)["']`)
	reACFLRun       = regexp.MustCompile(`(?is)AC_FL_RunContent\s*\((.*?)\)`)
	reQuotedStrArg  = regexp.MustCompile(`["']([^"']*)["']`)
	reQuotedSWFURL  = regexp.MustCompile(`(?i)["']((?:https?:)?//[^"'\s<>]+?\.swf(?:\?[^"'\s<>]*)?|[a-zA-Z0-9_./-]*Loading\.swf(?:\?[^"'\s<>]*)?)["']`)
	reJSFlashVarsKV = regexp.MustCompile(`(?is)\bflashvars\s*[=:]\s*["']([^"']+)["']`)
	reJSFlashVarsOb = regexp.MustCompile(`(?is)\b(?:var|let|const)?\s*flashvars\s*=\s*\{([^}]+)\}`)
	reJSFlashVarsAp = regexp.MustCompile(`(?is)\bflashvars\.([a-zA-Z0-9_]+)\s*=\s*["']([^"']*)["']`)
	reJSAddVariable = regexp.MustCompile(`(?is)\.addVariable\s*\(\s*["']([^"']+)["']\s*,\s*["']([^"']*)["']\s*\)`)
	reJSObjProp     = regexp.MustCompile(`([a-zA-Z0-9_]+)\s*:\s*["']([^"']*)["']`)
	reJSLocation    = regexp.MustCompile(`(?is)(?:window\.|top\.|self\.|document\.)?location(?:\.href)?\s*=\s*["']([^"']+)["']|location\.replace\(\s*["']([^"']+)["']\s*\)`)
	reJSIframeSrc   = regexp.MustCompile(`(?is)(?:attr\(\s*["']src["']\s*,\s*|\.src\s*=\s*|(?:game_?url|play_?url|iframe_?url|frame_?url|login_?url)\s*=\s*)["']((?:https?:)?//[^"'\s<>]+|/[^"'\s<>]+)["']`)
	reAnyHTTPURL    = regexp.MustCompile(`(?i)(?:https?:)?//[a-zA-Z0-9._-]+(?::\d+)?/[^\s"'<>\\]+`)
)

var ignoredPortalSWFs = []string{
	"begingame.swf",
	"expressinstall.swf",
	"clipboard.swf",
	"zero.swf",
	"zeroclipboard",
}

type GameLaunchParams struct {
	ServerID  string   `json:"server_id,omitempty"`
	PageURL   string   `json:"page_url"`
	MovieURL  string   `json:"movie_url"`
	FlashVars string   `json:"flash_vars,omitempty"`
	BaseURL   string   `json:"base_url,omitempty"`
	WMode     string   `json:"wmode,omitempty"`
	BGColor   string   `json:"bgcolor,omitempty"`
	Trace     []string `json:"trace,omitempty"`
}

// RedactedSummary returns a safe diagnostic string with sensitive tokens masked.
func (p *GameLaunchParams) RedactedSummary() string {
	if p == nil {
		return "<nil>"
	}
	return fmt.Sprintf("movie=%s base=%s wmode=%s flashvars=%s page=%s",
		redactURLQuery(p.MovieURL),
		redactURLQuery(p.BaseURL),
		p.WMode,
		redactQueryString(p.FlashVars),
		redactURLQuery(p.PageURL),
	)
}

func isWANPortalPlayWrapper(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	path := strings.ToLower(u.Path)
	return (host == "www.wan.com" || host == "wan.com" || host == "ddt.wan.com") &&
		strings.Contains(path, "/game/play")
}

func hasSubstantialGameParams(p *GameLaunchParams) bool {
	if p == nil || p.MovieURL == "" {
		return false
	}
	if strings.TrimSpace(p.FlashVars) != "" {
		return true
	}
	u, err := url.Parse(p.MovieURL)
	if err != nil {
		return false
	}
	return u.RawQuery != ""
}

// ExtractFlashLaunchParams parses <object>, <embed>, AC_FL_RunContent, swfobject.embedSWF, or quoted Loading.swf URLs.
func ExtractFlashLaunchParams(pageHTML string, pageURL string) (*GameLaunchParams, bool) {
	baseDocURL, _ := url.Parse(pageURL)
	defaultBase := directoryURL(baseDocURL)

	// 1. <object ...> ... <param ...> [<embed ...>] </object>
	for _, om := range reObjectTagFull.FindAllStringSubmatch(pageHTML, -1) {
		objAttrs := parseHTMLAttrs(om[1])
		inner := om[2]
		props := make(map[string]string)
		if d := strings.TrimSpace(objAttrs["data"]); d != "" {
			props["movie"] = d
		}
		for _, pm := range reParamTag.FindAllStringSubmatch(inner, -1) {
			attrs := parseHTMLAttrs(pm[1])
			name := strings.ToLower(strings.TrimSpace(attrs["name"]))
			val := strings.TrimSpace(attrs["value"])
			if name != "" && val != "" {
				props[name] = val
			}
		}
		// Merge nested <embed> attributes if any property was only placed on <embed>
		for _, em := range reEmbedTag.FindAllStringSubmatch(inner, -1) {
			eAttrs := parseHTMLAttrs(em[1])
			if props["movie"] == "" && eAttrs["src"] != "" {
				props["movie"] = eAttrs["src"]
			}
			for _, k := range []string{"flashvars", "base", "wmode", "bgcolor"} {
				if props[k] == "" && eAttrs[k] != "" {
					props[k] = eAttrs[k]
				}
			}
		}
		movie := props["movie"]
		if movie == "" {
			movie = props["src"]
		}
		if movie != "" && !isIgnoredPortalSWF(movie) {
			return buildLaunchParams(pageURL, defaultBase, movie, props["flashvars"], props["base"], props["wmode"], props["bgcolor"]), true
		}
	}

	// 2. Standalone <embed src="..." flashvars="..." ...>
	for _, em := range reEmbedTag.FindAllStringSubmatch(pageHTML, -1) {
		attrs := parseHTMLAttrs(em[1])
		src := strings.TrimSpace(attrs["src"])
		if src == "" || isIgnoredPortalSWF(src) || !looksLikeSWF(src, attrs["type"]) {
			continue
		}
		return buildLaunchParams(pageURL, defaultBase, src, attrs["flashvars"], attrs["base"], attrs["wmode"], attrs["bgcolor"]), true
	}

	// 3. Classic 7road/Adobe AC_FL_RunContent('k1','v1','k2','v2',...)
	for _, am := range reACFLRun.FindAllStringSubmatch(pageHTML, -1) {
		argMatches := reQuotedStrArg.FindAllStringSubmatch(am[1], -1)
		props := make(map[string]string)
		for i := 0; i+1 < len(argMatches); i += 2 {
			k := strings.ToLower(strings.TrimSpace(argMatches[i][1]))
			v := strings.TrimSpace(argMatches[i+1][1])
			if k != "" {
				props[k] = v
			}
		}
		movie := props["movie"]
		if movie == "" {
			movie = props["src"]
		}
		if movie != "" {
			movie = ensureSWFExtension(movie)
			if !isIgnoredPortalSWF(movie) {
				return buildLaunchParams(pageURL, defaultBase, movie, props["flashvars"], props["base"], props["wmode"], props["bgcolor"]), true
			}
		}
	}

	// 4. swfobject.embedSWF(...) or quoted Loading.swf URL (skipped on wan.com wrapper unless carrying query/flashvars)
	movieCandidate := ""
	if sm := reSWFObjectCall.FindStringSubmatch(pageHTML); len(sm) == 2 && !isIgnoredPortalSWF(sm[1]) {
		movieCandidate = sm[1]
	} else if !isWANPortalPlayWrapper(pageURL) {
		for _, qm := range reQuotedSWFURL.FindAllStringSubmatch(pageHTML, -1) {
			cand := strings.TrimSpace(qm[1])
			if cand != "" && !isIgnoredPortalSWF(cand) {
				movieCandidate = cand
				break
			}
		}
	}
	if movieCandidate != "" {
		fv := extractJSFlashVars(pageHTML)
		return buildLaunchParams(pageURL, defaultBase, movieCandidate, fv, "", "", ""), true
	}

	return nil, false
}

func ensureSWFExtension(movie string) string {
	qIdx := strings.IndexByte(movie, '?')
	pathPart := movie
	queryPart := ""
	if qIdx >= 0 {
		pathPart = movie[:qIdx]
		queryPart = movie[qIdx:]
	}
	if !strings.HasSuffix(strings.ToLower(pathPart), ".swf") {
		pathPart += ".swf"
	}
	return pathPart + queryPart
}

func extractJSFlashVars(pageHTML string) string {
	if fm := reJSFlashVarsKV.FindStringSubmatch(pageHTML); len(fm) == 2 {
		return fm[1]
	}
	var pairs []string
	seen := make(map[string]bool)
	if om := reJSFlashVarsOb.FindStringSubmatch(pageHTML); len(om) == 2 {
		for _, kv := range reJSObjProp.FindAllStringSubmatch(om[1], -1) {
			seen[kv[1]] = true
			pairs = append(pairs, url.QueryEscape(kv[1])+"="+url.QueryEscape(kv[2]))
		}
	}
	for _, ap := range reJSFlashVarsAp.FindAllStringSubmatch(pageHTML, -1) {
		if !seen[ap[1]] {
			seen[ap[1]] = true
			pairs = append(pairs, url.QueryEscape(ap[1])+"="+url.QueryEscape(ap[2]))
		}
	}
	for _, av := range reJSAddVariable.FindAllStringSubmatch(pageHTML, -1) {
		if !seen[av[1]] {
			seen[av[1]] = true
			pairs = append(pairs, url.QueryEscape(av[1])+"="+url.QueryEscape(av[2]))
		}
	}
	return strings.Join(pairs, "&")
}

// Extract4399GameBoxURL extracts the embedded game server iframe URL (e.g. #game_box pointing to
// http://login.ddts.aiykj.com/4399/Auth?...) from a 4399 togame.php shell HTML page.
func Extract4399GameBoxURL(pageHTML, pageURL string) string {
	baseDoc, _ := url.Parse(strings.TrimSpace(pageURL))
	var fallback string
	for _, im := range reIframeTag.FindAllStringSubmatch(pageHTML, -1) {
		attrs := parseHTMLAttrs(im[1])
		rawSrc := strings.TrimSpace(attrs["src"])
		if rawSrc == "" {
			rawSrc = strings.TrimSpace(attrs["data-src"])
		}
		if rawSrc == "" || isIgnoredHopTarget(rawSrc) {
			continue
		}
		resolved := resolveRefURL(baseDoc, rawSrc)
		u, err := url.Parse(resolved)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			continue
		}
		id := strings.ToLower(strings.TrimSpace(attrs["id"]))
		name := strings.ToLower(strings.TrimSpace(attrs["name"]))
		if id == "game_box" || name == "game_box" || id == "main_frame" || name == "game_frame" {
			return resolved
		}
		host := strings.ToLower(u.Hostname())
		if fallback == "" &&
			host != "web.4399.com" &&
			host != "record.4399.com" &&
			host != "apps.4399.com" &&
			host != "ptlogin.4399.com" {
			fallback = resolved
		}
	}
	return fallback
}

// ResolveExternalGameLaunch follows HTTP redirects, wrapper iframes, meta refresh, and JS redirects
// starting from a browser-authenticated channel game frame URL (such as 4399's #game_box Auth URL)
// using pure Go HTTP (immune to Chromium CSP upgrade-insecure-requests and Mixed Content blocks).
// Returns extracted Flash launch params, newly observed/seeded cookies per origin, a redacted hop trace, and final URL.
func ResolveExternalGameLaunch(
	ctx context.Context,
	entryURL string,
	referer string,
	seedCookies map[string]string,
) (*GameLaunchParams, map[string]string, []string, string, error) {
	currURL := strings.TrimSpace(entryURL)
	if currURL == "" {
		return nil, nil, nil, "", fmt.Errorf("entryURL is empty")
	}

	jar, _ := cookiejar.New(nil)
	for rawKey, hdr := range seedCookies {
		if !strings.HasPrefix(rawKey, "http://") && !strings.HasPrefix(rawKey, "https://") {
			continue
		}
		u, err := url.Parse(rawKey)
		if err != nil || u.Host == "" {
			continue
		}
		var cookies []*http.Cookie
		for _, seg := range strings.Split(hdr, ";") {
			seg = strings.TrimSpace(seg)
			eq := strings.IndexByte(seg, '=')
			if eq <= 0 {
				continue
			}
			n := strings.TrimSpace(seg[:eq])
			v := strings.TrimSpace(seg[eq+1:])
			if n != "" {
				cookies = append(cookies, &http.Cookie{Name: n, Value: v, Path: "/"})
			}
		}
		if len(cookies) > 0 {
			jar.SetCookies(u, cookies)
		}
	}

	var visitedURLs []string
	recordVisited := func(raw string) {
		if raw != "" {
			visitedURLs = append(visitedURLs, raw)
		}
	}

	var extTransport http.RoundTripper
	if dt, ok := http.DefaultTransport.(*http.Transport); ok && dt != nil {
		tr := dt.Clone()
		tr.DialContext = (&net.Dialer{
			Timeout:   9 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext
		extTransport = tr
	}

	hc := &http.Client{
		Jar:       jar,
		Timeout:   18 * time.Second,
		Transport: extTransport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return fmt.Errorf("too many redirects")
			}
			recordVisited(req.URL.String())
			if req.Header.Get("User-Agent") == "" {
				req.Header.Set("User-Agent", DefaultUserAgent)
			}
			return nil
		},
	}

	var trace []string
	visited := make(map[string]bool)
	curRef := strings.TrimSpace(referer)
	lastFinalURL := currURL

	collectCookies := func(extraTargets ...string) map[string]string {
		out := make(map[string]string)
		for k, v := range seedCookies {
			out[k] = v
		}
		all := append([]string(nil), visitedURLs...)
		all = append(all, extraTargets...)
		seenOrigin := make(map[string]bool)
		for _, raw := range all {
			u, err := url.Parse(strings.TrimSpace(raw))
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				continue
			}
			orig := u.Scheme + "://" + u.Host + "/"
			if seenOrigin[orig] {
				continue
			}
			seenOrigin[orig] = true
			if origU, err2 := url.Parse(orig); err2 == nil {
				cks := jar.Cookies(origU)
				if len(cks) > 0 {
					parts := make([]string, 0, len(cks))
					for _, ck := range cks {
						if ck.Name != "" {
							parts = append(parts, ck.Name+"="+ck.Value)
						}
					}
					if len(parts) > 0 {
						hdr := strings.Join(parts, "; ")
						out[orig] = hdr
						out[strings.ToLower(u.Hostname())] = hdr
					}
				}
			}
		}
		return out
	}

	for hop := 0; hop < maxPlayRedirectHops; hop++ {
		if visited[currURL] {
			trace = append(trace, fmt.Sprintf("hop %d: loop detected at %s", hop+1, redactURLQuery(currURL)))
			break
		}
		visited[currURL] = true
		recordVisited(currURL)

		var resp *http.Response
		var reqErr error
		var activeCancel context.CancelFunc
		for attempt := 0; attempt < 2; attempt++ {
			attemptCtx, attemptCancel := context.WithTimeout(ctx, 10*time.Second)
			req, buildErr := http.NewRequestWithContext(attemptCtx, http.MethodGet, currURL, nil)
			if buildErr != nil {
				attemptCancel()
				return nil, nil, trace, lastFinalURL, fmt.Errorf("build request (hop %d): %w", hop+1, SanitizeTransportError(buildErr))
			}
			req.Header.Set("User-Agent", DefaultUserAgent)
			req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
			req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9")
			if curRef != "" {
				req.Header.Set("Referer", curRef)
			}

			resp, reqErr = hc.Do(req)
			if reqErr == nil {
				activeCancel = attemptCancel
				break
			}
			attemptCancel()
			reqErr = SanitizeTransportError(reqErr)
			if attempt == 0 && ctx.Err() == nil && IsRetryableNetworkError(reqErr) {
				trace = append(trace, fmt.Sprintf("hop %d: attempt 1 failed from %s (%v), retrying", hop+1, redactURLQuery(currURL), reqErr))
				select {
				case <-time.After(350 * time.Millisecond):
				case <-ctx.Done():
					return nil, nil, trace, lastFinalURL, fmt.Errorf("request game frame (hop %d): %w", hop+1, ctx.Err())
				}
				continue
			}
			break
		}
		if reqErr != nil {
			trace = append(trace, fmt.Sprintf("hop %d: request error from %s: %v", hop+1, redactURLQuery(currURL), reqErr))
			return nil, nil, trace, lastFinalURL, fmt.Errorf("request game frame (hop %d): %w", hop+1, reqErr)
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
		_ = resp.Body.Close()
		if activeCancel != nil {
			activeCancel()
		}
		if readErr != nil {
			return nil, nil, trace, lastFinalURL, fmt.Errorf("read game frame (hop %d): %w", hop+1, SanitizeTransportError(readErr))
		}

		if resp.Request != nil && resp.Request.URL != nil {
			currURL = resp.Request.URL.String()
			lastFinalURL = currURL
			recordVisited(currURL)
		}
		pageHTML := string(body)
		trace = append(trace, summarizePageHop(hop+1, resp.StatusCode, currURL, pageHTML))

		if resp.StatusCode >= 400 {
			return nil, collectCookies(currURL), trace, lastFinalURL, &HTTPStatusError{
				StatusCode: resp.StatusCode,
				Host:       hostFromURL(currURL),
				Hop:        hop + 1,
			}
		}

		// 1. Direct binary SWF response
		if strings.HasPrefix(pageHTML, "FWS") || strings.HasPrefix(pageHTML, "CWS") || strings.HasPrefix(pageHTML, "ZWS") {
			u, _ := url.Parse(currURL)
			p := &GameLaunchParams{
				PageURL:  currURL,
				MovieURL: currURL,
				BaseURL:  directoryURL(u),
				WMode:    "Direct",
				BGColor:  "000000",
				Trace:    trace,
			}
			return p, collectCookies(p.PageURL, p.BaseURL, p.MovieURL), trace, lastFinalURL, nil
		}

		nextURL := extractNextGameHopURL(pageHTML, currURL)
		params, hasFlash := ExtractFlashLaunchParams(pageHTML, currURL)
		if hasFlash && (nextURL == "" || hasSubstantialGameParams(params)) {
			params.Trace = trace
			return params, collectCookies(params.PageURL, params.BaseURL, params.MovieURL, ExtractBridgeConfigURL(params)), trace, lastFinalURL, nil
		}
		if nextURL != "" && !visited[nextURL] {
			trace = append(trace, fmt.Sprintf("hop %d -> following next hop: %s", hop+1, redactURLQuery(nextURL)))
			curRef = currURL
			currURL = nextURL
			continue
		}
		if hasFlash {
			params.Trace = trace
			return params, collectCookies(params.PageURL, params.BaseURL, params.MovieURL, ExtractBridgeConfigURL(params)), trace, lastFinalURL, nil
		}
		break
	}

	return nil, collectCookies(lastFinalURL), trace, lastFinalURL, ErrLaunchParamsNotFound
}

func buildLaunchParams(pageURL, defaultBase, rawMovie, rawFlashVars, rawBase, rawWMode, rawBG string) *GameLaunchParams {
	baseDoc, _ := url.Parse(pageURL)
	movie := resolveRefURL(baseDoc, strings.TrimSpace(html.UnescapeString(rawMovie)))
	fv := strings.TrimSpace(html.UnescapeString(rawFlashVars))

	baseURL := defaultBase
	if strings.TrimSpace(rawBase) != "" {
		baseURL = resolveRefURL(baseDoc, strings.TrimSpace(html.UnescapeString(rawBase)))
	}

	// Normalize browser-only windowless modes ("transparent"/"opaque") to "Direct"
	// so native windowed IOleInPlaceSite renders with hardware acceleration and never goes blank.
	wmode := strings.TrimSpace(rawWMode)
	switch strings.ToLower(wmode) {
	case "", "transparent", "opaque":
		wmode = "Direct"
	case "window":
		wmode = "Window"
	case "direct":
		wmode = "Direct"
	}

	bg := strings.TrimPrefix(strings.TrimSpace(rawBG), "#")
	if bg == "" {
		bg = "000000"
	}

	return &GameLaunchParams{
		PageURL:   pageURL,
		MovieURL:  movie,
		FlashVars: fv,
		BaseURL:   baseURL,
		WMode:     wmode,
		BGColor:   bg,
	}
}

func extractNextGameHopURL(pageHTML string, currPageURL string) string {
	baseDoc, _ := url.Parse(currPageURL)

	// 1. Check <iframe> / <frame> (src or data-src)
	var fallbackIframe string
	for _, im := range reIframeTag.FindAllStringSubmatch(pageHTML, -1) {
		attrs := parseHTMLAttrs(im[1])
		src := strings.TrimSpace(attrs["src"])
		if src == "" {
			src = strings.TrimSpace(attrs["data-src"])
		}
		if src == "" || isIgnoredHopTarget(src) {
			continue
		}
		resolved := resolveRefURL(baseDoc, src)
		lowSrc := strings.ToLower(src)
		idOrName := strings.ToLower(attrs["id"] + " " + attrs["name"] + " " + attrs["class"])
		if strings.Contains(idOrName, "game") || strings.Contains(idOrName, "main") || strings.Contains(idOrName, "play") ||
			strings.Contains(lowSrc, "ddt") || strings.Contains(lowSrc, "7road") ||
			strings.Contains(lowSrc, "login") || strings.Contains(lowSrc, "play") || strings.Contains(lowSrc, "default.aspx") {
			return resolved
		}
		if fallbackIframe == "" {
			fallbackIframe = resolved
		}
	}
	if fallbackIframe != "" {
		return fallbackIframe
	}

	// 2. Dynamic JS iframe/game URL assignment (.attr("src", "..."), game_url = "...", etc.)
	for _, jm := range reJSIframeSrc.FindAllStringSubmatch(pageHTML, -1) {
		cand := strings.TrimSpace(html.UnescapeString(jm[1]))
		if cand == "" || isIgnoredHopTarget(cand) {
			continue
		}
		return resolveRefURL(baseDoc, cand)
	}

	// 3. <meta http-equiv="refresh" content="0;url=...">
	if mm := reMetaRefresh.FindStringSubmatch(pageHTML); len(mm) == 2 {
		target := strings.Trim(html.UnescapeString(mm[1]), `"'`)
		if target != "" && !isIgnoredHopTarget(target) {
			return resolveRefURL(baseDoc, target)
		}
	}

	// 4. JS location redirect (filtering out homepage/account/logout fallbacks)
	for _, jm := range reJSLocation.FindAllStringSubmatch(pageHTML, -1) {
		target := jm[1]
		if target == "" {
			target = jm[2]
		}
		target = strings.TrimSpace(html.UnescapeString(target))
		if target == "" || isIgnoredHopTarget(target) || isNonGamePortalFallback(target, currPageURL) {
			continue
		}
		return resolveRefURL(baseDoc, target)
	}

	// 5. On wan.com/game/play/... wrapper pages, scan for any external game server login URL in script
	if isWANPortalPlayWrapper(currPageURL) {
		for _, rawU := range reAnyHTTPURL.FindAllString(pageHTML, -1) {
			cand := strings.TrimSpace(html.UnescapeString(rawU))
			if isLikelyExternalGameServerURL(cand) {
				return resolveRefURL(baseDoc, cand)
			}
		}
	}

	return ""
}

func isIgnoredHopTarget(src string) bool {
	low := strings.ToLower(strings.TrimSpace(src))
	if low == "" || low == "#" || low == "/" ||
		strings.HasPrefix(low, "javascript:") ||
		strings.EqualFold(low, "about:blank") {
		return true
	}
	for _, bad := range []string{
		"hm.baidu.com",
		"bdimg.share.baidu.com",
		"crm2.qq.com",
		"graph.qq.com",
		"turing.captcha.qcloud.com",
		"static.wan.com",
	} {
		if strings.Contains(low, bad) {
			return true
		}
	}
	return false
}

func isNonGamePortalFallback(target, currPageURL string) bool {
	u, err := url.Parse(target)
	if err != nil {
		return true
	}
	p := strings.ToLower(u.Path)
	if p == "" || p == "/" {
		return true
	}
	for _, skip := range []string{
		"/accounts/",
		"/members/",
		"/pay",
		"/shop/",
		"/server/",
		"/index/gamenologin",
	} {
		if strings.HasPrefix(p, skip) {
			return true
		}
	}
	if currU, err := url.Parse(currPageURL); err == nil {
		resolved := currU.ResolveReference(u)
		if resolved.String() == currU.String() {
			return true
		}
	}
	return false
}

func isLikelyExternalGameServerURL(rawU string) bool {
	if isIgnoredHopTarget(rawU) {
		return false
	}
	u, err := url.Parse(rawU)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if host == "" || host == "www.wan.com" || host == "wan.com" || host == "ddt.wan.com" || host == "www.adobe.com" || host == "get.adobe.com" {
		return false
	}
	low := strings.ToLower(rawU)
	if strings.HasSuffix(strings.ToLower(u.Path), ".js") ||
		strings.HasSuffix(strings.ToLower(u.Path), ".css") ||
		strings.HasSuffix(strings.ToLower(u.Path), ".png") ||
		strings.HasSuffix(strings.ToLower(u.Path), ".jpg") ||
		strings.HasSuffix(strings.ToLower(u.Path), ".gif") ||
		strings.HasSuffix(strings.ToLower(u.Path), ".ico") {
		return false
	}
	return strings.Contains(low, "ddt") ||
		strings.Contains(low, "7road") ||
		strings.Contains(low, "login") ||
		strings.Contains(low, "play") ||
		strings.Contains(low, "default.aspx") ||
		u.RawQuery != ""
}

func summarizePageHop(hop int, status int, pageURL string, pageHTML string) string {
	var iframes, objects, embeds, swfs []string
	baseDoc, _ := url.Parse(pageURL)

	for _, im := range reIframeTag.FindAllStringSubmatch(pageHTML, 5) {
		attrs := parseHTMLAttrs(im[1])
		src := attrs["src"]
		if src == "" {
			src = attrs["data-src"]
		}
		iframes = append(iframes, fmt.Sprintf("id=%q src=%s", attrs["id"], redactURLQuery(resolveRefURL(baseDoc, src))))
	}
	for _, om := range reObjectTagFull.FindAllStringSubmatch(pageHTML, 5) {
		var mv, fv string
		for _, pm := range reParamTag.FindAllStringSubmatch(om[2], -1) {
			a := parseHTMLAttrs(pm[1])
			switch strings.ToLower(a["name"]) {
			case "movie", "src":
				mv = a["value"]
			case "flashvars":
				fv = a["value"]
			}
		}
		objects = append(objects, fmt.Sprintf("movie=%s fv_len=%d", redactURLQuery(mv), len(fv)))
	}
	for _, em := range reEmbedTag.FindAllStringSubmatch(pageHTML, 5) {
		a := parseHTMLAttrs(em[1])
		embeds = append(embeds, fmt.Sprintf("src=%s fv_len=%d", redactURLQuery(a["src"]), len(a["flashvars"])))
	}
	for _, qm := range reQuotedSWFURL.FindAllStringSubmatch(pageHTML, 5) {
		swfs = append(swfs, redactURLQuery(qm[1]))
	}

	return fmt.Sprintf("hop %d: status=%d url=%s bytes=%d iframes=%v objects=%v embeds=%v quoted_swfs=%v ac_fl=%v",
		hop, status, redactURLQuery(pageURL), len(pageHTML), iframes, objects, embeds, swfs, reACFLRun.MatchString(pageHTML))
}

func parseHTMLAttrs(rawAttrs string) map[string]string {
	out := make(map[string]string)
	for _, m := range reAttrKV.FindAllStringSubmatch(rawAttrs, -1) {
		key := strings.ToLower(strings.TrimSpace(m[1]))
		val := m[2]
		if val == "" && m[3] != "" {
			val = m[3]
		} else if val == "" && m[4] != "" {
			val = m[4]
		}
		out[key] = html.UnescapeString(val)
	}
	return out
}

func isIgnoredPortalSWF(u string) bool {
	low := strings.ToLower(u)
	for _, ig := range ignoredPortalSWFs {
		if strings.Contains(low, ig) {
			return true
		}
	}
	return false
}

func looksLikeSWF(src, mimeType string) bool {
	if strings.EqualFold(strings.TrimSpace(mimeType), "application/x-shockwave-flash") {
		return true
	}
	low := strings.ToLower(src)
	return strings.Contains(low, ".swf")
}

func resolveRefURL(base *url.URL, ref string) string {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return ""
	}
	u, err := url.Parse(ref)
	if err != nil {
		return ref
	}
	if base != nil {
		return base.ResolveReference(u).String()
	}
	return u.String()
}

func directoryURL(u *url.URL) string {
	if u == nil {
		return ""
	}
	cp := *u
	cp.RawQuery = ""
	cp.Fragment = ""
	idx := strings.LastIndex(cp.Path, "/")
	if idx >= 0 {
		cp.Path = cp.Path[:idx+1]
	} else {
		cp.Path = "/"
	}
	return cp.String()
}

var sensitiveParamKeys = map[string]bool{
	"key":      true,
	"pwd":      true,
	"password": true,
	"token":    true,
	"sign":     true,
	"ticket":   true,
	"auth":     true,
	"content":  true,
	"code":     true,
}

func redactURLQuery(rawURL string) string {
	if rawURL == "" {
		return ""
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.RawQuery == "" {
		return rawURL
	}
	u.RawQuery = redactQueryString(u.RawQuery)
	return u.String()
}

func redactQueryString(rawQuery string) string {
	if rawQuery == "" {
		return ""
	}
	vals, err := url.ParseQuery(rawQuery)
	if err != nil {
		return "<redacted>"
	}
	for k := range vals {
		low := strings.ToLower(k)
		if sensitiveParamKeys[low] || strings.Contains(low, "key") || strings.Contains(low, "token") || strings.Contains(low, "pwd") || strings.Contains(low, "sign") {
			vals.Set(k, "***")
		}
	}
	return strings.ReplaceAll(vals.Encode(), "%2A%2A%2A", "***")
}
