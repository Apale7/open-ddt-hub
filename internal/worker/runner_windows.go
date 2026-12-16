//go:build windows

package worker

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"ddt-hub/internal/diaglog"
	"ddt-hub/internal/flashhost"
	"ddt-hub/internal/loading"
	"ddt-hub/internal/protocol"
)

// LaunchPayload is sent once from the main shell to the worker process via stdin (never via CLI args).
type LaunchPayload struct {
	SessionID           string                     `json:"session_id"`
	AccountID           string                     `json:"account_id"`
	Channel             string                     `json:"channel,omitempty"`
	Username            string                     `json:"username"`
	Password            string                     `json:"password,omitempty"`
	ServerKey           string                     `json:"server_key"`
	ServerName          string                     `json:"server_name"`
	EndpointID          string                     `json:"endpoint_id,omitempty"`
	PlayURL             string                     `json:"play_url,omitempty"`
	PreResolvedLaunch   *protocol.GameLaunchParams `json:"pre_resolved_launch,omitempty"`
	CookieMap           map[string]string          `json:"cookie_map,omitempty"`
	Referer             string                     `json:"referer,omitempty"`
	OCXPath             string                     `json:"ocx_path"`
	InitialMuted        bool                       `json:"initial_muted"`
	FlashQuality        string                     `json:"flash_quality"`                  // "low" | "medium" | "high" | "best"
	LoadingAccelMode    string                     `json:"loading_accel_mode,omitempty"`   // "standard" | "fast" (default) | "turbo"
	BackgroundSyncMode  string                     `json:"background_sync_mode,omitempty"` // "off" | "smart" | "always"
	BackgroundCapture   bool                       `json:"background_capture,omitempty"`   // Keep background/minimized workers WS_VISIBLE for external capture
	FontEnhance         bool                       `json:"font_enhance"`                   // true = enhanced device fonts + AA, false = native SimSun
	InitialSpeed        float64                    `json:"initial_speed,omitempty"`
	OwnerHWND           uint64                     `json:"owner_hwnd,omitempty"`
	SharedAssetCacheURL string                     `json:"shared_asset_cache_url,omitempty"`
	AuthToken           string                     `json:"auth_token,omitempty"`
	EnableExtObserver   bool                       `json:"enable_ext_observer,omitempty"`
}

// WorkerReport is pushed to the main shell over localhost HTTP to keep UI & state synchronized.
type WorkerReport struct {
	PerfIncident     *PerfIncident                  `json:"perf_incident,omitempty"`
	SessionID        string                         `json:"session_id"`
	AccountID        string                         `json:"account_id"`
	Stage            string                         `json:"stage"` // "logging_in" | "resolving" | "loading" | "online" | "error" | "closed"
	Error            string                         `json:"error,omitempty"`
	ErrorCode        string                         `json:"error_code,omitempty"`
	RoleID           string                         `json:"role_id,omitempty"`
	RoleNick         string                         `json:"role_nick,omitempty"`
	RoleGrade        int                            `json:"role_grade,omitempty"`
	RoleFightPower   int64                          `json:"role_fight_power,omitempty"`
	Profile          *protocol.PlayerProfileSummary `json:"profile,omitempty"`
	MailSummary      *protocol.MailSummaryState     `json:"mail_summary,omitempty"`
	TCPKeyReady      bool                           `json:"tcp_key_ready,omitempty"`
	TCPDisconnected  bool                           `json:"tcp_disconnected,omitempty"`
	TCPPackets       int64                          `json:"tcp_packets,omitempty"`
	FlashSite        string                         `json:"flash_site,omitempty"`
	MovieHost        string                         `json:"movie_host,omitempty"`
	MovieProxyPrefix string                         `json:"movie_proxy_prefix,omitempty"`
	Room             *protocol.RoomState            `json:"room,omitempty"`
	Labyrinth        *protocol.LabyrinthState       `json:"labyrinth,omitempty"`
	Chat             *protocol.ChatMessage          `json:"chat,omitempty"`
	// Battle turn detection fields (event-driven deadline timestamp avoids per-second IPC traffic)
	Attention         string `json:"attention,omitempty"`          // "" | "my_turn"
	AttentionExplicit bool   `json:"attention_explicit,omitempty"` // true when fallback explicitly sets or clears Attention without Room
	TurnCountdown     int    `json:"turn_countdown,omitempty"`     // initial seconds for this turn
	TurnDeadlineMs    int64  `json:"turn_deadline_ms,omitempty"`   // unix ms deadline for local UI countdown
	ProWorkerReport
	StreamerWorkerReport
	PlaymodWorkerReport
}

func fillReportTurnFields(rep *WorkerReport, r protocol.RoomState) {
	if r.MyTurn {
		rep.Attention = "my_turn"
		rep.TurnCountdown = r.TurnDuration
		rep.TurnDeadlineMs = r.TurnDeadlineMs
	} else {
		rep.Attention = ""
		rep.TurnCountdown = 0
		rep.TurnDeadlineMs = 0
	}
}

