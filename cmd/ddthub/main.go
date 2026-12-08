//go:build windows

package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime/debug"

	"ddt-hub/internal/account"
	"ddt-hub/internal/diaglog"
	appruntime "ddt-hub/internal/runtime"
	"ddt-hub/internal/shell"
	"ddt-hub/internal/worker"
	"ddt-hub/web"
)

func main() {
	isWorker := flag.Bool("worker", false, "Run as an isolated single-account Flash worker subprocess")
	isLiveCanvas := flag.Bool("live-canvas", false, "Run as an isolated fixed-resolution live-capture canvas subprocess")
	compatCapture := flag.Bool("compat-capture", false, "Enable BitBlt-compatible D3D11 SwapChain mode (DXGI_SWAP_EFFECT_DISCARD, BufferCount=1) for live canvas")
	parentPID := flag.Int("parent-pid", 0, "Parent shell PID watchdog (live-canvas mode)")
	shmName := flag.String("shm", "", "Shared memory mapping name (worker / live-canvas mode)")
	reportURL := flag.String("report", "", "Main shell callback URL (worker mode)")
	authToken := flag.String("token", "", "Per-run auth token (worker mode)")

	proFlags := registerProMainFlags()

	devUIURL := flag.String("dev-ui", "", "Optional Vite dev server URL (e.g. http://127.0.0.1:5173)")
	debugUI := flag.Bool("debug-ui", false, "Enable WebView2 DevTools and context menu")
	storePath := flag.String("store", "", "Optional override path for store.json")
	flag.Parse()

	compatCaptureSet := false
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "compat-capture" {
			compatCaptureSet = true
		}
	})

	if *isLiveCanvas {
		lcDataDir := appruntime.DefaultDataDir()
		diaglog.InitLiveCanvas(lcDataDir)
		diaglog.SetBreadcrumb("live_canvas:boot")
		exitCode := func() (code int) {
			defer func() {
				if r := recover(); r != nil {
					stack := string(debug.Stack())
					log.Printf("[live-canvas] FATAL PANIC at %s: %v\n%s", diaglog.CurrentBreadcrumb(), r, stack)
					diaglog.AppendCrashEntry(lcDataDir, "live-canvas", fmt.Sprintf("panic: %v", r), stack)
					code = 2
				}
			}()
			return shell.RunLiveCanvas(*shmName, *parentPID, *compatCapture)
		}()
		os.Exit(exitCode)
	}

	if *isWorker {
		workerDataDir := appruntime.DefaultDataDir()
		diaglog.InitWorker(workerDataDir)
		diaglog.SetBreadcrumb("worker:boot")
		exitCode := func() (code int) {
			defer func() {
				if r := recover(); r != nil {
					stack := string(debug.Stack())
					log.Printf("[worker] FATAL PANIC at %s: %v\n%s", diaglog.CurrentBreadcrumb(), r, stack)
					diaglog.AppendCrashEntry(workerDataDir, "worker", fmt.Sprintf("panic: %v", r), stack)
					code = 2
				}
			}()
			return worker.RunWorker(*shmName, *reportURL, *authToken)
		}()
		os.Exit(exitCode)
	}

	maybeHandleProMode(proFlags, *storePath)

	// Derive deterministic per-DataDir mutex name so separate Portable Mode folders never collide,
	// while duplicate double-clicks on the same installation cleanly bring the existing window forward.
	activeDataDir := appruntime.DefaultDataDir()
	if *storePath != "" {
		activeDataDir = filepath.Dir(*storePath)
	}
	releaseMutex, ok := shell.AcquireSingleInstance(appruntime.MutexNameForDataDir(activeDataDir))
	if !ok {
		os.Exit(0)
	}

	diaglog.InitMain(activeDataDir)
	diaglog.SetBreadcrumb("main:startup")
	defer func() {
		if r := recover(); r != nil {
			stack := string(debug.Stack())
			log.Printf("[ddthub] FATAL PANIC at %s: %v\n%s", diaglog.CurrentBreadcrumb(), r, stack)
			diaglog.AppendCrashEntry(activeDataDir, "main", fmt.Sprintf("panic: %v", r), stack)
			releaseMutex()
			os.Exit(2)
		}
	}()

	if err := shell.EnsureWebView2Runtime(); err != nil {
		log.Printf("[ddthub] EnsureWebView2Runtime failed: %v", err)
		releaseMutex()
		os.Exit(1)
	}
	shell.InstallDiagLogCapture()

	store, err := account.OpenStore(*storePath)
	if err != nil {
		releaseMutex()
		log.Fatalf("[ddthub] failed to open account store: %v", err)
	}

	mgr, err := shell.NewManager(store)
	if err != nil {
		releaseMutex()
		log.Fatalf("[ddthub] failed to initialize shell manager: %v", err)
	}
	if compatCaptureSet {
		mgr.SetLiveCaptureCompatOverride(*compatCapture)
	}
	startProServices(mgr, *storePath)
	mgr.StartChannelRefresh()
	mgr.WarmTurnAlertSound("")

	uiFS, err := web.DistFS()
	if err != nil {
		mgr.Close()
		releaseMutex()
		log.Fatalf("[ddthub] failed to load embedded web UI: %v", err)
	}

	srv, err := shell.StartServer(mgr, uiFS)
	if err != nil {
		mgr.Close()
		releaseMutex()
		log.Fatalf("[ddthub] failed to start local API server: %v", err)
	}

	targetURL := srv.URL()
	if *devUIURL != "" {
		targetURL = *devUIURL
	}
	log.Printf("[ddthub] Local UI/API server ready at %s", srv.URL())

	winErr := shell.RunAppWindow(mgr, targetURL, *debugUI)

	// Explicitly tear down HTTP server & worker processes BEFORE spawning exit-time silent update
	_ = srv.Close()
	mgr.Close()
	finishProOnExit(mgr, *storePath)
	releaseMutex()

	if winErr != nil {
		log.Fatalf("[ddthub] main window failed: %v", winErr)
	}
}
