package protocol

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestDeferredCacheIsIdleUntilUsed(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "game_assets")
	c := NewSharedAssetCacheWithOptions(SharedAssetCacheOptions{DiskDir: dir, DeferDiskInit: true})
	handler := c.Handler("/asset-cache", "test")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/asset-cache/unused/icon-pack", nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("dormant route status: %d", rec.Code)
	}
	c.Stats()
	c.TraceReport()
	c.FlushDiskWrites()
	if _, err := os.Stat(dir); !os.IsNotExist(err) || c.initialized.Load() {
		t.Fatal("observing or closing an unused cache touched the disk")
	}
	first := c.Token()
	if first == "" || first != c.Token() || !c.initialized.Load() {
		t.Fatal("cache did not initialize exactly once")
	}
	c.FlushDiskWrites()
	if _, err := os.Stat(dir); err != nil {
		t.Fatal(err)
	}
}

func TestBootGateExpiresOnAbandonedLogin(t *testing.T) {
	cache := NewSharedAssetCache("")
	now := time.Now()
	cache.nowFn = func() time.Time { return now }
	cache.SetSessionBootCritical("first", true)
	now = now.Add(bootCriticalTimeout / 2)
	cache.SetSessionBootCritical("second", true)
	if got := cache.BootCriticalCount(); got != 2 {
		t.Fatalf("expected both logins to be active, got %d", got)
	}
	now = now.Add(bootCriticalTimeout / 2)
	if got := cache.BootCriticalCount(); got != 1 {
		t.Fatalf("expected first abandoned login to expire, got %d", got)
	}
	cache.SetSessionBootCritical("second", false)
	if got := cache.BootCriticalCount(); got != 0 {
		t.Fatalf("gate leaked after login: %d", got)
	}
}

func newLoginBridge(t *testing.T, handleRequest http.HandlerFunc) (*ClassicBridge, *SharedAssetCache, *GameLaunchParams, LoadAttemptSummary) {
	t.Helper()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/config.xml" {
			w.Header().Set("Content-Type", "text/xml")
			fmt.Fprintf(w, `<root><config><FLASHSITE value="http://%[1]s/flash/"/><SITE value="http://%[1]s/"/><REQUEST_PATH value="http://%[1]s/req/"/><POLICY_FILES></POLICY_FILES></config></root>`, r.Host)
			return
		}
		handleRequest(w, r)
	}))
	t.Cleanup(up.Close)
	cache := NewSharedAssetCacheWithOptions(SharedAssetCacheOptions{AllowLoopbackForTest: true})
	t.Cleanup(cache.FlushDiskWrites)
	shell := httptest.NewServer(cache.Handler("/asset-cache", "test"))
	t.Cleanup(shell.Close)
	b, err := StartClassicBridge(BridgeOptions{
		SharedAssetCacheURL: shell.URL + "/asset-cache/" + cache.Token(), SharedAssetCacheToken: "test",
		LoginXMLOnly: true,
		// The narrow profile must win even against accidentally supplied experimental flags.
		EnableMovieProxy: true, EnableFlashSiteCache: true, EnableSOLDisable: true,
		UsePerHostMoviePath: true, EnableTurboAMF3: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })
	launch := &GameLaunchParams{
		MovieURL: up.URL + "/Loading.swf", FlashVars: "config=" + up.URL + "/config.xml", BaseURL: up.URL + "/",
	}
	got, sum, err := b.PrepareLoadAttempt(context.Background(), launch)
	if err != nil || got.MovieURL != launch.MovieURL || got.BaseURL != launch.BaseURL || sum.MovieProxied ||
		sum.StageRefLocked || sum.SOLPatchVerified || sum.TurboCapable || !strings.Contains(got.FlashVars, b.ConfigURL()) {
		t.Fatalf("unexpected launch: %+v err=%v", sum, err)
	}
	return b, cache, launch, sum
}

