package runtime

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDetectPortableRootAndMutexName(t *testing.T) {
	tmp := t.TempDir()
	if _, ok := DetectPortableRoot(tmp); ok {
		t.Fatalf("expected non-portable when marker and dir absent")
	}

	marker := filepath.Join(tmp, ".portable")
	if err := os.WriteFile(marker, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	pDir, ok := DetectPortableRoot(tmp)
	if !ok || pDir != filepath.Join(tmp, PortableDirName) {
		t.Fatalf("unexpected portable detection with .portable: ok=%v pDir=%q", ok, pDir)
	}
	_ = os.Remove(marker)

	if err := os.MkdirAll(filepath.Join(tmp, PortableDirName), 0o755); err != nil {
		t.Fatal(err)
	}
	pDir2, ok2 := DetectPortableRoot(tmp)
	if !ok2 || pDir2 != filepath.Join(tmp, PortableDirName) {
		t.Fatalf("unexpected portable detection with ddthub-data dir: ok=%v pDir=%q", ok2, pDir2)
	}

	m1 := MutexNameForDataDir(`C:\Users\Test\AppData\Roaming\ddt-hub`)
	m2 := MutexNameForDataDir(`c:\users\test\appdata\roaming\ddt-hub\`)
	m3 := MutexNameForDataDir(`D:\Games\DDTHub\ddthub-data`)
	if m1 != m2 {
		t.Fatalf("mutex names for equivalent paths differed: %q vs %q", m1, m2)
	}
	if m1 == m3 {
		t.Fatalf("mutex names for distinct data dirs collided: %q", m1)
	}
}