// RunWorker executes inside `ddthub.exe --worker ...` as an isolated pure DirectNative Flash 19 host process.
func RunWorker(shmName, reportURL, authToken string) int {
	// Keep Go's default GOMAXPROCS (NumCPU) so Flash OCX native threads entering Go IAT callbacks
	// (QPC/SetWaitableTimer/Paint) tens of thousands of times/sec never stall waiting for a Go P.
	diaglog.SetBreadcrumb("worker:dpi_init")
	log.Printf("[worker] boot pid=%d", os.Getpid())
	flashhost.EnablePerMonitorDPIv2()

	diaglog.SetBreadcrumb("worker:read_stdin")
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	if !sc.Scan() {
		log.Printf("[worker] failed to read launch payload from stdin: %v", sc.Err())
		return 2
	}
	var payload LaunchPayload
	if err := json.Unmarshal(sc.Bytes(), &payload); err != nil {
		log.Printf("[worker] invalid launch payload: %v", err)
		return 2
	}
	if authToken == "" && payload.AuthToken != "" {
		authToken = payload.AuthToken
	}
	payload.AuthToken = ""
	policy := loading.For(payload.LoadingAccelMode)
	accelMode := policy.Mode
	payload.LoadingAccelMode = accelMode
	if policy.TuneWorker {
		TuneWorkerRuntimeMemory()
	}
	flashhost.SetForegroundDirectPaintThrough(policy.DirectPaintThrough)
	log.Printf("[worker] payload ok ch=%s srv=%s ocx=%s quality=%s accel=%s bgsync=%s bgcap=%v fontEnhance=%v speed=%.2f preResolved=%v",
		payload.Channel, payload.ServerKey, filepath.Base(payload.OCXPath),
		payload.FlashQuality, accelMode, payload.BackgroundSyncMode, payload.BackgroundCapture, payload.FontEnhance,
		payload.InitialSpeed, payload.PreResolvedLaunch != nil)

	// Explicitly bypass any system/env HTTP proxy when talking to our local 127.0.0.1 shell server.
	httpClient := &http.Client{
		Timeout: 4 * time.Second,
		Transport: &http.Transport{
			Proxy: nil,
		},
	}
	waterfall := newWorkerLoginWaterfallTracker(time.Now())
	reportMetrics := &workerReportMetrics{}
	sendReport := func(rep WorkerReport) {
		if reportURL == "" {
			return
		}
		tRep := time.Now()
		rep.SessionID = payload.SessionID
		rep.AccountID = payload.AccountID
		raw, err := json.Marshal(rep)
		if err != nil {
			return
		}
		req, err := http.NewRequest(http.MethodPost, reportURL, bytes.NewReader(raw))
		if err != nil {
			log.Printf("[worker] sendReport build req failed (stage=%s): %v", rep.Stage, err)
			return
		}
		req.Header.Set("Content-Type", "application/json")
		if authToken != "" {
			req.Header.Set("X-DDTHub-Token", authToken)
		}
		resp, err := httpClient.Do(req)
		reportMetrics.record(time.Since(tRep).Nanoseconds())
		if err != nil {
			log.Printf("[worker] sendReport POST failed (stage=%s errCode=%s): %v", rep.Stage, rep.ErrorCode, err)
			return
		}
		if resp != nil {
			if resp.StatusCode >= 400 {
				log.Printf("[worker] sendReport HTTP %d (stage=%s)", resp.StatusCode, rep.Stage)
			}
			_ = resp.Body.Close()
		}
	}

	diaglog.SetBreadcrumb("worker:shm_open")
	fc, err := OpenFrameChannel(shmName)
	if err != nil {
		log.Printf("[worker] shm_open_failed: %v", err)
		sendReport(WorkerReport{Stage: "error", ErrorCode: "shm_open_failed", Error: fmt.Sprintf("打开共享内存失败: %v", err)})
		return 1
	}
	defer fc.Close()
	log.Printf("[worker] shm opened")

	var launch *protocol.GameLaunchParams
	var bridgeCookies map[string]string
	var bridgeReferer string
	var directWebCookies []protocol.SessionCookie

	// Network concurrency is process-wide and cannot be scoped to a single
	// login. Only the experimental worker changes the WinINet defaults.
	if policy.ExtendedWinINet {
		flashhost.ConfigureProcessWinINetConcurrency()
	}
	if policy.PreloadOCX {
		go flashhost.PreloadOCX(payload.OCXPath)
	}

	if payload.PreResolvedLaunch != nil && strings.TrimSpace(payload.PreResolvedLaunch.MovieURL) != "" {
		// Pre-resolved browser-login channel (e.g. qqgame_classic): skip 7road direct login completely.
		diaglog.SetBreadcrumb("worker:preresolved_cookies")
		payload.Password = ""
		launch = payload.PreResolvedLaunch
		bridgeCookies = payload.CookieMap
		bridgeReferer = strings.TrimSpace(payload.Referer)
		if bridgeReferer == "" {
			bridgeReferer = strings.TrimSpace(launch.PageURL)
		}
		for targetURL, ck := range payload.CookieMap {
			if strings.HasPrefix(targetURL, "http://") || strings.HasPrefix(targetURL, "https://") {
				flashhost.SyncWinINetCookies(targetURL, ck)
			}
		}
		log.Printf("[worker] pre-resolved launch cookies synced count=%d", len(payload.CookieMap))
	} else {
		var ok bool
		launch, directWebCookies, ok = resolveDirectWorkerLaunch(&payload, reportURL, authToken, sendReport)
		if !ok {
			return 1
		}
	}
	waterfall.mark("direct_login", time.Now())

	navigateURL := ""
	if reportURL != "" {
		if strings.HasSuffix(reportURL, "/internal/worker/report") {
			navigateURL = strings.TrimSuffix(reportURL, "/internal/worker/report") + "/internal/worker/navigate"
		} else if u, uErr := url.Parse(reportURL); uErr == nil && u.Host != "" {
			u.Path = "/internal/worker/navigate"
			u.RawQuery = ""
			navigateURL = u.String()
		}
	}
	navDebounce := newNavDebouncer(700 * time.Millisecond)
	var latestFillPath atomic.Value
	sendNavigate := func(targetURL, targetFrame, source string, isRecharge bool) {
		targetURL = strings.TrimSpace(targetURL)
		if navigateURL == "" || !isValidHTTPNavURL(targetURL) {
			return
		}
		if !navDebounce.Allow(targetURL, time.Now()) {
			return
		}
		fillPath, _ := latestFillPath.Load().(string)
		if !isRecharge {
			if protocol.IsSevenRoadPayURL(targetURL) {
				isRecharge = true
			} else if fillPath != "" && strings.EqualFold(strings.TrimRight(targetURL, "/"), strings.TrimRight(fillPath, "/")) {
				isRecharge = true
			}
		}
		ev := WorkerNavigateEvent{
			SessionID:  payload.SessionID,
			AccountID:  payload.AccountID,
			URL:        targetURL,
			Target:     targetFrame,
			Source:     source,
			IsRecharge: isRecharge,
		}
		// Only transmit in-memory wan.com portal cookies over authenticated localhost IPC for 7road recharge URLs.
		if len(directWebCookies) > 0 && protocol.NormalizeChannelID(payload.Channel) == protocol.Channel7RoadClassic &&
			(isRecharge || protocol.IsSevenRoadPayURL(targetURL)) {
			ev.Cookies = directWebCookies
		}
		raw, err := json.Marshal(ev)
		if err != nil {
			return
		}
		req, err := http.NewRequest(http.MethodPost, navigateURL, bytes.NewReader(raw))
		if err != nil {
			return
		}
		req.Header.Set("Content-Type", "application/json")
		if authToken != "" {
			req.Header.Set("X-DDTHub-Token", authToken)
		}
		resp, err := httpClient.Do(req)
		if err != nil {
			log.Printf("[worker] sendNavigate POST failed (src=%s): %v", source, err)
			return
		}
		if resp != nil {
			_ = resp.Body.Close()
		}
		// Wipe serialized payload buffer containing transient cookies ASAP.
		for i := range raw {
			raw[i] = 0
		}
		if u, uErr := url.Parse(targetURL); uErr == nil {
			log.Printf("[worker] navigate forwarded src=%s recharge=%v dest=%s://%s%s", source, isRecharge, u.Scheme, u.Host, u.Path)
		}
	}

	movieHost := ""
	if u, uErr := url.Parse(strings.TrimSpace(launch.MovieURL)); uErr == nil && u.Hostname() != "" {
		movieHost = strings.ToLower(u.Hostname())
	}

	// Step 3: Start isolated per-account Classic HTTP + TCP transparent streaming bridge
	diaglog.SetBreadcrumb("worker:bridge_start")
	sendReport(WorkerReport{Stage: "loading", MovieHost: movieHost})
	bridgeOpts := workerBridgeOptions(policy, payload.SharedAssetCacheURL, authToken)
	bridgeOpts.UpstreamCookies = bridgeCookies
	bridgeOpts.UpstreamReferer = bridgeReferer
	cacheEnabled := bridgeOpts.SharedAssetCacheURL != ""
	prefetchEnabled := cacheEnabled && len(bridgeCookies) == 0 && strings.TrimSpace(os.Getenv("DDTHUB_DISABLE_PREFETCH")) != "1"
	bridge, err := protocol.StartClassicBridge(bridgeOpts)
	if err != nil {
		log.Printf("[worker] bridge_start_failed: %v", err)
		sendReport(WorkerReport{Stage: "error", ErrorCode: "bridge_start_failed", Error: fmt.Sprintf("启动本地协议桥接失败: %v", err)})
		return 1
	}
	defer bridge.Close()
	payload.CookieMap = nil
	waterfall.mark("bridge", time.Now())
	log.Printf("[worker] bridge started movieHost=%s", movieHost)

	origLaunch := protocol.GameLaunchParams{
		MovieURL:  launch.MovieURL,
		FlashVars: launch.FlashVars,
		BaseURL:   launch.BaseURL,
	}
	prepareBridgeLaunch := func() (movie, flashVars, base string, sum protocol.LoadAttemptSummary) {
		movie = origLaunch.MovieURL
		flashVars = origLaunch.FlashVars
		base = origLaunch.BaseURL
		ctx, cancel := context.WithTimeout(context.Background(), 2500*time.Millisecond)
		defer cancel()
		if rewritten, s, rwErr := bridge.PrepareLoadAttempt(ctx, &origLaunch); rwErr == nil && rewritten != nil {
			movie = rewritten.MovieURL
			flashVars = rewritten.FlashVars
			base = rewritten.BaseURL
			sum = s
			if prefetchEnabled {
				go bridge.TriggerPrefetch(context.Background(), payload.SessionID, s)
			}
		}
		return movie, flashVars, base, sum
	}
	targetMovie, targetFlashVars, targetBase, attemptSum := prepareBridgeLaunch()
	if attemptSum.MovieProxied && attemptSum.MoviePrefix != "" {
		if seeded, dst := protocol.SeedProxiedRoadSOL(protocol.DefaultFlashSharedObjectsRoot(), movieHost, attemptSum.MoviePrefix); seeded {
			log.Printf("[worker] seeded road.sol for proxied loader host=%s prefix=%s dst=%s", movieHost, attemptSum.MoviePrefix, filepath.Base(dst))
		}
		sendReport(WorkerReport{Stage: "loading", MovieHost: movieHost, MovieProxyPrefix: attemptSum.MoviePrefix})
	}
	if cacheEnabled {
		log.Printf("[worker] load_attempt mode=%s gen=%d proxied=%v sol_ok=%v turbo=%v prefix=%q fetch=%dms patch=%dms fallback=%q",
			accelMode, attemptSum.Gen, attemptSum.MovieProxied, attemptSum.SOLPatchVerified, attemptSum.TurboCapable,
			attemptSum.MoviePrefix, attemptSum.PreFlightFetchMs, attemptSum.PreFlightPatchMs, attemptSum.FallbackReason)
	}

	// Stream profile, TCP state, and passive room/channel awareness back to main shell
	var latestNick atomic.Value
	var latestGrade atomic.Int32
	var latestFP atomic.Int64
	var tcpKeyReady atomic.Bool
	var movieSettled atomic.Bool
	var tcpConnectedAtNano atomic.Int64
	roomTracker := protocol.NewRoomTracker()
	labyrinthTracker := protocol.NewLabyrinthTracker()
	chatTracker := protocol.NewChatTracker()
	mailTracker := protocol.NewMailTracker()
	pvpBridge := startWorkerPVPBridge(sendReport)
	defer pvpBridge.Close()
	pmBridge := startWorkerPlaymodBridge(payload.SessionID, authToken, sendReport)
	defer pmBridge.Close()
	extObs := startWorkerExtObserver(payload.EnableExtObserver, bridge, authToken, sendReport)
	defer extObs.Close()
	lastExtObserverActive := fc.ExtObserverActive()
	extObs.SetActive(lastExtObserverActive)
	lastPlaymodActive := fc.PlaymodActive()
	pmBridge.SetActive(lastPlaymodActive)
	turnFallback := newFlashCallTurnFallback()
	bgPolicy := newBgSyncPolicy(time.Now())
	bgPolicy.skipLoadingGuard = !policy.StartupSync
	loadBoostEnabled := policy.LoadBoost && strings.TrimSpace(os.Getenv("DDTHUB_DISABLE_LOAD_BOOST")) != "1"
	loadBoost := newLoadBoostPolicy(loadBoostEnabled)
	var hostPtr atomic.Pointer[flashhost.Host]
	var speedMu sync.Mutex
	timing := newSpeedTiming(policy.TuneWorker)
	defer func() {
		speedMu.Lock()
		timing.close()
		speedMu.Unlock()
	}()
	lastAppliedSpeedCenti := flashhost.SpeedToCenti(flashhost.SpeedFromCenti(fc.SpeedCenti()))
	applyEffectiveSpeed := func(now time.Time, userSpeedCenti uint32) bool {
		// The event subscriber can finish login while the periodic sync is
		// running. Serialize selection and publication of the effective speed.
		speedMu.Lock()
		defer speedMu.Unlock()
		if timing.closed {
			return false
		}
		userSpeed := flashhost.SpeedFromCenti(userSpeedCenti)
		effSpeed, boostActive := loadBoost.EffectiveSpeed(now, userSpeed)
		// The same effective rate can come from login boost or from the
		// user's preset. Switch presentation even if the clock is unchanged.
		timing.apply(userSpeed, boostActive)
		effCenti := flashhost.SpeedToCenti(effSpeed)
		if effCenti != lastAppliedSpeedCenti {
			lastAppliedSpeedCenti = effCenti
			if h := hostPtr.Load(); h != nil {
				h.SetSpeedMultiplier(effSpeed)
			} else {
				flashhost.SetSpeedMultiplier(effSpeed)
			}
		}
		return boostActive
	}
	syncCh := make(chan struct{}, 1)
	nudgeSync := func() {
		select {
		case syncCh <- struct{}{}:
		default:
		}
	}

	evCh, unsub := bridge.Subscribe()
	defer unsub()
	go func() {
		for ev := range evCh {
			now := time.Now()
			extObs.Observe(ev)
			pvpBridge.Observe(ev)
			pmBridge.ObserveProtocol(ev)
			roomSt, roomChanged := roomTracker.HandleEvent(ev)
			labSt, labChanged := labyrinthTracker.HandleEvent(ev)
			chatMsg, hasChat := chatTracker.HandleEvent(ev, roomSt.InRoom)
			mailSt, mailChanged := mailTracker.HandleEvent(ev)
			var labPtr *protocol.LabyrinthState
			if labChanged {
				cpLab := labSt
				labPtr = &cpLab
			}
			var chatPtr *protocol.ChatMessage
			if hasChat {
				cpChat := chatMsg
				chatPtr = &cpChat
			}
			var mailPtr *protocol.MailSummaryState
			if mailChanged {
				cpMail := mailSt
				mailPtr = &cpMail
			}
			switch ev.Type {
			case protocol.EventLoadBoostHint:
				if loadBoost.OnLoadHint(now) {
					waterfall.mark("boost_on", now)
					applyEffectiveSpeed(now, fc.SpeedCenti())
					nudgeSync()
					log.Printf("[worker] load boost active (%.1fx) trigger=%s", defaultLoadBoostMultiplier, ev.Endpoint)
				}
			case protocol.EventTCPConnected:
				waterfall.mark("tcp_conn", now)
				if wasAct, dur := loadBoost.OnLoginComplete(now); wasAct {
					applyEffectiveSpeed(now, fc.SpeedCenti())
					log.Printf("[worker] load boost restored elapsed=%dms reason=tcp_connected", dur.Milliseconds())
				}
				tcpKeyReady.Store(false)
				tcpConnectedAtNano.Store(now.UnixNano())
				turnFallback.SetTCPConnected()
				bgPolicy.UpdateRoom(now, roomSt.InRoom, roomSt.InBattle)
				nudgeSync()
			case protocol.EventTCPClosed:
				wasReady := tcpKeyReady.Swap(false)
				tcpConnectedAtNano.Store(0)
				turnFallback.SetTCPClosed()
				bgPolicy.UpdateRoom(now, roomSt.InRoom, roomSt.InBattle)
				nudgeSync()
				if wasReady || roomChanged || labChanged {
					cpRoom := roomSt
					sendReport(WorkerReport{
						Stage:           "online",
						TCPKeyReady:     false,
						TCPDisconnected: true,
						Room:            &cpRoom,
						Labyrinth:       labPtr,
						MailSummary:     mailPtr,
					})
					continue
				}
			case protocol.EventTCPPacket:
				if pkt, ok := ev.Payload.(protocol.TCPPacket); ok {
					turnFallback.ObserveTCPPacket(pkt.ChecksumOK)
				} else if pktPtr, ok2 := ev.Payload.(*protocol.TCPPacket); ok2 && pktPtr != nil {
					turnFallback.ObserveTCPPacket(pktPtr.ChecksumOK)
				}
			case protocol.EventConfigLoaded:
				waterfall.mark("config", now)
				if cfg, ok := ev.Payload.(*protocol.ServerConfig); ok && cfg != nil {
					if cfg.FillPath != "" {
						latestFillPath.Store(cfg.FillPath)
					}
					if cfg.FlashSite != "" {
						sendReport(WorkerReport{
							FlashSite: cfg.FlashSite,
							MovieHost: movieHost,
							Labyrinth: labPtr,
						})
						continue
					}
				}
			case protocol.EventPlayerProfile:
				waterfall.mark("login_ashx", now)
				waterfall.mark("profile", now)
				if wasAct, dur := loadBoost.OnLoginComplete(now); wasAct {
					applyEffectiveSpeed(now, fc.SpeedCenti())
					log.Printf("[worker] load boost restored elapsed=%dms reason=login_ashx", dur.Milliseconds())
				}
				if p, ok := ev.Payload.(*protocol.PlayerProfile); ok && p != nil {
					movieSettled.Store(true)
					bgPolicy.MarkLoadSettled(now)
					bgPolicy.UpdateRoom(now, roomSt.InRoom, roomSt.InBattle)
					nudgeSync()
					latestNick.Store(p.NickName)
					latestGrade.Store(int32(p.Grade))
					latestFP.Store(p.FightPower)
					cpRoom := roomSt
					rep := WorkerReport{
						Stage:          "online",
						RoleID:         p.ID,
						RoleNick:       p.NickName,
						RoleGrade:      p.Grade,
						RoleFightPower: p.FightPower,
						Profile:        p.Summary(),
						MailSummary:    mailPtr,
						TCPKeyReady:    tcpKeyReady.Load(),
						Room:           &cpRoom,
						Labyrinth:      labPtr,
					}
					fillReportTurnFields(&rep, cpRoom)
					sendReport(rep)
					continue
				}
			case protocol.EventTCPKeyRecovered:
				waterfall.mark("tcp_key", now)
				if wasAct, dur := loadBoost.OnLoginComplete(now); wasAct {
					applyEffectiveSpeed(now, fc.SpeedCenti())
					log.Printf("[worker] load boost restored elapsed=%dms reason=tcp_key", dur.Milliseconds())
				}
				tcpKeyReady.Store(true)
				movieSettled.Store(true)
				bgPolicy.MarkLoadSettled(now)
				bgPolicy.UpdateRoom(now, roomSt.InRoom, roomSt.InBattle)
				nudgeSync()
				turnFallback.SetTCPKeyRecovered()
				nick, _ := latestNick.Load().(string)
				cpRoom := roomSt
				rep := WorkerReport{
					Stage:          "online",
					RoleNick:       nick,
					RoleGrade:      int(latestGrade.Load()),
					RoleFightPower: latestFP.Load(),
					TCPKeyReady:    true,
					Room:           &cpRoom,
					Labyrinth:      labPtr,
					MailSummary:    mailPtr,
				}
				fillReportTurnFields(&rep, cpRoom)
				sendReport(rep)
				continue
			}
			if roomChanged || labChanged || chatPtr != nil || mailPtr != nil {
				rep := WorkerReport{
					Stage:       "online",
					TCPKeyReady: tcpKeyReady.Load(),
					Labyrinth:   labPtr,
					Chat:        chatPtr,
					MailSummary: mailPtr,
				}
				if roomChanged {
					bgPolicy.UpdateRoom(now, roomSt.InRoom, roomSt.InBattle)
					nudgeSync()
					cpRoom := roomSt
					rep.Room = &cpRoom
					fillReportTurnFields(&rep, cpRoom)
				}
				sendReport(rep)
			}
		}
	}()

	// Step 4: Start pure DirectNative Reg-Free Flash 19 ActiveX host (zero capture, 0ms OS keyboard/mouse focus)
	ownerHWND, _, _, _, _, _ := fc.StageLayout()
	if ownerHWND == 0 {
		ownerHWND = uintptr(payload.OwnerHWND)
	}
	fontEnhance := payload.FontEnhance
	initQuality := flashhost.NormalizeFlashQuality(payload.FlashQuality)
	initSpeed := flashhost.SpeedFromCenti(fc.SpeedCenti())
	if payload.InitialSpeed > 0 && initSpeed == 1.0 {
		initSpeed = flashhost.NormalizeSpeedMultiplier(payload.InitialSpeed)
	}
	if initSpeed > 1 {
		speedMu.Lock()
		timing.apply(initSpeed, false)
		speedMu.Unlock()
	}
	initialBgSync := policy.StartupSync || fc.BackgroundCapture() || fc.BackgroundSyncMode() == BackgroundSyncAlways
	initPerfTelemetry := fc.PerfTelemetry()
	bridge.SetPerfTraceEnabled(initPerfTelemetry)

	diaglog.SetBreadcrumb("worker:flash_start")
	log.Printf("[worker] starting flashhost ocx=%s", filepath.Base(payload.OCXPath))
	bgPolicy.ResetLoading(time.Now())
	host, err := flashhost.Start(flashhost.Config{
		OCXPath:              payload.OCXPath,
		Title:                "DDT Hub Worker - " + payload.Username,
		Movie:                targetMovie,
		FlashVars:            targetFlashVars,
		BaseURL:              targetBase,
		WMode:                "Window",
		Scale:                "ShowAll",
		Quality:              initQuality,
		FontEnhance:          &fontEnhance,
		InitialSpeed:         initSpeed,
		InitialPerfTelemetry: initPerfTelemetry,
		InitialBgSync:        initialBgSync,
		BGColor:              "000000",
		Width:                FrameWidth,
		Height:               FrameHeight,
		DesignWidth:          FrameWidth,
		DesignHeight:         FrameHeight,
		StageRefLocked:       attemptSum.StageRefLocked,
		BorderlessPopup:      true,
		StartHidden:          true,
		OwnerHWND:            ownerHWND,
		InitialMuted:         payload.InitialMuted,
		RegFreeStrict:        false,
		OnEvent: func(h *flashhost.Host, ev flashhost.Event) {
			switch ev.Type {
			case flashhost.EventNavigateURL:
				go sendNavigate(ev.Arg1, ev.Arg2, "navigate_to_url", false)
			case flashhost.EventFlashCall:
				if strings.Contains(ev.Arg1, `name="isSafeFlash"`) {
					_ = h.SetReturnValue(`<true/>`)
				} else {
					_ = h.SetReturnValue(`<undefined/>`)
				}
				fillPath, _ := latestFillPath.Load().(string)
				if navTarget, isRec := parseFlashCallNavigateURL(ev.Arg1, fillPath); navTarget != "" {
					go sendNavigate(navTarget, "_blank", "flash_call", isRec)
				}
				now := time.Now()
				if emit, att, cd, dl := turnFallback.HandleFlashCall(ev.Arg1, now); emit {
					if att == "my_turn" {
						bgPolicy.NoteBattleActivity(now)
						nudgeSync()
					}
					go sendReport(WorkerReport{
						Stage:             "online",
						TCPKeyReady:       tcpKeyReady.Load(),
						Attention:         att,
						AttentionExplicit: true,
						TurnCountdown:     cd,
						TurnDeadlineMs:    dl,
					})
				}
			}
		},
	})
	if err != nil {
		log.Printf("[worker] flash_host_failed: %v", err)
		sendReport(WorkerReport{Stage: "error", ErrorCode: "flash_host_failed", Error: fmt.Sprintf("启动 Flash 容器失败: %v", err)})
		return 1
	}
	defer host.Close()
	hostPtr.Store(host)
	speedMu.Lock()
	lastAppliedSpeedCenti = flashhost.SpeedToCenti(initSpeed)
	speedMu.Unlock()
	applyEffectiveSpeed(time.Now(), fc.SpeedCenti())
	diaglog.SetBreadcrumb("worker:running")
	waterfall.mark("flash", time.Now())
	log.Printf("[worker] flashhost started ok")

	pmBridge.AttachHost(host)

	childHWND := host.FlashChildHWND()
	fc.SetWorkerHandles(uint32(os.Getpid()), host.HWND(), childHWND)

	perfCol := newWorkerPerfCollector(payload.SessionID, payload.AccountID, reportURL, authToken, httpClient, host, bridge, reportMetrics, waterfall)
	perfCol.SetEnabled(initPerfTelemetry)
	defer perfCol.Close()

	// Step 5: Event-driven layout, audio, reload, background sync, 1ms timer pacing & live Quality2 loop
	var syncMu sync.Mutex
	lastMuted := payload.InitialMuted
	muteChanges := make(muteUpdates, 1)
	defer close(muteChanges)
	go muteChanges.run(lastMuted, host.SetMuted)
	lastReload := fc.ReloadSeq()
	lastQuality := FlashQualityCode(initQuality)
	lastFocusSeq := uint32(0)
	var lastHK flashhost.HotkeyBindings
	lastSpeedCenti := flashhost.SpeedToCenti(initSpeed)
	lastPerfTelemetry := initPerfTelemetry
	lastPerfResetSeq := fc.PerfResetSeq()
	const (
		presentHidden int = iota
		presentForeground
		presentParkedBehind
		presentParkedOffscreen
	)
	presentModeName := func(m int) string {
		switch m {
		case presentForeground:
			return "fg"
		case presentParkedBehind:
			return "park_behind"
		case presentParkedOffscreen:
			return "park_off"
		default:
			return "hidden"
		}
	}
	lastSettled := false
	var incidents incidentCollector
	lastBgSync := initialBgSync
	presentMode := presentHidden
	var lastSX, lastSY, lastSW, lastSH int32
	var lastMainHWND uintptr
	lastSharpenSeq := fc.InteractiveSharpenSeq()
	lastProxyActive := false

	applyForegroundLayout := func(mainHWND uintptr, sx, sy, sw, sh int32, focusSeq uint32) (ran bool, elapsedNs int64) {
		proxyActive := fc.InteractiveProxy() && !fc.BackgroundCapture() && presentMode == presentForeground
		if proxyActive {
			curSharpen := fc.InteractiveSharpenSeq()
			wantSharpen := curSharpen != lastSharpenSeq
			if !lastProxyActive || wantSharpen || sx != lastSX || sy != lastSY || mainHWND != lastMainHWND {
				t0 := time.Now()
				cloaked := host.ApplyInteractiveProxyRect(mainHWND, int(sx), int(sy), int(sw), int(sh), wantSharpen, fc.BeginWorkerResize, fc.EndWorkerResize)
				fc.SetInteractiveCloaked(cloaked)
				if cloaked {
					lastProxyActive = true
					lastSharpenSeq = curSharpen
					lastMainHWND = mainHWND
					lastSX, lastSY = sx, sy
					if wantSharpen {
						lastSW, lastSH = sw, sh
					}
					return true, time.Since(t0).Nanoseconds()
				}
			} else {
				return false, 0
			}
		}

		wasProxy := lastProxyActive
		lastProxyActive = false
		lastSharpenSeq = fc.InteractiveSharpenSeq()
		wantFocus := focusSeq != lastFocusSeq
		geomChanged := sx != lastSX || sy != lastSY || sw != lastSW || sh != lastSH || mainHWND != lastMainHWND
		needRepair := wasProxy || (presentMode == presentForeground && !geomChanged && !wantFocus && host.NeedsDirectNativeRepair(mainHWND))
		if presentMode != presentForeground || geomChanged || wantFocus || needRepair {
			t0 := time.Now()
			host.ApplyDirectNativeRectWithHooks(mainHWND, int(sx), int(sy), int(sw), int(sh), wantFocus, fc.BeginWorkerResize, fc.EndWorkerResize)
			fc.SetInteractiveCloaked(false)
			presentMode = presentForeground
			lastSX, lastSY, lastSW, lastSH = sx, sy, sw, sh
			lastMainHWND = mainHWND
			lastFocusSeq = focusSeq
			return true, time.Since(t0).Nanoseconds()
		}
		return false, 0
	}

	onSyncLayoutOnUI := func() {
		if fc.ShutdownRequested() {
			nudgeSync()
			return
		}
		if !syncMu.TryLock() {
			nudgeSync()
			return
		}
		// Zero-hop fast path for steady-state foreground move/resize directly on the Flash STA UI thread:
		// eliminates UI -> syncCh goroutine -> SendMessageW(wmDDTRunUI) ping-pong during interactive drag.
		if presentMode == presentForeground &&
			fc.ReloadSeq() == lastReload &&
			fc.IsMuted() == lastMuted &&
			fc.FlashQuality() == lastQuality &&
			fc.SpeedCenti() == lastSpeedCenti &&
			fc.HotkeyBindings() == lastHK &&
			fc.PerfTelemetry() == lastPerfTelemetry &&
			fc.PerfResetSeq() == lastPerfResetSeq &&
			fc.ExtObserverActive() == lastExtObserverActive &&
			fc.PlaymodActive() == lastPlaymodActive &&
			movieSettled.Load() == lastSettled {
			mainHWND, hostVisible, sx, sy, sw, sh := fc.StageLayout()
			if mainHWND == 0 {
				mainHWND = ownerHWND
			}
			if fc.IsActive() && hostVisible && sw > 0 && sh > 0 {
				if ran, dtNs := applyForegroundLayout(mainHWND, sx, sy, sw, sh, fc.FocusSeq()); ran {
					perfCol.UpdateState(true, "fg", false, FlashQualityName(lastQuality), dtNs)
				}
				syncMu.Unlock()
				return
			}
		}
		syncMu.Unlock()
		nudgeSync()
	}
	host.SetSyncLayoutHandler(onSyncLayoutOnUI)

	syncState := func() {
		syncMu.Lock()
		defer syncMu.Unlock()
		syncStart := time.Now()
		now := syncStart
		lastFg := false
		boosting := false
		defer func() {
			incidents.setActive(now, fc.IncidentCapture(), !boosting && lastFg && lastSettled && presentMode == presentForeground, fc.SpeedCenti(), lastQuality)
		}()
		defer func() {
			perfCol.UpdateState(lastFg, presentModeName(presentMode), false, FlashQualityName(lastQuality), time.Since(syncStart).Nanoseconds())
		}()
		if childHWND == 0 {
			if curChild := host.FlashChildHWND(); curChild != 0 {
				childHWND = curChild
				fc.SetWorkerHandles(uint32(os.Getpid()), host.HWND(), childHWND)
			}
		}
		if hk := fc.HotkeyBindings(); hk != lastHK {
			host.SetHotkeyBindings(hk)
			lastHK = hk
		}
		wantSpeedCenti := fc.SpeedCenti()
		if wantSpeedCenti != lastSpeedCenti {
			if loadBoost.OnUserSpeedChanged() {
				log.Printf("[worker] load boost yielded to user speed=%.2gx", flashhost.SpeedFromCenti(wantSpeedCenti))
			}
			lastSpeedCenti = wantSpeedCenti
		}
		boosting = applyEffectiveSpeed(now, wantSpeedCenti)
		wantPerfTelemetry := fc.PerfTelemetry()
		if wantPerfTelemetry != lastPerfTelemetry {
			flashhost.SetPerfTelemetryEnabled(wantPerfTelemetry)
			perfCol.SetEnabled(wantPerfTelemetry)
			lastPerfTelemetry = wantPerfTelemetry
		}
		if curReset := fc.PerfResetSeq(); curReset != lastPerfResetSeq {
			perfCol.Reset()
			lastPerfResetSeq = curReset
		}
		if wantExtActive := fc.ExtObserverActive(); wantExtActive != lastExtObserverActive {
			extObs.SetActive(wantExtActive)
			lastExtObserverActive = wantExtActive
		}
		if wantPlaymodActive := fc.PlaymodActive(); wantPlaymodActive != lastPlaymodActive {
			pmBridge.SetActive(wantPlaymodActive)
			lastPlaymodActive = wantPlaymodActive
		}

		// Never delay presentation while the audio driver is busy.
		wantMuted := fc.IsMuted()
		if wantMuted != lastMuted {
			muteChanges.replace(wantMuted)
			lastMuted = wantMuted
		}

		// Handle explicit reload request
		if rSeq := fc.ReloadSeq(); rSeq != lastReload {
			lastReload = rSeq
			childHWND = 0
			tcpKeyReady.Store(false)
			tcpConnectedAtNano.Store(0)
			movieSettled.Store(false)
			latestNick.Store("")
			latestGrade.Store(0)
			latestFP.Store(0)
			mailTracker.Reset()
			labyrinthTracker.Reset()
			lastSettled = false
			lastSX, lastSY, lastSW, lastSH = 0, 0, 0, 0
			var rSum protocol.LoadAttemptSummary
			targetMovie, targetFlashVars, targetBase, rSum = prepareBridgeLaunch()
			if rSum.MovieProxied && rSum.MoviePrefix != "" {
				_, _ = protocol.SeedProxiedRoadSOL(protocol.DefaultFlashSharedObjectsRoot(), movieHost, rSum.MoviePrefix)
				sendReport(WorkerReport{MovieHost: movieHost, MovieProxyPrefix: rSum.MoviePrefix})
			}
			if cacheEnabled {
				log.Printf("[worker] reload_attempt mode=%s gen=%d proxied=%v sol_ok=%v turbo=%v prefix=%q fallback=%q",
					accelMode, rSum.Gen, rSum.MovieProxied, rSum.SOLPatchVerified, rSum.TurboCapable, rSum.MoviePrefix, rSum.FallbackReason)
			}
			loadBoost.Reset()
			applyEffectiveSpeed(now, wantSpeedCenti)
			bgPolicy.ResetLoading(now)
			host.SetStageRefLocked(rSum.StageRefLocked)
			_ = host.LoadMovie(targetMovie, targetFlashVars, targetBase)
		}
		if !movieSettled.Load() {
			if ts := tcpConnectedAtNano.Load(); ts != 0 && now.Sub(time.Unix(0, ts)) >= 15*time.Second {
				movieSettled.Store(true)
				bgPolicy.MarkLoadSettled(now)
			}
		}
		wantSettled := movieSettled.Load()
		if wantSettled != lastSettled {
			host.SetMovieSettled(wantSettled)
			lastSettled = wantSettled
		}

		mainHWND, hostVisible, sx, sy, sw, sh := fc.StageLayout()
		if mainHWND == 0 {
			mainHWND = ownerHWND
		}
		active := fc.IsActive()
		focusSeq := fc.FocusSeq()
		foreground := active && hostVisible
		lastFg = foreground
		bgCapture := fc.BackgroundCapture()

		// Toggle in-process Flash 19 invisible-window anti-throttle BEFORE HideOwned() / ParkCapturableBackground()
		// so transitioning from foreground -> background under active sync or capture has zero dropped/throttled frames.
		wantBgSync := !foreground && (bgCapture || bgPolicy.shouldSyncWorker(now, fc.BackgroundSyncMode(), wantSpeedCenti, fc.SpeedBattleSync()))
		if wantBgSync != lastBgSync {
			host.SetBackgroundSyncActive(wantBgSync)
			lastBgSync = wantBgSync
		}

		// Sync user-configured Flash Quality2 directly without flapping to Low in hidden background
		// (hidden sessions already use zero-paint suppression -> 0 WM_PAINT/BitBlt) and without
		// silently overriding explicit user quality choices on speedup changes.
		wantQuality := fc.FlashQuality()
		if wantQuality != lastQuality {
			if err := host.SetQuality2(FlashQualityName(wantQuality)); err == nil {
				lastQuality = wantQuality
			}
		}

		if !foreground {
			lastProxyActive = false
			fc.SetInteractiveCloaked(false)
			// Hold the outgoing foreground window visibly in place underneath the incoming active
			// worker during seamless tab handoffs so the main-window backdrop never flashes through.
			// Minimizing main shell (!hostVisible) always bypasses hold and hides immediately.
			if presentMode == presentForeground && hostVisible && fc.HoldVisible() {
				return
			}
			if bgCapture {
				dockBehind := hostVisible && mainHWND != 0 && sw > 0 && sh > 0
				wantMode := presentParkedOffscreen
				if dockBehind {
					wantMode = presentParkedBehind
				}
				parkW, parkH := sw, sh
				if parkW <= 0 || parkH <= 0 {
					parkW, parkH = lastSW, lastSH
				}
				if parkW <= 0 || parkH <= 0 {
					parkW, parkH = FrameWidth, FrameHeight
				}
				needPark := presentMode != wantMode || mainHWND != lastMainHWND ||
					(dockBehind && (sx != lastSX || sy != lastSY || parkW != lastSW || parkH != lastSH)) ||
					(!dockBehind && (parkW != lastSW || parkH != lastSH)) ||
					host.NeedsParkedBackgroundRepair(mainHWND, dockBehind, int(sx), int(sy), int(parkW), int(parkH))
				if needPark {
					host.ParkCapturableBackground(mainHWND, dockBehind, int(sx), int(sy), int(parkW), int(parkH))
					presentMode = wantMode
					lastMainHWND = mainHWND
					if dockBehind {
						lastSX, lastSY = sx, sy
					}
					lastSW, lastSH = parkW, parkH
				}
				return
			}
			// Hide cleanly and keep the settled stage dimensions intact (zero-paint suppression
			// already drops hidden WM_PAINT/BitBlt to 0/s without triggering 1000x600 <-> stage
			// DIB reallocations and double ShowAll bounces on every multi-account tab switch).
			if presentMode != presentHidden {
				host.HideOwned()
				presentMode = presentHidden
			}
			return
		}

		if sw > 0 && sh > 0 {
			applyForegroundLayout(mainHWND, sx, sy, sw, sh, focusSeq)
		}
	}

	// Present DirectNative Flash window cleanly above mainHWND BEFORE clearing the shell's loading placeholder.
	syncState()
	sendReport(WorkerReport{
		Stage:               "online",
		ProWorkerReport:     extObs.OnlineReport(),
		PlaymodWorkerReport: pmBridge.OnlineReport(),
	})

	// WmHostSyncLayout wakes syncCh in 0ms on all layout/tab/speed/quality transitions;
	// keep a gentle 500ms fallback ticker for background memory maintenance and Z-order self-repair.
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-syncCh:
			if fc.ShutdownRequested() {
				go sendReport(WorkerReport{Stage: "closed"})
				return 0
			}
			syncState()

		case <-ticker.C:
			if fc.ShutdownRequested() {
				go sendReport(WorkerReport{Stage: "closed"})
				return 0
			}
			syncState()
			now := time.Now()
			enabled := fc.IncidentCapture()
			if report := incidents.sample(now, enabled, fc.IncidentMarkSeq()); report != nil {
				go sendReport(WorkerReport{PerfIncident: report})
			}
			if enabled {
				if sec := fc.takeSlowAsset(); sec != 0 {
					incidents.slowAsset(now, time.Unix(int64(sec), 0))
				}
				if report := incidents.window(now); report != nil {
					go sendReport(WorkerReport{PerfIncident: report})
				}
			}
		}
	}
}
