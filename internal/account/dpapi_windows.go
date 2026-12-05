//go:build windows

package account

import (
	"encoding/base64"
	"errors"
	"fmt"
	"syscall"
	"unsafe"
)

var (
	modCrypt32              = syscall.NewLazyDLL("crypt32.dll")
	modKernel32             = syscall.NewLazyDLL("kernel32.dll")
	procCryptProtectData    = modCrypt32.NewProc("CryptProtectData")
	procCryptUnprotectData  = modCrypt32.NewProc("CryptUnprotectData")
	procLocalFree           = modKernel32.NewProc("LocalFree")
)

const cryptProtectUIForbidden = 0x1

type dataBlob struct {
	cbData uint32
	pbData *byte
}

// dpapiEntropy binds encrypted secrets specifically to DDT Hub alongside the current Windows user key.
var dpapiEntropy = []byte("ddt-hub-classic-credential-v1")

// ProtectSecret encrypts plaintext using Windows DPAPI (CurrentUser scope) and returns base64 ciphertext.
func ProtectSecret(plaintext string) (string, error) {
	if plaintext == "" {
		return "", nil
	}
	raw := []byte(plaintext)
	inBlob := dataBlob{cbData: uint32(len(raw)), pbData: &raw[0]}
	entBlob := dataBlob{cbData: uint32(len(dpapiEntropy)), pbData: &dpapiEntropy[0]}
	var outBlob dataBlob

	r, _, err := procCryptProtectData.Call(
		uintptr(unsafe.Pointer(&inBlob)),
		0,
		uintptr(unsafe.Pointer(&entBlob)),
		0,
		0,
		cryptProtectUIForbidden,
		uintptr(unsafe.Pointer(&outBlob)),
	)
	if r == 0 {
		return "", fmt.Errorf("CryptProtectData failed: %w", err)
	}
	defer procLocalFree.Call(uintptr(unsafe.Pointer(outBlob.pbData)))

	cipherBytes := unsafe.Slice(outBlob.pbData, outBlob.cbData)
	return base64.StdEncoding.EncodeToString(cipherBytes), nil
}

// UnprotectSecret decrypts a base64 DPAPI ciphertext previously created by ProtectSecret.
func UnprotectSecret(encoded string) (string, error) {
	if encoded == "" {
		return "", nil
	}
	cipherBytes, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", fmt.Errorf("decode encrypted credential: %w", err)
	}
	if len(cipherBytes) == 0 {
		return "", errors.New("empty encrypted credential")
	}
	inBlob := dataBlob{cbData: uint32(len(cipherBytes)), pbData: &cipherBytes[0]}
	entBlob := dataBlob{cbData: uint32(len(dpapiEntropy)), pbData: &dpapiEntropy[0]}
	var outBlob dataBlob

	r, _, callErr := procCryptUnprotectData.Call(
		uintptr(unsafe.Pointer(&inBlob)),
		0,
		uintptr(unsafe.Pointer(&entBlob)),
		0,
		0,
		cryptProtectUIForbidden,
		uintptr(unsafe.Pointer(&outBlob)),
	)
	if r == 0 {
		return "", fmt.Errorf("CryptUnprotectData failed: %w", callErr)
	}
	defer procLocalFree.Call(uintptr(unsafe.Pointer(outBlob.pbData)))

	plainBytes := unsafe.Slice(outBlob.pbData, outBlob.cbData)
	out := string(plainBytes)
	// Wipe temporary plaintext buffer in heap before LocalFree
	for i := range plainBytes {
		plainBytes[i] = 0
	}
	return out, nil
}
