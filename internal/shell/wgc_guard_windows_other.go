//go:build windows && !amd64

package shell

//go:uintptrescapes
func wgcComCallGuarded4(obj uintptr, slot int, a1, a2, a3 uintptr) (hr uintptr, caughtCXX bool, param0, param1 uintptr) {
	return wgcComCall(obj, slot, a1, a2, a3), false, 0, 0
}
