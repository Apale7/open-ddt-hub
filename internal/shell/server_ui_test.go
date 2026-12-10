//go:build windows

package shell

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"ddt-hub/internal/account"
	"ddt-hub/web"
)

func TestEmbeddedUIServesPrecompressedGzipAndPlain(t *testing.T) {
	store, err := account.OpenStore(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	mgr, err := NewManager(store)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	uiFS, err := web.DistFS()
	if err != nil {
		t.Fatalf("DistFS: %v", err)
	}
	srv, err := StartServer(mgr, uiFS)
	if err != nil {
		t.Fatalf("StartServer: %v", err)
	}
	defer srv.Close()

	// Disable Transport auto-decompression so we can verify raw Content-Encoding: gzip and fallback.
	noAutoGzipClient := &http.Client{
		Transport: &http.Transport{DisableCompression: true},
	}

	// 1. With Accept-Encoding: gzip -> precompressed response served zero-copy.
	reqGz, _ := http.NewRequest(http.MethodGet, srv.URL()+"/", nil)
	reqGz.Header.Set("Accept-Encoding", "gzip")
	respGz, err := noAutoGzipClient.Do(reqGz)
	if err != nil {
		t.Fatalf("GET / (gzip): %v", err)
	}
	rawGz, _ := io.ReadAll(respGz.Body)
	respGz.Body.Close()
	if respGz.StatusCode != http.StatusOK {
		t.Fatalf("GET / (gzip) status=%d", respGz.StatusCode)
	}
	if respGz.Header.Get("Content-Encoding") != "gzip" {
		t.Fatalf("expected Content-Encoding=gzip, got %q", respGz.Header.Get("Content-Encoding"))
	}
	gr, err := gzip.NewReader(strings.NewReader(string(rawGz)))
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	htmlGz, _ := io.ReadAll(gr)
	gr.Close()
	if !strings.Contains(string(htmlGz), `<div id="app"></div>`) {
		t.Fatalf("unexpected decoded index.html: %q", string(htmlGz))
	}

	// 2. Without Accept-Encoding: gzip -> transparently decompressed on server.
	reqPlain, _ := http.NewRequest(http.MethodGet, srv.URL()+"/", nil)
	respPlain, err := noAutoGzipClient.Do(reqPlain)
	if err != nil {
		t.Fatalf("GET / (plain): %v", err)
	}
	rawPlain, _ := io.ReadAll(respPlain.Body)
	respPlain.Body.Close()
	if respPlain.StatusCode != http.StatusOK {
		t.Fatalf("GET / (plain) status=%d", respPlain.StatusCode)
	}
	if respPlain.Header.Get("Content-Encoding") != "" {
		t.Fatalf("expected empty Content-Encoding for plain request, got %q", respPlain.Header.Get("Content-Encoding"))
	}
	if string(rawPlain) != string(htmlGz) {
		t.Fatalf("plain and gzip-decoded index.html mismatch")
	}

	// 3. Binary asset (favicon.png) still served directly.
	respFav, err := noAutoGzipClient.Get(srv.URL() + "/favicon.png")
	if err != nil {
		t.Fatalf("GET /favicon.png: %v", err)
	}
	favBytes, _ := io.ReadAll(respFav.Body)
	respFav.Body.Close()
	if respFav.StatusCode != http.StatusOK || len(favBytes) == 0 {
		t.Fatalf("unexpected favicon response: status=%d len=%d", respFav.StatusCode, len(favBytes))
	}
}

func TestStateBroadcastLiteSSEFrameParity(t *testing.T) {
	store, err := account.OpenStore(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	mgr, err := NewManager(store)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	lite := mgr.StateLite()
	b1 := &StateBroadcast{mgr: mgr, StateRev: 1, CatalogRev: lite.CatalogRev, lite: lite}
	b2 := &StateBroadcast{mgr: mgr, StateRev: 2, CatalogRev: lite.CatalogRev, lite: lite}

	want := marshalSSEStateFrame(lite)
	got1 := b1.LiteSSEFrame()
	got2 := b2.LiteSSEFrame()
	if !bytes.Equal(got1, want) {
		t.Fatalf("cached static SSE frame 1 differs from direct marshal:\ngot : %s\nwant: %s", string(got1), string(want))
	}
	if !bytes.Equal(got2, want) {
		t.Fatalf("cached static SSE frame 2 differs from direct marshal")
	}
	// Verify JSON decodes cleanly back into AppStateLite with identical Servers/Channels.
	rawJSON := bytes.TrimSuffix(bytes.TrimPrefix(got2, []byte("event: state\ndata: ")), []byte("\n\n"))
	var decoded AppStateLite
	if err := json.Unmarshal(rawJSON, &decoded); err != nil {
		t.Fatalf("unmarshal cached SSE JSON: %v", err)
	}
	if len(decoded.Servers) != len(lite.Servers) || len(decoded.Channels) != len(lite.Channels) {
		t.Fatalf("decoded counts mismatch: servers=%d/%d channels=%d/%d",
			len(decoded.Servers), len(lite.Servers), len(decoded.Channels), len(lite.Channels))
	}
}
