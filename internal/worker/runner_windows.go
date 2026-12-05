//go:build windows

package worker

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"ddt-hub/internal/flashhost"
	"ddt-hub/internal/protocol"
)

// LaunchPayload is sent once from the main shell to the worker process via stdin (never via CLI args).
type LaunchPayload struct {
	SessionID         string                     `json:"session_id"`
	AccountID         string                     `json:"account_id"`
	Channel           string                     `json:"channel,omitempty"`
	Username          string                     `json:"username"`
	Password          string                     `json:"password,omitempty"`
	ServerKey         string                     `json:"server_key"`
	ServerName        string                     `json:"server_name"`
	EndpointID        string                     `json:"endpoint_id,omitempty"`
	PlayURL           string                     `json:"play_url,omitempty"`
	PreResolvedLaunch *protocol.GameLaunchParams `json:"pre_resolved_launch,omitempty"`
	CookieMap         map[string]string          `json:"cookie_map,omitempty"`
	Referer           string                     `json:"referer,omitempty"`
	OCXPath           string                     `json:"ocx_path"`
	InitialMuted       bool                       `json:"initial_muted"`
	FlashQuality       string                     `json:"flash_quality"`                  // "low" | "medium" | "high" | "best"
	BackgroundSyncMode string                     `json:"background_sync_mode,omitempty"` // "off" | "smart" | "always"
	FontEnhance        bool                       `json:"font_enhance"`                   // true = Microsoft YaHei UI + AA, false = native SimSun
	InitialSpeed      float64                    `json:"initial_speed,omitempty"`
	OwnerHWND         uint64                     `json:"owner_hwnd,omitempty"`
}

