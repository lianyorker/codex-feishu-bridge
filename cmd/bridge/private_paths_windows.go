//go:build windows

package main

import (
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
)

const (
	ownerSecurityInformation    = 0x00000001
	daclSecurityInformation     = 0x00000004
	protectedDACLInformation    = 0x80000000
	securityDescriptorRevision  = 1
	seFileObject                = 1
	windowsDACLProtected        = 0x1000
	windowsAccessAllowedACEType = 0
	windowsAccessDeniedACEType  = 1
	windowsObjectInheritACE     = 0x01
	windowsContainerInheritACE  = 0x02
	windowsInheritOnlyACE       = 0x08
	windowsFileAllAccess        = 0x001f01ff
	windowsFileReadAttributes   = 0x00000080
	windowsReadControl          = 0x00020000
	windowsWriteDAC             = 0x00040000
	windowsWriteOwner           = 0x00080000
	windowsDelete               = 0x00010000
	windowsFileWriteData        = 0x00000002
	windowsFileAppendData       = 0x00000004
	windowsFileWriteEA          = 0x00000010
	windowsFileDeleteChild      = 0x00000040
	windowsFileWriteAttributes  = 0x00000100
	windowsGenericWrite         = 0x40000000
	windowsGenericAll           = 0x10000000
	windowsSystemSID            = "S-1-5-18"
	windowsAdministratorsSID    = "S-1-5-32-544"
)

const windowsUnsafeParentAccess = windowsGenericAll |
	windowsGenericWrite |
	windowsDelete |
	windowsWriteDAC |
	windowsWriteOwner |
	windowsFileWriteData |
	windowsFileAppendData |
	windowsFileWriteEA |
	windowsFileDeleteChild |
	windowsFileWriteAttributes

var (
	advapi32                        = syscall.NewLazyDLL("advapi32.dll")
	convertStringSecurityDescriptor = advapi32.NewProc("ConvertStringSecurityDescriptorToSecurityDescriptorW")
	getSecurityDescriptorControl    = advapi32.NewProc("GetSecurityDescriptorControl")
	getSecurityDescriptorDACL       = advapi32.NewProc("GetSecurityDescriptorDacl")
	getSecurityDescriptorOwner      = advapi32.NewProc("GetSecurityDescriptorOwner")
	getACLInformation               = advapi32.NewProc("GetAclInformation")
	getACE                          = advapi32.NewProc("GetAce")
	getSecurityInfo                 = advapi32.NewProc("GetSecurityInfo")
	setSecurityInfo                 = advapi32.NewProc("SetSecurityInfo")
	setNamedSecurityInfo            = advapi32.NewProc("SetNamedSecurityInfoW")
)

type windowsACLSizeInformation struct {
	aceCount   uint32
	bytesInUse uint32
	bytesFree  uint32
}

type windowsAccessACE struct {
	aceType  uint8
	aceFlags uint8
	mask     uint32
	sid      string
}

type windowsPathSecurity struct {
	owner       string
	control     uint16
	daclPresent bool
	aces        []windowsAccessACE
}

func protectBridgePrivatePaths(configPath, dataDir, codexHome string) error {
	userSID, err := currentUserSID()
	if err != nil {
		return fmt.Errorf("resolve current Windows user SID: %w", err)
	}

	paths := []struct {
		name      string
		path      string
		directory bool
		recursive bool
	}{
		{name: "config file", path: configPath},
		{name: "bridge data directory", path: dataDir, directory: true, recursive: true},
	}
	if codexHome != "" {
		paths = append(paths, struct {
			name      string
			path      string
			directory bool
			recursive bool
		}{name: "isolated CODEX_HOME", path: codexHome, directory: true, recursive: true})
	}
	for index := range paths {
		paths[index].path, err = filepath.Abs(paths[index].path)
		if err != nil {
			return fmt.Errorf("resolve %s path: %w", paths[index].name, err)
		}
	}
	for _, target := range paths {
		if err := validatePrivatePathParent(target.path, userSID); err != nil {
			return fmt.Errorf("validate %s parent directory: %w", target.name, err)
		}
	}
	for _, target := range paths {
		if target.recursive {
			err = protectPrivatePathTree(target.path, userSID)
		} else {
			err = protectPrivatePath(target.path, userSID, target.directory)
		}
		if err != nil {
			return fmt.Errorf("protect %s: %w", target.name, err)
		}
	}
	return nil
}

