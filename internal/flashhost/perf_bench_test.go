//go:build windows

package flashhost

import (
	"syscall"
	"testing"
	"unsafe"
)

func BenchmarkFontHookRemapAnsi(b *testing.B) {
	faces := [][]byte{
		append([]byte("SimSun"), 0),
		append([]byte{0xCB, 0xCE, 0xCC, 0xE5}, 0), // GBK "宋体"
		append([]byte("Microsoft YaHei UI"), 0),
		append([]byte("Tahoma"), 0),
	}
	b.ReportAllocs()
	b.ResetTimer()
	var hits int
	for i := 0; i < b.N; i++ {
		if shouldRemapAnsiFace(faces[i&3]) {
			hits++
		}
	}
	_ = hits
}

func BenchmarkFontHookRemapWide(b *testing.B) {
	u1, _ := syscall.UTF16FromString("SimSun")
	u2, _ := syscall.UTF16FromString("宋体")
	u3, _ := syscall.UTF16FromString("Microsoft YaHei UI")
	u4, _ := syscall.UTF16FromString("Tahoma")
	faces := [][]uint16{u1, u2, u3, u4}
	b.ReportAllocs()
	b.ResetTimer()
	var hits int
	for i := 0; i < b.N; i++ {
		if shouldRemapWideFace(faces[i&3]) {
			hits++
		}
	}
	_ = hits
}

func BenchmarkFlashChildOrigLookup(b *testing.B) {
	const testHWND uintptr = 0x12345678
	const testOrig uintptr = 0x7FF812340000
	storeFlashChildOrig(testHWND, testOrig)
	defer deleteFlashChildOrig(testHWND)

	b.ReportAllocs()
	b.ResetTimer()
	var sink uintptr
	for i := 0; i < b.N; i++ {
		if orig, ok := loadFlashChildOrig(testHWND); ok {
			sink ^= orig
		}
	}
	_ = sink
}

func BenchmarkHookedSpeedQPCZeroAlloc(b *testing.B) {
	SetSpeedMultiplier(2.0)
	defer SetSpeedMultiplier(1.0)
	var cnt int64
	lp := uintptr(unsafe.Pointer(&cnt))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		hookedSpeedQPC(lp)
	}
}