func TestLoginXMLOnlyDoesNotChangeGameplay(t *testing.T) {
	var mu sync.Mutex
	requests := map[string]int{}
	b, _, launch, attempt := newLoginBridge(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests[r.URL.Path]++
		hit := requests[r.URL.Path]
		mu.Unlock()
		w.Header().Set("Content-Type", "text/xml")
		fmt.Fprintf(w, `<Result n="%d"/>`, hit)
	})
	get := func(path string, status int) string {
		t.Helper()
		r, err := http.Get(b.ListenURL() + path)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		raw, err := io.ReadAll(r.Body)
		if err != nil || r.StatusCode != status {
			t.Fatalf("%s: status=%d err=%v", path, r.StatusCode, err)
		}
		return string(raw)
	}
	attempt.MovieProxied = true // An inconsistent caller must still be restricted to login XML.
	if !b.TriggerPrefetch(context.Background(), "session", attempt) {
		t.Fatal("login prefetch failed")
	}
	mu.Lock()
	if len(requests) != 4 {
		t.Errorf("expected only the four login tables, got %v", requests)
	}
	for _, ep := range []string{"TemplateAllList.xml", "ShopItemList.xml", "QuestList.xml", "BallList.xml"} {
		if requests["/req/"+ep] != 1 {
			t.Errorf("missing %s: %v", ep, requests)
		}
	}
	mu.Unlock()
	cfg := get("/config.xml", 200)
	if strings.Contains(cfg, "/asset-cache/") || !strings.Contains(cfg, launch.BaseURL+"flash/") || !strings.Contains(cfg, b.ListenURL()+"/req/") {
		t.Fatalf("game URL or observer route changed: %s", cfg)
	}
	get("/__ddthub_icon_pack", 404)
	for range 2 {
		if got := get("/req/TemplateAllList.xml", 200); got != `<Result n="1"/>` {
			t.Fatalf("expected shared raw XML during login: %s", got)
		}
	}
	b.tapHTTPResponse("Login.ashx", http.StatusOK, []byte(`<Result value="true"><Item ID="7" NickName="test" Grade="40" FightPower="1000"/></Result>`))
	if b.useXMLCache() || b.TriggerPrefetch(context.Background(), "session", attempt) {
		t.Fatal("cache remained enabled after login")
	}
	if got := get("/req/TemplateAllList.xml", 200); got != `<Result n="2"/>` {
		t.Fatalf("expected a fresh upstream response after login: %s", got)
	}
	_, _, err := b.PrepareLoadAttempt(context.Background(), launch)
	if err != nil || !b.useXMLCache() {
		t.Fatalf("login window not reset: %v", err)
	}
	if b.TriggerPrefetch(context.Background(), "session", attempt) {
		t.Fatal("a queued prefetch from the previous login attached to the new window")
	}
	b.emit(StreamEvent{Type: EventTCPConnected})
	if b.useXMLCache() {
		t.Fatal("TCP login did not retire login cache")
	}
}

func TestLoginPrefetchFinishesPromotedForegroundXML(t *testing.T) {
	requested, release := make(chan struct{}), make(chan struct{})
	var count atomic.Int32
	b, cache, _, attempt := newLoginBridge(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/req/TemplateAllList.xml" {
			if count.Add(1) == 1 {
				close(requested)
			}
			select {
			case <-release:
			case <-r.Context().Done():
				t.Error("login cancelled a foreground XML request")
				return
			case <-time.After(5 * time.Second):
				t.Error("timed out waiting for foreground request")
				return
			}
		}
		fmt.Fprint(w, "<Result/>")
	})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	if r, err := http.Get(b.ConfigURL()); err != nil {
		t.Fatal(err)
	} else {
		r.Body.Close()
	}
	go b.TriggerPrefetch(context.Background(), "session", attempt)
	select {
	case <-requested:
	case <-time.After(3 * time.Second):
		t.Fatal("prefetch did not start")
	}
	result := make(chan string, 1)
	go func() {
		r, err := http.Get(b.ListenURL() + "/req/TemplateAllList.xml")
		if err != nil {
			result <- err.Error()
			return
		}
		defer r.Body.Close()
		body, _ := io.ReadAll(r.Body)
		result <- string(body)
	}()
	for deadline := time.Now().Add(3 * time.Second); ; {
		cache.sfMu.Lock()
		promoted := false
		for _, flight := range cache.sfCalls {
			promoted = promoted || (flight.bgInitiated && flight.fgWaiters.Load() > 0)
		}
		cache.sfMu.Unlock()
		if promoted {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("foreground XML load did not join the prefetch")
		}
		time.Sleep(time.Millisecond)
	}
	b.emit(StreamEvent{Type: EventTCPConnected})
	cache.WaitBackgroundTasks()
	unblock()
	select {
	case body := <-result:
		if body != "<Result/>" || count.Load() != 1 {
			t.Fatalf("foreground request was lost or fetched twice: %q, hits=%d", body, count.Load())
		}
	case <-time.After(3 * time.Second):
		t.Fatal("foreground request was not released")
	}
}

func TestLoginPrefetchStopsWithWorker(t *testing.T) {
	for _, end := range []string{"login", "reload", "close"} {
		t.Run(end, func(t *testing.T) {
			started, stopped := make(chan struct{}), make(chan struct{})
			b, cache, launch, attempt := newLoginBridge(t, func(w http.ResponseWriter, r *http.Request) {
				if strings.EqualFold(r.URL.Path, "/req/TemplateAllList.xml") {
					close(started)
					select {
					case <-r.Context().Done():
						close(stopped)
					case <-time.After(5 * time.Second):
						t.Error("abandoned prefetch continued after login")
					}
					return
				}
				fmt.Fprint(w, "<Result/>")
			})
			done := make(chan struct{})
			go func() {
				b.TriggerPrefetch(context.Background(), "session", attempt)
				close(done)
			}()
			select {
			case <-started:
			case <-time.After(3 * time.Second):
				t.Fatal("prefetch did not start")
			}
			switch end {
			case "login":
				b.emit(StreamEvent{Type: EventTCPKeyRecovered})
			case "reload":
				if _, _, err := b.PrepareLoadAttempt(context.Background(), launch); err != nil {
					t.Fatal(err)
				}
			case "close":
				if err := b.Close(); err != nil {
					t.Fatal(err)
				}
			}
			for _, event := range []chan struct{}{stopped, done} {
				select {
				case <-event:
				case <-time.After(3 * time.Second):
					t.Fatal("prefetch cancellation did not reach both sides of the bridge")
				}
			}
			cache.WaitBackgroundTasks()
			if b.useXMLCache() != (end == "reload") {
				t.Fatalf("wrong next login state on %s", end)
			}
		})
	}
}