func validatePrivatePathParent(path, userSID string) error {
	parent := filepath.Dir(path)
	handle, err := openPrivatePathHandle(parent, windowsReadControl|windowsFileReadAttributes)
	if err != nil {
		return fmt.Errorf("open %q: %w", parent, err)
	}
	defer syscall.CloseHandle(handle)

	var info syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(handle, &info); err != nil {
		return fmt.Errorf("inspect %q: %w", parent, err)
	}
	if info.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return fmt.Errorf("reparse point is not allowed as private path parent: %s", parent)
	}
	if info.FileAttributes&syscall.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return fmt.Errorf("private path parent is not a directory: %s", parent)
	}
	security, err := readPrivatePathSecurity(handle)
	if err != nil {
		return fmt.Errorf("read security for %q: %w", parent, err)
	}
	if !trustedPrivatePathSID(security.owner, userSID) {
		return fmt.Errorf("parent %q has untrusted owner %s", parent, security.owner)
	}
	if !security.daclPresent {
		return fmt.Errorf("parent %q has a missing or null DACL", parent)
	}
	for _, ace := range security.aces {
		if ace.aceType != windowsAccessAllowedACEType || ace.aceFlags&windowsInheritOnlyACE != 0 {
			continue
		}
		if trustedPrivatePathSID(ace.sid, userSID) || ace.mask&windowsUnsafeParentAccess == 0 {
			continue
		}
		return fmt.Errorf("parent %q grants unsafe write access %#x to untrusted SID %s", parent, ace.mask&windowsUnsafeParentAccess, ace.sid)
	}
	return nil
}

func trustedPrivatePathSID(sid, userSID string) bool {
	return strings.EqualFold(sid, userSID) ||
		strings.EqualFold(sid, windowsSystemSID) ||
		strings.EqualFold(sid, windowsAdministratorsSID)
}

func protectPrivatePathTree(root, userSID string) error {
	return filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		return protectPrivatePath(path, userSID, entry.IsDir())
	})
}

func protectPrivatePath(path, userSID string, directory bool) error {
	access := uint32(windowsReadControl | windowsWriteDAC | windowsWriteOwner | windowsFileReadAttributes)
	handle, err := openPrivatePathHandle(path, access)
	if err != nil {
		return err
	}
	defer syscall.CloseHandle(handle)

	var info syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(handle, &info); err != nil {
		return err
	}
	if info.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return fmt.Errorf("reparse point is not allowed in a private path: %s", path)
	}
	actualDirectory := info.FileAttributes&syscall.FILE_ATTRIBUTE_DIRECTORY != 0
	if actualDirectory != directory {
		return fmt.Errorf("private path type changed while securing it: %s", path)
	}
	if !directory && info.NumberOfLinks != 1 {
		return fmt.Errorf("hard-linked file is not allowed in a private path: %s", path)
	}
	if err := setPrivatePathSecurity(handle, userSID, directory); err != nil {
		return fmt.Errorf("set and verify private path security for %s: %w", path, err)
	}
	return nil
}

func openPrivatePathHandle(path string, access uint32) (syscall.Handle, error) {
	pathPtr, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return syscall.InvalidHandle, err
	}
	return syscall.CreateFile(
		pathPtr,
		access,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE,
		nil,
		syscall.OPEN_EXISTING,
		syscall.FILE_FLAG_OPEN_REPARSE_POINT|syscall.FILE_FLAG_BACKUP_SEMANTICS,
		0,
	)
}

func currentUserSID() (string, error) {
	token, err := syscall.OpenCurrentProcessToken()
	if err != nil {
		return "", err
	}
	defer token.Close()

	user, err := token.GetTokenUser()
	if err != nil {
		return "", err
	}
	return user.User.Sid.String()
}

func setPrivatePathSecurity(handle syscall.Handle, userSID string, directory bool) error {
	securityDescriptor, owner, dacl, err := privatePathSecurityDescriptor(userSID, directory)
	if err != nil {
		return err
	}
	defer syscall.LocalFree(syscall.Handle(uintptr(securityDescriptor)))

	result, _, _ := setSecurityInfo.Call(
		uintptr(handle),
		seFileObject,
		ownerSecurityInformation|daclSecurityInformation|protectedDACLInformation,
		uintptr(unsafe.Pointer(owner)),
		0,
		uintptr(dacl),
		0,
	)
	if result != 0 {
		return syscall.Errno(result)
	}
	security, err := readPrivatePathSecurity(handle)
	if err != nil {
		return err
	}
	return validatePrivatePathSecurity(security, userSID, directory)
}

