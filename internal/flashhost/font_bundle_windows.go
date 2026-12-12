//go:build windows

package flashhost

import (
	"archive/tar"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"ddt-hub/internal/runtime"
	"github.com/ulikunitz/xz"
	"golang.org/x/sys/windows"
)

// The same immutable payload ships in full and update executables. Read it
// directly from the mapped image, never from the network or game assets.
//
//go:embed fonts/hub-ui.txz
var fontBundle string

var fontFiles = [...]struct {
	name   string
	size   int64
	digest string
}{
	{"Regular.ttf", 10591508, "9fdc6eb412d1a2403e39ee0b4e1cffb423aeb092235410c3e51eeb747af35ae2"},
	{"Bold.ttf", 10584144, "5731a20f223a282603a0171ef865deb47ecc1a444db4adb20e768fcbade8a373"},
	{"OFL.txt", 4388, "1c05c68c34f9708415aada51f17e1b0092d2cea709bf4a94cd38114f9e73d7d9"},
}

func fontFileValid(dir string, i int) bool {
	spec := fontFiles[i]
	f, err := os.Open(filepath.Join(dir, spec.name))
	if err != nil {
		return false
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, spec.size+1))
	return err == nil && n == spec.size && hex.EncodeToString(h.Sum(nil)) == spec.digest
}

// Only first use or repair needs a lock. Concurrent workers and editions
// reuse the same files; never replace a valid font already in use by GDI.
func ensureFonts(dir string) error {
	ready := true
	for i := range fontFiles {
		if !fontFileValid(dir, i) {
			ready = false
			break
		}
	}
	if ready {
		return nil
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(dir, "extract.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	var ov windows.Overlapped
	handle := windows.Handle(lock.Fd())
	if err := windows.LockFileEx(handle, windows.LOCKFILE_EXCLUSIVE_LOCK, 0, 1, 0, &ov); err != nil {
		return err
	}
	defer windows.UnlockFileEx(handle, 0, 1, 0, &ov)
	var archive *tar.Reader
	for i, spec := range fontFiles {
		if fontFileValid(dir, i) {
			continue
		}
		if archive == nil {
			xr, err := xz.NewReader(strings.NewReader(fontBundle))
			if err != nil {
				return err
			}
			archive = tar.NewReader(xr)
		}
		for {
			entry, err := archive.Next()
			if err != nil {
				return err
			}
			if entry.Name != spec.name {
				continue
			}
			if entry.Typeflag != tar.TypeReg || entry.Size != spec.size {
				return fmt.Errorf("invalid bundled %s", spec.name)
			}
			if err := writeBundledFont(dir, i, archive); err != nil {
				return err
			}
			break
		}
	}
	return nil
}

func writeBundledFont(dir string, i int, src io.Reader) error {
	spec := fontFiles[i]
	f, err := os.CreateTemp(dir, ".font-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(src, spec.size+1))
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if n != spec.size || hex.EncodeToString(h.Sum(nil)) != spec.digest {
		return fmt.Errorf("invalid checksum for %s", spec.name)
	}
	return os.Rename(f.Name(), filepath.Join(dir, spec.name))
}

// Keep these FR_PRIVATE registrations for the lifetime of the worker, like
// Flash's font cache. Windows releases private registrations on process exit.
func loadPrivateFonts() error {
	dir := filepath.Join(runtime.DefaultDataDir(), "runtime", "fonts", "hub-ui-v1")
	if err := ensureFonts(dir); err != nil {
		return err
	}
	const private = 0x10
	add := modGdi32FH.NewProc("AddFontResourceExW")
	remove := modGdi32FH.NewProc("RemoveFontResourceExW")
	var loaded []*uint16
	for _, spec := range fontFiles {
		if !strings.HasSuffix(spec.name, ".ttf") {
			continue
		}
		name, err := syscall.UTF16PtrFromString(filepath.Join(dir, spec.name))
		if err != nil {
			return err
		}
		ok, _, _ := add.Call(uintptr(unsafe.Pointer(name)), private, 0)
		if ok == 0 {
			for _, p := range loaded {
				remove.Call(uintptr(unsafe.Pointer(p)), private, 0)
			}
			return fmt.Errorf("cannot register private %s", spec.name)
		}
		loaded = append(loaded, name)
	}
	return nil
}