// WorkerReport is pushed to the main shell over localhost HTTP to keep UI & state synchronized.
type WorkerReport struct {
	SessionID      string              `json:"session_id"`
	AccountID      string              `json:"account_id"`
	Stage          string              `json:"stage"` // "logging_in" | "resolving" | "loading" | "online" | "error" | "closed"
	Error          string              `json:"error,omitempty"`
	ErrorCode      string              `json:"error_code,omitempty"`
	RoleNick       string              `json:"role_nick,omitempty"`
	RoleGrade      int                 `json:"role_grade,omitempty"`
	RoleFightPower int64               `json:"role_fight_power,omitempty"`
	TCPKeyReady    bool                `json:"tcp_key_ready,omitempty"`
	TCPPackets     int64               `json:"tcp_packets,omitempty"`
	FlashSite      string              `json:"flash_site,omitempty"`
	MovieHost      string              `json:"movie_host,omitempty"`
	Room           *protocol.RoomState `json:"room,omitempty"`
	// Battle turn detection fields (event-driven deadline timestamp avoids per-second IPC traffic)
	Attention         string `json:"attention,omitempty"`          // "" | "my_turn"
	AttentionExplicit bool   `json:"attention_explicit,omitempty"` // true when fallback explicitly sets or clears Attention without Room
	TurnCountdown     int    `json:"turn_countdown,omitempty"`     // initial seconds for this turn
	TurnDeadlineMs    int64  `json:"turn_deadline_ms,omitempty"`   // unix ms deadline for local UI countdown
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
	flashhost.EnablePerMonitorDPIv2()

	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	if !sc.Scan() {
		log.Printf("[worker] failed to read launch payload from stdin")
		return 2
	}
	var payload LaunchPayload
	if err := json.Unmarshal(sc.Bytes(), &payload); err != nil {
		log.Printf("[worker] invalid launch payload: %v", err)
		return 2
	}

	httpClient := &http.Client{Timeout: 4 * time.Second}
	sendReport := func(rep WorkerReport) {
		if reportURL == "" {
			return
		}
		rep.SessionID = payload.SessionID
		rep.AccountID = payload.AccountID
		raw, err := json.Marshal(rep)
		if err != nil {
			return
		}
		req, err := http.NewRequest(http.MethodPost, reportURL, bytes.NewReader(raw))
		if err != nil {
			return
		}
		req.Header.Set("Content-Type", "application/json")
		if authToken != "" {
			req.Header.Set("X-DDTHub-Token", authToken)
		}
		resp, err := httpClient.Do(req)
		if err == nil && resp != nil {
			_ = resp.Body.Close()
		}
	}

	fc, err := OpenFrameChannel(shmName)
	if err != nil {
		sendReport(WorkerReport{Stage: "error", ErrorCode: "shm_open_failed", Error: fmt.Sprintf("打开共享内存失败: %v", err)})
		return 1
	}
	defer fc.Close()

	var launch *protocol.GameLaunchParams
	var bridgeCookies map[string]string
	var bridgeReferer string

	if payload.PreResolvedLaunch != nil && strings.TrimSpace(payload.PreResolvedLaunch.MovieURL) != "" {
		// Pre-resolved browser-login channel (e.g. qqgame_classic): skip 7road direct login completely.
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
	} else {
		var ok bool
		launch, ok = resolveDirectWorkerLaunch(&payload, sendReport)
		if !ok {
			return 1
		}
	}

	movieHost := ""
	if u, uErr := url.Parse(strings.TrimSpace(launch.MovieURL)); uErr == nil && u.Hostname() != "" {
		movieHost = strings.ToLower(u.Hostname())
	}

	// Step 3: Start isolated per-account Classic HTTP + TCP transparent streaming bridge
	sendReport(WorkerReport{Stage: "loading", MovieHost: movieHost})
	bridge, err := protocol.StartClassicBridge(protocol.BridgeOptions{
		EnableTCPRelay:    true,
		BindPolicyPort843: true,
		UpstreamCookies:   bridgeCookies,
		UpstreamReferer:   bridgeReferer,
	})
	if err != nil {
		sendReport(WorkerReport{Stage: "error", ErrorCode: "bridge_start_failed", Error: fmt.Sprintf("启动本地协议桥接失败: %v", err)})
		return 1
	}
	defer bridge.Close()
	payload.CookieMap = nil

	targetMovie := launch.MovieURL
	targetFlashVars := launch.FlashVars
	targetBase := launch.BaseURL
	if rewritten, rwErr := bridge.RewriteLaunchParams(&protocol.GameLaunchParams{
		MovieURL:  targetMovie,
		FlashVars: targetFlashVars,
		BaseURL:   targetBase,
	}); rwErr == nil {
		targetMovie = rewritten.MovieURL
		targetFlashVars = rewritten.FlashVars
	}

	// Stream profile, TCP state, and passive room/channel awareness back to main shell
	var latestNick atomic.Value
	var latestGrade atomic.Int32
	var latestFP atomic.Int64
	var tcpKeyReady atomic.Bool
	var movieSettled atomic.Bool
	roomTracker := protocol.NewRoomTracker()
	turnFallback := newFlashCallTurnFallback()
	bgPolicy := newBgSyncPolicy(time.Now())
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
			roomSt, roomChanged := roomTracker.HandleEvent(ev)
			switch ev.Type {
			case protocol.EventTCPConnected:
				tcpKeyReady.Store(false)
				movieSettled.Store(true)
				turnFallback.SetTCPConnected()
				bgPolicy.UpdateRoom(now, roomSt.InRoom, roomSt.InBattle)
				nudgeSync()
			case protocol.EventTCPClosed:
				tcpKeyReady.Store(false)
				turnFallback.SetTCPClosed()
				bgPolicy.UpdateRoom(now, roomSt.InRoom, roomSt.InBattle)
				nudgeSync()
			case protocol.EventTCPPacket:
				if pkt, ok := ev.Payload.(protocol.TCPPacket); ok {
					turnFallback.ObserveTCPPacket(pkt.ChecksumOK)
				} else if pktPtr, ok2 := ev.Payload.(*protocol.TCPPacket); ok2 && pktPtr != nil {
					turnFallback.ObserveTCPPacket(pktPtr.ChecksumOK)
				}
			case protocol.EventConfigLoaded:
				if cfg, ok := ev.Payload.(*protocol.ServerConfig); ok && cfg != nil && cfg.FlashSite != "" {
					sendReport(WorkerReport{
						FlashSite: cfg.FlashSite,
						MovieHost: movieHost,
					})
					continue
				}
			case protocol.EventPlayerProfile:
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
						RoleNick:       p.NickName,
						RoleGrade:      p.Grade,
						RoleFightPower: p.FightPower,
						TCPKeyReady:    tcpKeyReady.Load(),
						Room:           &cpRoom,
					}
					fillReportTurnFields(&rep, cpRoom)
					sendReport(rep)
					continue
				}
			case protocol.EventTCPKeyRecovered:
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
				}
				fillReportTurnFields(&rep, cpRoom)
				sendReport(rep)
				continue
			}
			if roomChanged {
				bgPolicy.UpdateRoom(now, roomSt.InRoom, roomSt.InBattle)
				nudgeSync()
				cpRoom := roomSt
				rep := WorkerReport{
					Stage:       "online",
					TCPKeyReady: tcpKeyReady.Load(),
					Room:        &cpRoom,
				}
				fillReportTurnFields(&rep, cpRoom)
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

	bgPolicy.ResetLoading(time.Now())
	host, err := flashhost.Start(flashhost.Config{
		OCXPath:         payload.OCXPath,
		Title:           "DDT Hub Worker - " + payload.Username,
		Movie:           targetMovie,
		FlashVars:       targetFlashVars,
		BaseURL:         targetBase,
		WMode:           "Direct",
		Scale:           "ShowAll",
		Quality:         initQuality,
		FontEnhance:     &fontEnhance,
		InitialSpeed:    initSpeed,
		InitialBgSync:   true,
		BGColor:         "000000",
		Width:           FrameWidth,
		Height:          FrameHeight,
		DesignWidth:     FrameWidth,
		DesignHeight:    FrameHeight,
		BorderlessPopup: true,
		StartHidden:     true,
		OwnerHWND:       ownerHWND,
		InitialMuted:    payload.InitialMuted,
		RegFreeStrict:   false,
		OnEvent: func(h *flashhost.Host, ev flashhost.Event) {
			if ev.Type == flashhost.EventFlashCall {
				if strings.Contains(ev.Arg1, `name="isSafeFlash"`) {
					_ = h.SetReturnValue(`<true/>`)
				} else {
					_ = h.SetReturnValue(`<undefined/>`)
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
		sendReport(WorkerReport{Stage: "error", ErrorCode: "flash_host_failed", Error: fmt.Sprintf("启动 Flash 容器失败: %v", err)})
		return 1
	}
	defer host.Close()

	host.SetSyncLayoutHandler(nudgeSync)

	childHWND := host.FlashChildHWND()
	fc.SetWorkerHandles(uint32(os.Getpid()), host.HWND(), childHWND)

	// Step 5: Event-driven layout, audio, reload, background sync, 1ms timer pacing & live Quality2 loop
	lastMuted := payload.InitialMuted
	lastReload := fc.ReloadSeq()
	lastQuality := FlashQualityCode(initQuality)
	lastFocusSeq := uint32(0)
	var lastHK flashhost.HotkeyBindings
	lastSpeedCenti := flashhost.SpeedToCenti(initSpeed)
	lastSettled := false
	lastBgSync := true
	isVisible := false
	highResTimer := false
	powerThrottleDisabled := false
	defer func() {
		if highResTimer {
			flashhost.SetHighResTimer(false)
			highResTimer = false
		}
		if powerThrottleDisabled {
			flashhost.SetProcessPowerThrottlingDisabled(false)
			powerThrottleDisabled = false
		}
	}()
	var lastSX, lastSY, lastSW, lastSH int32
	var lastMainHWND uintptr

	syncState := func() {
		if curChild := host.FlashChildHWND(); curChild != 0 && curChild != childHWND {
			childHWND = curChild
			fc.SetWorkerHandles(uint32(os.Getpid()), host.HWND(), childHWND)
		}
		if hk := fc.HotkeyBindings(); hk != lastHK {
			host.SetHotkeyBindings(hk)
			lastHK = hk
		}
		wantSpeedCenti := fc.SpeedCenti()
		if wantSpeedCenti != lastSpeedCenti {
			host.SetSpeedMultiplier(flashhost.SpeedFromCenti(wantSpeedCenti))
			lastSpeedCenti = wantSpeedCenti
		}

		// Sync per-process WASAPI mute state
		wantMuted := fc.IsMuted()
		if wantMuted != lastMuted {
			_, _ = host.SetMuted(wantMuted)
			lastMuted = wantMuted
		}

		// Handle explicit reload request
		if rSeq := fc.ReloadSeq(); rSeq != lastReload {
			lastReload = rSeq
			movieSettled.Store(false)
			lastSettled = false
			lastSX, lastSY, lastSW, lastSH = 0, 0, 0, 0
			bgPolicy.ResetLoading(time.Now())
			_ = host.LoadMovie(targetMovie, targetFlashVars, targetBase)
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

		// Toggle in-process Flash 19 invisible-window anti-throttle BEFORE HideOwned() so transitioning
		// from foreground -> background under active sync has zero dropped/throttled frames.
		wantBgSync := !foreground && bgPolicy.ShouldSync(time.Now(), fc.BackgroundSyncMode())
		if wantBgSync != lastBgSync {
			host.SetBackgroundSyncActive(wantBgSync)
			lastBgSync = wantBgSync
		}

		// Enable 1ms Windows multimedia timer & opt out of Win10/11 EcoQoS while foreground,
		// actively background-syncing (boot loading guard / smart room-battle / always), or non-1.0x speed.
		wantPerfBoost := foreground || wantBgSync || wantSpeedCenti != flashhost.DefaultSpeedCenti
		if wantPerfBoost != highResTimer {
			if wantPerfBoost {
				if flashhost.SetHighResTimer(true) {
					highResTimer = true
				}
			} else {
				flashhost.SetHighResTimer(false)
				highResTimer = false
			}
		}
		if wantPerfBoost != powerThrottleDisabled {
			flashhost.SetProcessPowerThrottlingDisabled(wantPerfBoost)
			powerThrottleDisabled = wantPerfBoost
		}

		if !foreground {
			// Hide FIRST before lowering quality so outgoing frames never visibly drop quality on screen.
			if isVisible {
				host.HideOwned()
				isVisible = false
			}
			if lastQuality != FlashQualityLow {
				if err := host.SetQuality2(FlashQualityName(FlashQualityLow)); err == nil {
					lastQuality = FlashQualityLow
				}
			}
			// Once StageReferance has settled in the game, silently keep the hidden HWND & Direct3D surface
			// aligned to the current stage size so even the very first switch has zero 1000x600 top-left flash.
			if wantSettled && sw > 0 && sh > 0 && (sx != lastSX || sy != lastSY || sw != lastSW || sh != lastSH) {
				host.PrepareHiddenStageSize(int(sx), int(sy), int(sw), int(sh))
				lastSX, lastSY, lastSW, lastSH = sx, sy, sw, sh
			}
			return
		}

		// Upgrade Flash Quality2 BEFORE presenting foreground window.
		wantQuality := fc.FlashQuality()
		if wantQuality != lastQuality {
			if err := host.SetQuality2(FlashQualityName(wantQuality)); err == nil {
				lastQuality = wantQuality
			}
		}

		wantFocus := focusSeq != lastFocusSeq
		needRepair := isVisible && host.NeedsDirectNativeRepair(mainHWND)
		if sw > 0 && sh > 0 && (!isVisible || needRepair || sx != lastSX || sy != lastSY || sw != lastSW || sh != lastSH || mainHWND != lastMainHWND || wantFocus) {
			host.ApplyDirectNativeRect(mainHWND, int(sx), int(sy), int(sw), int(sh), wantFocus)
			isVisible = true
			lastSX, lastSY, lastSW, lastSH = sx, sy, sw, sh
			lastMainHWND = mainHWND
			lastFocusSeq = focusSeq
		}
	}

	// Present DirectNative Flash window cleanly above mainHWND BEFORE clearing the shell's loading placeholder.
	syncState()
	sendReport(WorkerReport{Stage: "online"})

	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-syncCh:
			if fc.ShutdownRequested() {
				sendReport(WorkerReport{Stage: "closed"})
				return 0
			}
			syncState()

		case <-ticker.C:
			if fc.ShutdownRequested() {
				sendReport(WorkerReport{Stage: "closed"})
				return 0
			}
			syncState()
		}
	}
}