func privatePathSecurityDescriptor(userSID string, directory bool) (unsafe.Pointer, *syscall.SID, unsafe.Pointer, error) {
	aceFlags := ""
	if directory {
		aceFlags = "OICI"
	}
	sddl := fmt.Sprintf(
		"O:%sD:P(A;%s;FA;;;SY)(A;%s;FA;;;BA)(A;%s;FA;;;%s)",
		userSID, aceFlags, aceFlags, aceFlags, userSID,
	)
	sddlPtr, err := syscall.UTF16PtrFromString(sddl)
	if err != nil {
		return nil, nil, nil, err
	}
	var securityDescriptor unsafe.Pointer
	result, _, callErr := convertStringSecurityDescriptor.Call(
		uintptr(unsafe.Pointer(sddlPtr)),
		securityDescriptorRevision,
		uintptr(unsafe.Pointer(&securityDescriptor)),
		0,
	)
	if result == 0 {
		return nil, nil, nil, windowsCallError(callErr)
	}

	var owner *syscall.SID
	var ownerDefaulted uint32
	result, _, callErr = getSecurityDescriptorOwner.Call(
		uintptr(securityDescriptor),
		uintptr(unsafe.Pointer(&owner)),
		uintptr(unsafe.Pointer(&ownerDefaulted)),
	)
	if result == 0 || owner == nil {
		syscall.LocalFree(syscall.Handle(uintptr(securityDescriptor)))
		if result == 0 {
			return nil, nil, nil, windowsCallError(callErr)
		}
		return nil, nil, nil, syscall.EINVAL
	}

	var present uint32
	var daclDefaulted uint32
	var dacl unsafe.Pointer
	result, _, callErr = getSecurityDescriptorDACL.Call(
		uintptr(securityDescriptor),
		uintptr(unsafe.Pointer(&present)),
		uintptr(unsafe.Pointer(&dacl)),
		uintptr(unsafe.Pointer(&daclDefaulted)),
	)
	if result == 0 || present == 0 || dacl == nil {
		syscall.LocalFree(syscall.Handle(uintptr(securityDescriptor)))
		if result == 0 {
			return nil, nil, nil, windowsCallError(callErr)
		}
		return nil, nil, nil, syscall.EINVAL
	}
	return securityDescriptor, owner, dacl, nil
}

func readPrivatePathSecurity(handle syscall.Handle) (windowsPathSecurity, error) {
	var owner *syscall.SID
	var dacl unsafe.Pointer
	var securityDescriptor unsafe.Pointer
	result, _, _ := getSecurityInfo.Call(
		uintptr(handle),
		seFileObject,
		ownerSecurityInformation|daclSecurityInformation,
		uintptr(unsafe.Pointer(&owner)),
		0,
		uintptr(unsafe.Pointer(&dacl)),
		0,
		uintptr(unsafe.Pointer(&securityDescriptor)),
	)
	if result != 0 {
		return windowsPathSecurity{}, syscall.Errno(result)
	}
	if securityDescriptor == nil {
		return windowsPathSecurity{}, syscall.EINVAL
	}
	defer syscall.LocalFree(syscall.Handle(uintptr(securityDescriptor)))
	if owner == nil {
		return windowsPathSecurity{}, syscall.EINVAL
	}
	ownerString, err := owner.String()
	if err != nil {
		return windowsPathSecurity{}, err
	}

	var control uint16
	var revision uint32
	result, _, callErr := getSecurityDescriptorControl.Call(
		uintptr(securityDescriptor),
		uintptr(unsafe.Pointer(&control)),
		uintptr(unsafe.Pointer(&revision)),
	)
	if result == 0 {
		return windowsPathSecurity{}, windowsCallError(callErr)
	}
	security := windowsPathSecurity{owner: ownerString, control: control, daclPresent: dacl != nil}
	if dacl == nil {
		return security, nil
	}

	var info windowsACLSizeInformation
	result, _, callErr = getACLInformation.Call(
		uintptr(dacl),
		uintptr(unsafe.Pointer(&info)),
		unsafe.Sizeof(info),
		2,
	)
	if result == 0 {
		return windowsPathSecurity{}, windowsCallError(callErr)
	}
	security.aces = make([]windowsAccessACE, 0, info.aceCount)
	for index := uint32(0); index < info.aceCount; index++ {
		var acePtr unsafe.Pointer
		result, _, callErr = getACE.Call(
			uintptr(dacl),
			uintptr(index),
			uintptr(unsafe.Pointer(&acePtr)),
		)
		if result == 0 {
			return windowsPathSecurity{}, windowsCallError(callErr)
		}
		header := (*struct {
			typeCode uint8
			flags    uint8
			size     uint16
			mask     uint32
			sidStart uint32
		})(acePtr)
		if header.typeCode != windowsAccessAllowedACEType && header.typeCode != windowsAccessDeniedACEType {
			return windowsPathSecurity{}, fmt.Errorf("unsupported DACL ACE type %d", header.typeCode)
		}
		if header.size < 20 {
			return windowsPathSecurity{}, fmt.Errorf("invalid DACL ACE size %d", header.size)
		}
		sid := (*syscall.SID)(unsafe.Pointer(uintptr(acePtr) + unsafe.Offsetof(header.sidStart)))
		sidString, err := sid.String()
		if err != nil {
			return windowsPathSecurity{}, err
		}
		security.aces = append(security.aces, windowsAccessACE{
			aceType:  header.typeCode,
			aceFlags: header.flags,
			mask:     header.mask,
			sid:      sidString,
		})
	}
	return security, nil
}

