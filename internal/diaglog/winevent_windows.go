//go:build windows

package diaglog

import (
	"encoding/xml"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
)

const (
	evtQueryChannelPath      = 0x1
	evtQueryReverseDirection = 0x200
	evtRenderEventXml        = 1
	errInsufficientBuffer    = syscall.Errno(122)
	maxEventXMLBytes         = 64 * 1024
)

var (
	modWevtapi    = syscall.NewLazyDLL("wevtapi.dll")
	procEvtQuery  = modWevtapi.NewProc("EvtQuery")
	procEvtNext   = modWevtapi.NewProc("EvtNext")
	procEvtRender = modWevtapi.NewProc("EvtRender")
	procEvtClose  = modWevtapi.NewProc("EvtClose")
)

type winEventXML struct {
	System struct {
		Provider struct {
			Name string `xml:"Name,attr"`
		} `xml:"Provider"`
		EventID     string `xml:"EventID"`
		TimeCreated struct {
			SystemTime string `xml:"SystemTime,attr"`
		} `xml:"TimeCreated"`
	} `xml:"System"`
	EventData struct {
		Data []struct {
			Name  string `xml:"Name,attr"`
			Value string `xml:",chardata"`
		} `xml:"Data"`
	} `xml:"EventData"`
}

// QueryRecentWindowsCrashEvents inspects the local Windows Application Event Log via wevtapi.dll
// (zero subprocesses, no admin required) and returns up to maxMatches privacy-sanitized summaries
// of recent Event ID 1000/1001 crash records related to DDTHub, Flash OCX, or WebView2.
func QueryRecentWindowsCrashEvents(maxMatches int) []string {
	if maxMatches <= 0 {
		maxMatches = 8
	}
	if procEvtQuery.Find() != nil || procEvtNext.Find() != nil || procEvtRender.Find() != nil || procEvtClose.Find() != nil {
		return nil
	}

	channelPtr, err := syscall.UTF16PtrFromString("Application")
	if err != nil {
		return nil
	}
	queryPtr, err := syscall.UTF16PtrFromString("*[System[(EventID=1000 or EventID=1001)]]")
	if err != nil {
		return nil
	}
	hResults, _, _ := procEvtQuery.Call(
		0,
		uintptr(unsafe.Pointer(channelPtr)),
		uintptr(unsafe.Pointer(queryPtr)),
		evtQueryChannelPath|evtQueryReverseDirection,
	)
	if hResults == 0 {
		return nil
	}
	defer procEvtClose.Call(hResults)

	keywords := []string{"ddthub", "flash64", "flash32", "flash_", "webview2"}
	if exe, exeErr := os.Executable(); exeErr == nil && exe != "" {
		base := strings.ToLower(strings.TrimSuffix(filepath.Base(exe), filepath.Ext(exe)))
		if len(base) >= 4 {
			keywords = append(keywords, base)
		}
	}

	var out []string
	var batch [16]uintptr
	scanned := 0
	const maxScan = 80

	for scanned < maxScan && len(out) < maxMatches {
		var returned uint32
		r, _, _ := procEvtNext.Call(
			hResults,
			uintptr(len(batch)),
			uintptr(unsafe.Pointer(&batch[0])),
			2000,
			0,
			uintptr(unsafe.Pointer(&returned)),
		)
		if r == 0 || returned == 0 {
			break
		}
		for i := uint32(0); i < returned; i++ {
			hEv := batch[i]
			if hEv == 0 {
				continue
			}
			scanned++
			xmlText := renderEventXML(hEv)
			_, _, _ = procEvtClose.Call(hEv)
			if xmlText == "" || len(out) >= maxMatches {
				continue
			}
			if !matchesAnyKeyword(xmlText, keywords) {
				continue
			}
			if summary := formatWinCrashEventXML(xmlText); summary != "" {
				out = append(out, summary)
			}
		}
	}
	return out
}

func renderEventXML(hEvent uintptr) string {
	var used uint32
	var propCount uint32
	r, _, lastErr := procEvtRender.Call(
		0,
		hEvent,
		evtRenderEventXml,
		0,
		0,
		uintptr(unsafe.Pointer(&used)),
		uintptr(unsafe.Pointer(&propCount)),
	)
	if r == 0 && lastErr != errInsufficientBuffer {
		return ""
	}
	if used == 0 || used > maxEventXMLBytes {
		return ""
	}
	buf := make([]uint16, (used+1)/2+1)
	r, _, _ = procEvtRender.Call(
		0,
		hEvent,
		evtRenderEventXml,
		uintptr(len(buf)*2),
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(unsafe.Pointer(&used)),
		uintptr(unsafe.Pointer(&propCount)),
	)
	if r == 0 {
		return ""
	}
	return syscall.UTF16ToString(buf)
}

func matchesAnyKeyword(s string, keywords []string) bool {
	low := strings.ToLower(s)
	for _, kw := range keywords {
		if kw != "" && strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

func formatWinCrashEventXML(rawXML string) string {
	var ev winEventXML
	if err := xml.Unmarshal([]byte(rawXML), &ev); err != nil {
		return ""
	}
	ts := ev.System.TimeCreated.SystemTime
	if len(ts) > 19 {
		ts = strings.ReplaceAll(ts[:19], "T", " ") + "Z"
	}
	id := strings.TrimSpace(ev.System.EventID)
	prov := strings.TrimSpace(ev.System.Provider.Name)

	data := make([]string, 0, len(ev.EventData.Data))
	for _, d := range ev.EventData.Data {
		v := SanitizeLine(d.Value, 180)
		if v == "" {
			continue
		}
		if d.Name != "" {
			data = append(data, d.Name+"="+v)
		} else {
			data = append(data, v)
		}
	}

	// Event ID 1000 (Application Error) standard positional fields:
	// [0]=AppName, [1]=AppVer, [3]=ModName, [4]=ModVer, [6]=ExceptionCode, [7]=FaultOffset, [8]=PID, [10]=AppPath, [11]=ModPath
	if id == "1000" && len(ev.EventData.Data) >= 8 {
		get := func(i int) string {
			if i >= len(ev.EventData.Data) {
				return ""
			}
			return SanitizeLine(ev.EventData.Data[i].Value, 160)
		}
		code := get(6)
		if code != "" && !strings.HasPrefix(strings.ToLower(code), "0x") {
			code = "0x" + code
		}
		off := get(7)
		if off != "" && !strings.HasPrefix(strings.ToLower(off), "0x") {
			off = "0x" + off
		}
		return fmt.Sprintf("[%s] EventID=1000 (%s) app=%s(%s) mod=%s(%s) code=%s offset=%s appPath=%s modPath=%s",
			ts, prov, get(0), get(1), get(3), get(4), code, off, get(10), get(11))
	}

	if len(data) > 12 {
		data = data[:12]
	}
	return fmt.Sprintf("[%s] EventID=%s (%s) %s", ts, id, prov, strings.Join(data, " | "))
}
