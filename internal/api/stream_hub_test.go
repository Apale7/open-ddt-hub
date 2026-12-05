package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ddt-hub/internal/flashhost"
	"ddt-hub/internal/protocol"
)

type fakeWindow struct {
	preset flashhost.ScalePreset
}

func (f *fakeWindow) SetPreset(p flashhost.ScalePreset) error {
	f.preset = p
	return nil
}

func (f *fakeWindow) CurrentPreset() flashhost.ScalePreset { return f.preset }
func (f *fakeWindow) GetScaleMode() (int, error)           { return flashhost.ScaleModeShowAll, nil }
func (f *fakeWindow) StageRect() (int, int, int, int) {
	w, h, ok := flashhost.PresetLogicalSize(f.preset)
	if !ok {
		return 100, 0, 1820, 1032
	}
	return 0, 0, w, h
}

func TestStreamHubSSEQueryAndWindowPresets(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.EqualFold(r.URL.Path, "/ServerList.ashx") {
			_, _ = w.Write([]byte(`<Result value="true" AreaName="7road经典4区"><Item ID="2" Name="第二频道" IP="127.0.0.1" Port="9300" Online="99"/></Result>`))
			return
		}
		http.NotFound(w, r)
	}))
	defer up.Close()

	fw := &fakeWindow{preset: flashhost.PresetMedium}
	hub, err := StartStreamHub(HubOptions{
		RequestClient: protocol.NewRequestClient(up.URL+"/", nil),
		Window:        fw,
	})
	if err != nil {
		t.Fatalf("StartStreamHub: %v", err)
	}
	defer hub.Close()

	// 1. Active read-only query via /api/query
	resp, err := http.Get(hub.URL() + "/api/query?endpoint=ServerList.ashx")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("GET /api/query failed: %v", err)
	}
	var rec protocol.XMLRecordResult
	_ = json.NewDecoder(resp.Body).Decode(&rec)
	resp.Body.Close()
	if rec.RootAttrs["AreaName"] != "7road经典4区" || len(rec.Items) != 1 {
		t.Fatalf("unexpected query JSON: %+v", rec)
	}

	// 2. Connect SSE /api/stream and verify live push of both TCP packet events and window preset change
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, hub.URL()+"/api/stream", nil)
	sseResp, err := http.DefaultClient.Do(req)
	if err != nil || sseResp.StatusCode != 200 {
		t.Fatalf("GET /api/stream failed: %v", err)
	}
	defer sseResp.Body.Close()

	lines := make(chan string, 32)
	go func() {
		sc := bufio.NewScanner(sseResp.Body)
		for sc.Scan() {
			lines <- sc.Text()
		}
	}()

	time.Sleep(60 * time.Millisecond)

	// Push a simulated TCP packet and trigger window preset switch to large
	hub.Broadcast(ShellEvent{
		Source:   "tcp",
		Type:     protocol.EventTCPPacket,
		Endpoint: "0x005B",
		Payload:  protocol.TCPPacket{Direction: "S->C", Code: 0x005B, CodeHex: "0x005B", ClientID: 42680, ChecksumOK: true},
	})
	pResp, err := http.Post(hub.URL()+"/api/window/preset", "application/json", bytes.NewBufferString(`{"preset":"large"}`))
	if err != nil || pResp.StatusCode != 200 {
		t.Fatalf("POST /api/window/preset failed: %v", err)
	}
	pResp.Body.Close()
	if fw.preset != flashhost.PresetLarge {
		t.Fatalf("expected PresetLarge, got %q", fw.preset)
	}

	var gotTCP, gotPreset bool
	deadline := time.After(2 * time.Second)
	for !(gotTCP && gotPreset) {
		select {
		case line := <-lines:
			if strings.Contains(line, `"0x005B"`) && strings.Contains(line, `"42680"`) || strings.Contains(line, `42680`) {
				gotTCP = true
			}
			if strings.Contains(line, `"preset_changed"`) && strings.Contains(line, `"width":1500`) {
				gotPreset = true
			}
		case <-deadline:
			t.Fatalf("timed out waiting for SSE events (gotTCP=%v gotPreset=%v)", gotTCP, gotPreset)
		}
	}
}