func validatePrivatePathSecurity(security windowsPathSecurity, userSID string, directory bool) error {
	if !strings.EqualFold(security.owner, userSID) {
		return fmt.Errorf("owner is %s, want current user %s", security.owner, userSID)
	}
	if !security.daclPresent {
		return fmt.Errorf("DACL is missing or null")
	}
	if security.control&windowsDACLProtected == 0 {
		return fmt.Errorf("DACL is not protected")
	}
	expectedFlags := uint8(0)
	if directory {
		expectedFlags = windowsObjectInheritACE | windowsContainerInheritACE
	}
	expected := map[string]int{
		windowsSystemSID:         1,
		windowsAdministratorsSID: 1,
	}
	expected[userSID]++
	actual := make(map[string]int)
	for _, ace := range security.aces {
		if ace.aceType != windowsAccessAllowedACEType {
			return fmt.Errorf("DACL contains unexpected ACE type %d", ace.aceType)
		}
		if ace.aceFlags != expectedFlags {
			return fmt.Errorf("DACL ACE flags for %s are %#x, want %#x", ace.sid, ace.aceFlags, expectedFlags)
		}
		if ace.mask != windowsFileAllAccess {
			return fmt.Errorf("DACL access mask for %s is %#x, want %#x", ace.sid, ace.mask, windowsFileAllAccess)
		}
		actual[ace.sid]++
	}
	if len(security.aces) != 3 || !sameWindowsSIDCounts(actual, expected) {
		return fmt.Errorf("DACL SIDs are %#v, want %#v", actual, expected)
	}
	return nil
}

func sameWindowsSIDCounts(left, right map[string]int) bool {
	if len(left) != len(right) {
		return false
	}
	for sid, count := range left {
		if right[sid] != count {
			return false
		}
	}
	return true
}

// applyProtectedDACL is used by Windows security tests to construct fixtures.
func applyProtectedDACL(path, sddl string) error {
	sddlPtr, err := syscall.UTF16PtrFromString(sddl)
	if err != nil {
		return err
	}
	var securityDescriptor unsafe.Pointer
	result, _, callErr := convertStringSecurityDescriptor.Call(
		uintptr(unsafe.Pointer(sddlPtr)),
		securityDescriptorRevision,
		uintptr(unsafe.Pointer(&securityDescriptor)),
		0,
	)
	if result == 0 {
		return windowsCallError(callErr)
	}
	defer syscall.LocalFree(syscall.Handle(uintptr(securityDescriptor)))

	var present uint32
	var defaulted uint32
	var dacl unsafe.Pointer
	result, _, callErr = getSecurityDescriptorDACL.Call(
		uintptr(securityDescriptor),
		uintptr(unsafe.Pointer(&present)),
		uintptr(unsafe.Pointer(&dacl)),
		uintptr(unsafe.Pointer(&defaulted)),
	)
	if result == 0 {
		return windowsCallError(callErr)
	}
	if present == 0 || dacl == nil {
		return syscall.EINVAL
	}

	pathPtr, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	result, _, _ = setNamedSecurityInfo.Call(
		uintptr(unsafe.Pointer(pathPtr)),
		seFileObject,
		daclSecurityInformation|protectedDACLInformation,
		0,
		0,
		uintptr(dacl),
		0,
	)
	if result != 0 {
		return syscall.Errno(result)
	}
	return nil
}

func windowsCallError(err error) error {
	if errno, ok := err.(syscall.Errno); !ok || errno != 0 {
		return err
	}
	return syscall.EINVAL
}
