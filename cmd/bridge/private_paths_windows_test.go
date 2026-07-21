//go:build windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"unsafe"
)

const (
	accessAllowedACEType = 0
	aclSizeInformation   = 2
	containerInheritACE  = 0x02
	fileAllAccess        = 0x001f01ff
	inheritedACE         = 0x10
	objectInheritACE     = 0x01
	seDACLProtected      = 0x1000
)

var (
	getACEForTest                       = advapi32.NewProc("GetAce")
	getACLInformationForTest            = advapi32.NewProc("GetAclInformation")
	getNamedSecurityInfoForTest         = advapi32.NewProc("GetNamedSecurityInfoW")
	getSecurityDescriptorControlForTest = advapi32.NewProc("GetSecurityDescriptorControl")
)

type aclSizeInfo struct {
	aceCount   uint32
	bytesInUse uint32
	bytesFree  uint32
}

type accessACE struct {
	aceType  uint8
	aceFlags uint8
	aceSize  uint16
	mask     uint32
	sid      string
}

type pathDACL struct {
	control uint16
	owner   string
	aces    []accessACE
}

func TestProtectBridgePrivatePathsSetsExactProtectedDACLs(t *testing.T) {
	userSID, err := currentUserSID()
	if err != nil {
		t.Fatal(err)
	}

	root := t.TempDir()
	parent := filepath.Join(root, "bridge-private")
	if err := os.Mkdir(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	sandboxSID := lookupAccountSID("CodexSandboxUsers")
	sandboxACE := ""
	if sandboxSID != "" {
		sandboxACE = fmt.Sprintf("(A;OICI;GRGX;;;%s)", sandboxSID)
	}
	parentSDDL := fmt.Sprintf(
		"D:P(A;OICI;FA;;;%s)(A;OICI;GRGX;;;WD)%s",
		userSID,
		sandboxACE,
	)
	if err := applyProtectedDACL(parent, parentSDDL); err != nil {
		t.Fatalf("set inherited test ACL: %v", err)
	}

	configPath := filepath.Join(parent, "config.json")
	dataDir := filepath.Join(parent, "data")
	codexHome := filepath.Join(parent, "codex-home")
	if err := os.WriteFile(configPath, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{dataDir, codexHome} {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	privatePaths := []struct {
		path      string
		directory bool
	}{
		{path: filepath.Join(dataDir, "history"), directory: true},
		{path: filepath.Join(dataDir, "state.json")},
		{path: filepath.Join(dataDir, "history", "old-state.json")},
		{path: filepath.Join(codexHome, "sessions"), directory: true},
		{path: filepath.Join(codexHome, "auth.json")},
		{path: filepath.Join(codexHome, "sessions", "session.json")},
	}
	for _, target := range privatePaths {
		if target.directory {
			if err := os.Mkdir(target.path, 0o700); err != nil {
				t.Fatal(err)
			}
		} else if err := os.WriteFile(target.path, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := applyProtectedDACL(target.path, permissivePrivateSDDL(userSID, sandboxSID, target.directory)); err != nil {
			t.Fatalf("set explicit test ACL on %s: %v", target.path, err)
		}
		assertExplicitSID(t, target.path, "S-1-1-0")
	}

	assertInheritedSID(t, configPath, "S-1-1-0")
	if sandboxSID != "" {
		assertInheritedSID(t, configPath, sandboxSID)
	}
	if err := protectBridgePrivatePaths(configPath, dataDir, codexHome); err != nil {
		t.Fatal(err)
	}

	assertExactPrivateDACL(t, configPath, userSID, false, sandboxSID)
	assertExactPrivateDACL(t, dataDir, userSID, true, sandboxSID)
	assertExactPrivateDACL(t, codexHome, userSID, true, sandboxSID)
	for _, target := range privatePaths {
		assertExactPrivateDACL(t, target.path, userSID, target.directory, sandboxSID)
	}

	parentDACL, err := readPathDACL(parent)
	if err != nil {
		t.Fatal(err)
	}
	if !containsSID(parentDACL.aces, "S-1-1-0") {
		t.Fatal("protectBridgePrivatePaths modified the config parent DACL")
	}
	if parentDACL.owner != userSID {
		t.Fatalf("protectBridgePrivatePaths modified the config parent owner to %s", parentDACL.owner)
	}

	if err := os.WriteFile(configPath, []byte("updated"), 0o600); err != nil {
		t.Fatalf("current process cannot write protected config: %v", err)
	}
	if _, err := os.ReadFile(configPath); err != nil {
		t.Fatalf("current process cannot read protected config: %v", err)
	}
	for _, path := range []string{dataDir, codexHome} {
		probe := filepath.Join(path, "write-test")
		if err := os.WriteFile(probe, []byte("ok"), 0o600); err != nil {
			t.Fatalf("current process cannot write %s: %v", path, err)
		}
	}
}

func TestProtectBridgePrivatePathsSkipsHostCodexHome(t *testing.T) {
	userSID, err := currentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := applyProtectedDACL(root, safePrivateParentSDDL(userSID)); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(root, "config.json")
	dataDir := filepath.Join(root, "data")
	hostCodexHome := filepath.Join(root, "host-codex-home")
	if err := os.WriteFile(configPath, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{dataDir, hostCodexHome} {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := applyProtectedDACL(hostCodexHome, permissivePrivateSDDL(userSID, "", true)); err != nil {
		t.Fatal(err)
	}
	assertExplicitSID(t, hostCodexHome, "S-1-1-0")

	if err := protectBridgePrivatePaths(configPath, dataDir, ""); err != nil {
		t.Fatal(err)
	}
	assertExactPrivateDACL(t, configPath, userSID, false, "")
	assertExactPrivateDACL(t, dataDir, userSID, true, "")
	assertExplicitSID(t, hostCodexHome, "S-1-1-0")
}

func TestProtectBridgePrivatePathsRejectsReparsePointWithoutChangingTarget(t *testing.T) {
	userSID, err := currentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := applyProtectedDACL(root, safePrivateParentSDDL(userSID)); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(root, "config.json")
	dataDir := filepath.Join(root, "data")
	codexHome := filepath.Join(root, "codex-home")
	outside := filepath.Join(root, "host-codex-home")
	if err := os.WriteFile(configPath, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{dataDir, codexHome, outside} {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := applyProtectedDACL(outside, permissivePrivateSDDL(userSID, "", true)); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dataDir, "escape")
	if err := os.Symlink(outside, link); err != nil {
		output, junctionErr := exec.Command("cmd.exe", "/c", "mklink", "/J", link, outside).CombinedOutput()
		if junctionErr != nil {
			t.Skipf("create Windows reparse point: symlink=%v junction=%v output=%s", err, junctionErr, strings.TrimSpace(string(output)))
		}
	}

	err = protectBridgePrivatePaths(configPath, dataDir, codexHome)
	if err == nil || !strings.Contains(err.Error(), "reparse point") {
		t.Fatalf("protectBridgePrivatePaths() error = %v, want reparse-point rejection", err)
	}
	assertExplicitSID(t, outside, "S-1-1-0")
}

func TestProtectBridgePrivatePathsRejectsHardLinkWithoutChangingTarget(t *testing.T) {
	userSID, err := currentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := applyProtectedDACL(root, safePrivateParentSDDL(userSID)); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(root, "config.json")
	dataDir := filepath.Join(root, "data")
	codexHome := filepath.Join(root, "codex-home")
	outside := filepath.Join(root, "host-auth.json")
	if err := os.WriteFile(configPath, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outside, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{dataDir, codexHome} {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := applyProtectedDACL(outside, permissivePrivateSDDL(userSID, "", false)); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(outside, filepath.Join(dataDir, "host-auth-link.json")); err != nil {
		t.Skipf("create Windows hard link: %v", err)
	}

	err = protectBridgePrivatePaths(configPath, dataDir, codexHome)
	if err == nil || !strings.Contains(err.Error(), "hard-linked file") {
		t.Fatalf("protectBridgePrivatePaths() error = %v, want hard-link rejection", err)
	}
	assertExplicitSID(t, outside, "S-1-1-0")
}

func TestProtectBridgePrivatePathsFailsClosed(t *testing.T) {
	userSID, err := currentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := applyProtectedDACL(root, safePrivateParentSDDL(userSID)); err != nil {
		t.Fatal(err)
	}
	dataDir := filepath.Join(root, "data")
	codexHome := filepath.Join(root, "codex-home")
	for _, path := range []string{dataDir, codexHome} {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := protectBridgePrivatePaths(filepath.Join(root, "missing.json"), dataDir, codexHome); err == nil {
		t.Fatal("protectBridgePrivatePaths accepted a missing config file")
	}
}

func TestProtectBridgePrivatePathsRejectsWritableParentWithoutChangingTargets(t *testing.T) {
	userSID, err := currentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	offenders := []struct {
		name string
		sid  string
	}{
		{name: "Everyone", sid: "S-1-1-0"},
		{name: "CodexSandboxUsers", sid: lookupAccountSID("CodexSandboxUsers")},
		{name: "other local users", sid: "S-1-5-32-545"},
	}
	for _, offender := range offenders {
		t.Run(offender.name, func(t *testing.T) {
			if offender.sid == "" {
				t.Skip("test SID is not available on this Windows host")
			}
			root := t.TempDir()
			parent := filepath.Join(root, "bridge-private")
			if err := os.Mkdir(parent, 0o700); err != nil {
				t.Fatal(err)
			}
			configPath := filepath.Join(parent, "config.json")
			dataDir := filepath.Join(parent, "data")
			codexHome := filepath.Join(parent, "codex-home")
			if err := os.WriteFile(configPath, []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
			for _, path := range []string{dataDir, codexHome} {
				if err := os.Mkdir(path, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			parentSDDL := fmt.Sprintf(
				"D:P(A;OICI;FA;;;%s)(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;GW;;;%s)",
				userSID,
				offender.sid,
			)
			if err := applyProtectedDACL(parent, parentSDDL); err != nil {
				t.Fatal(err)
			}
			configSentinel := fmt.Sprintf("D:P(A;;FA;;;%s)(A;;GR;;;%s)", userSID, offender.sid)
			if err := applyProtectedDACL(configPath, configSentinel); err != nil {
				t.Fatal(err)
			}

			err := protectBridgePrivatePaths(configPath, dataDir, codexHome)
			if err == nil || !strings.Contains(err.Error(), "unsafe write access") || !strings.Contains(err.Error(), offender.sid) {
				t.Fatalf("protectBridgePrivatePaths() error = %v, want writable-parent rejection for %s", err, offender.sid)
			}
			assertExplicitSID(t, configPath, offender.sid)
			parentDACL, readErr := readPathDACL(parent)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if !containsUnsafeAllowedSID(parentDACL.aces, offender.sid) {
				t.Fatalf("protectBridgePrivatePaths modified writable parent ACE for %s", offender.sid)
			}
		})
	}
}

func TestProtectBridgePrivatePathsReplacesAssignableAlternateOwners(t *testing.T) {
	userSID, err := currentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := applyProtectedDACL(root, safePrivateParentSDDL(userSID)); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(root, "config.json")
	dataDir := filepath.Join(root, "data")
	codexHome := filepath.Join(root, "codex-home")
	nestedDir := filepath.Join(dataDir, "history")
	nestedFile := filepath.Join(nestedDir, "state.json")
	if err := os.WriteFile(configPath, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{dataDir, codexHome, nestedDir} {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(nestedFile, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	targets := []string{configPath, dataDir, codexHome, nestedDir, nestedFile}
	alternateSID := assignAlternateOwnerForTest(t, targets, userSID)
	if alternateSID == "" {
		t.Skip("current Windows token cannot assign an alternate owner SID")
	}
	for _, path := range targets {
		dacl, err := readPathDACL(path)
		if err != nil {
			t.Fatal(err)
		}
		if dacl.owner != alternateSID {
			t.Fatalf("test precondition failed: owner of %s = %s, want %s", path, dacl.owner, alternateSID)
		}
	}

	if err := protectBridgePrivatePaths(configPath, dataDir, codexHome); err != nil {
		t.Fatal(err)
	}
	assertExactPrivateDACL(t, configPath, userSID, false, "")
	assertExactPrivateDACL(t, dataDir, userSID, true, "")
	assertExactPrivateDACL(t, codexHome, userSID, true, "")
	assertExactPrivateDACL(t, nestedDir, userSID, true, "")
	assertExactPrivateDACL(t, nestedFile, userSID, false, "")
}

func TestValidatePrivatePathSecurityRejectsUnexpectedOwner(t *testing.T) {
	userSID, err := currentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	security := windowsPathSecurity{
		owner:       "S-1-1-0",
		control:     windowsDACLProtected,
		daclPresent: true,
		aces: []windowsAccessACE{
			{aceType: windowsAccessAllowedACEType, mask: windowsFileAllAccess, sid: windowsSystemSID},
			{aceType: windowsAccessAllowedACEType, mask: windowsFileAllAccess, sid: windowsAdministratorsSID},
			{aceType: windowsAccessAllowedACEType, mask: windowsFileAllAccess, sid: userSID},
		},
	}
	if err := validatePrivatePathSecurity(security, userSID, false); err == nil || !strings.Contains(err.Error(), "owner") {
		t.Fatalf("validatePrivatePathSecurity() error = %v, want owner mismatch", err)
	}
}

func assertInheritedSID(t *testing.T, path, sid string) {
	t.Helper()
	dacl, err := readPathDACL(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, ace := range dacl.aces {
		if ace.sid == sid && ace.aceFlags&inheritedACE != 0 {
			return
		}
	}
	t.Fatalf("test precondition failed: %s has no inherited ACE for %s", path, sid)
}

func assertExplicitSID(t *testing.T, path, sid string) {
	t.Helper()
	dacl, err := readPathDACL(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, ace := range dacl.aces {
		if ace.sid == sid && ace.aceFlags&inheritedACE == 0 {
			return
		}
	}
	t.Fatalf("test precondition failed: %s has no explicit ACE for %s", path, sid)
}

func permissivePrivateSDDL(userSID, sandboxSID string, directory bool) string {
	flags := ""
	if directory {
		flags = "OICI"
	}
	sddl := fmt.Sprintf("D:P(A;%s;FA;;;%s)(A;%s;GR;;;WD)", flags, userSID, flags)
	if sandboxSID != "" {
		sddl += fmt.Sprintf("(A;%s;GR;;;%s)", flags, sandboxSID)
	}
	return sddl
}

func safePrivateParentSDDL(userSID string) string {
	return fmt.Sprintf(
		"D:P(A;OICI;FA;;;%s)(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;GRGX;;;WD)",
		userSID,
	)
}

func assertExactPrivateDACL(t *testing.T, path, userSID string, directory bool, sandboxSID string) {
	t.Helper()
	dacl, err := readPathDACL(path)
	if err != nil {
		t.Fatal(err)
	}
	if dacl.control&seDACLProtected == 0 {
		t.Errorf("%s DACL is not protected", path)
	}
	if dacl.owner != userSID {
		t.Errorf("%s owner = %s, want current user %s", path, dacl.owner, userSID)
	}

	expected := map[string]int{
		"S-1-5-18":     1,
		"S-1-5-32-544": 1,
	}
	expected[userSID]++
	actual := make(map[string]int)
	for _, ace := range dacl.aces {
		if ace.aceType != accessAllowedACEType {
			t.Errorf("%s has unexpected ACE type %d", path, ace.aceType)
		}
		if ace.aceFlags&inheritedACE != 0 {
			t.Errorf("%s retains an inherited ACE for %s", path, ace.sid)
		}
		wantFlags := uint8(0)
		if directory {
			wantFlags = objectInheritACE | containerInheritACE
		}
		if ace.aceFlags != wantFlags {
			t.Errorf("%s ACE flags for %s = %#x, want %#x", path, ace.sid, ace.aceFlags, wantFlags)
		}
		if ace.mask != fileAllAccess {
			t.Errorf("%s access mask for %s = %#x, want %#x", path, ace.sid, ace.mask, fileAllAccess)
		}
		actual[ace.sid]++
	}
	if len(dacl.aces) != 3 || !sameSIDCounts(actual, expected) {
		t.Errorf("%s DACL SIDs = %#v, want %#v", path, actual, expected)
	}
	if sandboxSID != "" && expected[sandboxSID] == 0 && actual[sandboxSID] != 0 {
		t.Errorf("%s retains CodexSandboxUsers SID %s", path, sandboxSID)
	}
}

func readPathDACL(path string) (pathDACL, error) {
	pathPtr, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return pathDACL{}, err
	}
	var owner *syscall.SID
	var dacl unsafe.Pointer
	var securityDescriptor unsafe.Pointer
	result, _, _ := getNamedSecurityInfoForTest.Call(
		uintptr(unsafe.Pointer(pathPtr)),
		seFileObject,
		ownerSecurityInformation|daclSecurityInformation,
		uintptr(unsafe.Pointer(&owner)),
		0,
		uintptr(unsafe.Pointer(&dacl)),
		0,
		uintptr(unsafe.Pointer(&securityDescriptor)),
	)
	if result != 0 {
		return pathDACL{}, syscall.Errno(result)
	}
	defer syscall.LocalFree(syscall.Handle(uintptr(securityDescriptor)))
	if owner == nil {
		return pathDACL{}, syscall.EINVAL
	}
	ownerString, err := owner.String()
	if err != nil {
		return pathDACL{}, err
	}

	var control uint16
	var revision uint32
	result, _, callErr := getSecurityDescriptorControlForTest.Call(
		uintptr(securityDescriptor),
		uintptr(unsafe.Pointer(&control)),
		uintptr(unsafe.Pointer(&revision)),
	)
	if result == 0 {
		return pathDACL{}, windowsCallError(callErr)
	}

	var info aclSizeInfo
	result, _, callErr = getACLInformationForTest.Call(
		uintptr(dacl),
		uintptr(unsafe.Pointer(&info)),
		unsafe.Sizeof(info),
		aclSizeInformation,
	)
	if result == 0 {
		return pathDACL{}, windowsCallError(callErr)
	}
	resultDACL := pathDACL{control: control, owner: ownerString, aces: make([]accessACE, 0, info.aceCount)}
	for index := uint32(0); index < info.aceCount; index++ {
		var acePtr unsafe.Pointer
		result, _, callErr = getACEForTest.Call(
			uintptr(dacl),
			uintptr(index),
			uintptr(unsafe.Pointer(&acePtr)),
		)
		if result == 0 {
			return pathDACL{}, windowsCallError(callErr)
		}
		header := (*struct {
			typeCode uint8
			flags    uint8
			size     uint16
			mask     uint32
			sidStart uint32
		})(acePtr)
		sid := (*syscall.SID)(unsafe.Pointer(uintptr(acePtr) + unsafe.Offsetof(header.sidStart)))
		sidString, err := sid.String()
		if err != nil {
			return pathDACL{}, err
		}
		resultDACL.aces = append(resultDACL.aces, accessACE{
			aceType:  header.typeCode,
			aceFlags: header.flags,
			aceSize:  header.size,
			mask:     header.mask,
			sid:      sidString,
		})
	}
	return resultDACL, nil
}

func lookupAccountSID(account string) string {
	sid, _, _, err := syscall.LookupSID("", account)
	if err != nil {
		return ""
	}
	value, err := sid.String()
	if err != nil {
		return ""
	}
	return value
}

func containsSID(aces []accessACE, sid string) bool {
	for _, ace := range aces {
		if ace.sid == sid {
			return true
		}
	}
	return false
}

func containsUnsafeAllowedSID(aces []accessACE, sid string) bool {
	for _, ace := range aces {
		if ace.aceType == accessAllowedACEType && ace.sid == sid && ace.aceFlags&0x08 == 0 && ace.mask&windowsUnsafeParentAccess != 0 {
			return true
		}
	}
	return false
}

func assignAlternateOwnerForTest(t *testing.T, paths []string, userSID string) string {
	t.Helper()
	candidates := []string{
		lookupAccountSID("CodexSandboxUsers"),
		"S-1-5-32-545",
		windowsAdministratorsSID,
	}
	for _, candidate := range candidates {
		if candidate == "" || candidate == userSID {
			continue
		}
		changed := make([]string, 0, len(paths))
		failed := false
		for _, path := range paths {
			if err := applyPathOwnerForTest(path, candidate); err != nil {
				failed = true
				break
			}
			changed = append(changed, path)
		}
		if !failed {
			return candidate
		}
		for _, path := range changed {
			if err := applyPathOwnerForTest(path, userSID); err != nil {
				t.Fatalf("restore test owner for %s: %v", path, err)
			}
		}
	}
	return ""
}

func applyPathOwnerForTest(path, sidString string) error {
	sid, err := syscall.StringToSid(sidString)
	if err != nil {
		return err
	}
	pathPtr, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	result, _, _ := setNamedSecurityInfo.Call(
		uintptr(unsafe.Pointer(pathPtr)),
		seFileObject,
		ownerSecurityInformation,
		uintptr(unsafe.Pointer(sid)),
		0,
		0,
		0,
	)
	runtime.KeepAlive(sid)
	if result != 0 {
		return syscall.Errno(result)
	}
	return nil
}

func sameSIDCounts(left, right map[string]int) bool {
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
