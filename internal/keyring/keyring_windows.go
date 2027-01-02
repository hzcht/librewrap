//go:build windows

package keyring

import (
	"errors"
	"fmt"
	"syscall"
	"unsafe"
)

var (
	advapi32      = syscall.NewLazyDLL("advapi32.dll")
	procCredReadW = advapi32.NewProc("CredReadW")
	procCredFree  = advapi32.NewProc("CredFree")
)

// credentialW mirrors Windows CREDENTIALW (advapi32). Field order matters for
// the ABI; Go's struct alignment matches the C layout on 32/64-bit Windows.
type credentialW struct {
	Flags              uint32
	Type               uint32
	TargetName         *uint16
	Comment            *uint16
	LastWritten        syscall.Filetime
	CredentialBlobSize uint32
	CredentialBlob     *byte
	Persist            uint32
	AttributeCount     uint32
	Attributes         uintptr
	TargetAlias        *uint16
	UserName           *uint16
}

const credTypeGeneric = 1

func platformAvailable() error {
	if err := procCredReadW.Find(); err != nil {
		return fmt.Errorf("advapi32 CredReadW unavailable: %w", err)
	}
	return nil
}

func platformReadSecret(service, account string) (string, error) {
	if err := platformAvailable(); err != nil {
		return "", err
	}
	target, err := syscall.UTF16PtrFromString(service + "/" + account)
	if err != nil {
		return "", err
	}
	var cred unsafe.Pointer
	r1, _, callErr := procCredReadW.Call(
		uintptr(unsafe.Pointer(target)), // #nosec G103 -- CredReadW requires a UTF-16 C pointer for the duration of the call.
		uintptr(credTypeGeneric),
		0,
		uintptr(unsafe.Pointer(&cred)), // #nosec G103 -- Windows writes the allocated credential pointer through this argument.
	)
	if r1 == 0 || cred == nil {
		if callErr != nil && !errors.Is(callErr, syscall.Errno(0)) {
			return "", fmt.Errorf("CredReadW: %w", callErr)
		}
		return "", errors.New("credential not found")
	}
	defer func() { _, _, _ = procCredFree.Call(uintptr(cred)) }()
	c := (*credentialW)(cred)
	if c.CredentialBlob == nil || c.CredentialBlobSize == 0 {
		return "", errors.New("credential is empty")
	}
	size := int(c.CredentialBlobSize)
	if size%2 != 0 {
		size--
	}
	if size <= 0 {
		return "", errors.New("credential is empty")
	}
	raw := unsafe.Slice(c.CredentialBlob, size) // #nosec G103 -- blob is allocated by CredReadW and freed after this function.
	u16 := make([]uint16, 0, size/2)
	for i := 0; i+1 < size; i += 2 {
		u16 = append(u16, uint16(raw[i])|uint16(raw[i+1])<<8)
	}
	for len(u16) > 0 && u16[len(u16)-1] == 0 {
		u16 = u16[:len(u16)-1]
	}
	if len(u16) == 0 {
		return "", errors.New("credential is empty")
	}
	return syscall.UTF16ToString(u16), nil
}
