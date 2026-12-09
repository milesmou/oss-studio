//go:build windows

package storage

import (
	"errors"
	"fmt"
	"syscall"
	"unicode/utf16"
	"unsafe"

	"oss-studio/internal/models"
)

const (
	credTypeGeneric         = 1
	credPersistLocalMachine = 2
	errNotFound             = syscall.Errno(1168)
)

var (
	advapi32       = syscall.NewLazyDLL("advapi32.dll")
	procCredReadW  = advapi32.NewProc("CredReadW")
	procCredWriteW = advapi32.NewProc("CredWriteW")
	procCredDelete = advapi32.NewProc("CredDeleteW")
	procCredFree   = advapi32.NewProc("CredFree")
)

type fileTime struct {
	low  uint32
	high uint32
}

type nativeCredential struct {
	flags              uint32
	credentialType     uint32
	targetName         *uint16
	comment            *uint16
	lastWritten        fileTime
	credentialBlobSize uint32
	credentialBlob     *byte
	persist            uint32
	attributeCount     uint32
	attributes         uintptr
	targetAlias        *uint16
	userName           *uint16
}

func targetName(bucketID string) (*uint16, error) {
	return syscall.UTF16PtrFromString("OSS-Studio/" + bucketID)
}

func utf16PtrToString(ptr *uint16) string {
	if ptr == nil {
		return ""
	}
	var units []uint16
	for p := ptr; ; p = (*uint16)(unsafe.Add(unsafe.Pointer(p), 2)) {
		if *p == 0 {
			break
		}
		units = append(units, *p)
	}
	return string(utf16.Decode(units))
}

// LoadCredential loads the AccessKey pair for bucketID from Windows Credential Manager.
func LoadCredential(bucketID string) (*models.StoredCredential, error) {
	target, err := targetName(bucketID)
	if err != nil {
		return nil, err
	}
	var credPtr *nativeCredential
	r1, _, _ := procCredReadW.Call(
		uintptr(unsafe.Pointer(target)),
		credTypeGeneric,
		0,
		uintptr(unsafe.Pointer(&credPtr)),
	)
	if r1 == 0 {
		return nil, nil
	}
	defer procCredFree.Call(uintptr(unsafe.Pointer(credPtr)))

	user := utf16PtrToString(credPtr.userName)
	var secret string
	if credPtr.credentialBlob != nil && credPtr.credentialBlobSize >= 2 {
		count := int(credPtr.credentialBlobSize) / 2
		slice := unsafe.Slice((*uint16)(unsafe.Pointer(credPtr.credentialBlob)), count)
		secret = string(utf16.Decode(slice))
	}
	return &models.StoredCredential{
		AccessKeyID:     user,
		AccessKeySecret: secret,
	}, nil
}

// SaveCredential writes the AccessKey pair for bucketID into Windows Credential Manager.
func SaveCredential(bucketID string, cred models.CredentialInput) error {
	target, err := targetName(bucketID)
	if err != nil {
		return err
	}
	user, err := syscall.UTF16PtrFromString(cred.AccessKeyID)
	if err != nil {
		return err
	}
	secretUnits := utf16.Encode([]rune(cred.AccessKeySecret))
	var blobPtr *byte
	var blobSize uint32
	if len(secretUnits) > 0 {
		blobPtr = (*byte)(unsafe.Pointer(&secretUnits[0]))
		blobSize = uint32(len(secretUnits) * 2)
	}
	native := nativeCredential{
		flags:              0,
		credentialType:     credTypeGeneric,
		targetName:         target,
		credentialBlobSize: blobSize,
		credentialBlob:     blobPtr,
		persist:            credPersistLocalMachine,
		userName:           user,
	}
	r1, _, callErr := procCredWriteW.Call(uintptr(unsafe.Pointer(&native)), 0)
	if r1 == 0 {
		if callErr != nil {
			return fmt.Errorf("保存凭据失败: %w", callErr)
		}
		return errors.New("保存凭据失败")
	}
	return nil
}

// DeleteCredential deletes the AccessKey pair for bucketID from Windows Credential Manager.
func DeleteCredential(bucketID string) error {
	target, err := targetName(bucketID)
	if err != nil {
		return err
	}
	r1, _, callErr := procCredDelete.Call(
		uintptr(unsafe.Pointer(target)),
		credTypeGeneric,
		0,
	)
	if r1 == 0 {
		if errors.Is(callErr, errNotFound) {
			return nil
		}
		if callErr != nil {
			return callErr
		}
		return errors.New("删除凭据失败")
	}
	return nil
}

// RequireCredential loads credentials for bucketID or returns a user-facing error.
func RequireCredential(bucketID string) (models.StoredCredential, error) {
	cred, err := LoadCredential(bucketID)
	if err != nil {
		return models.StoredCredential{}, err
	}
	if cred == nil {
		return models.StoredCredential{}, errors.New("未找到 AccessKey，请重新编辑资源桶凭据")
	}
	return *cred, nil
}
