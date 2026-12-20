//go:build windows

package localfs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const shareAll = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE

const sddlRevision1 = 1

type loose int

const (
	looseRefuse loose = iota
	looseTighten
)

var procConvertStringSecurityDescriptor = windows.NewLazySystemDLL("advapi32.dll").NewProc("ConvertStringSecurityDescriptorToSecurityDescriptorW")

type winIdentity struct{ sid *windows.SID }

func currentIdentity() (winIdentity, error) {
	var token windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_QUERY, &token); err != nil {
		return winIdentity{}, err
	}
	defer windows.CloseHandle(windows.Handle(token))
	tu, err := token.GetTokenUser()
	if err != nil {
		return winIdentity{}, err
	}
	sid, err := tu.User.Sid.Copy()
	if err != nil {
		return winIdentity{}, err
	}
	return winIdentity{sid}, nil
}

func (id winIdentity) descriptor(directory bool) (*windows.SECURITY_DESCRIPTOR, error) {
	sidText := id.sid.String()
	flags := ""
	if directory {
		flags = "OICI"
	}
	sddl, err := windows.UTF16PtrFromString(fmt.Sprintf("O:%sD:P(A;%s;FA;;;%s)", sidText, flags, sidText))
	if err != nil {
		return nil, err
	}
	var sd *windows.SECURITY_DESCRIPTOR
	r1, _, e1 := procConvertStringSecurityDescriptor.Call(uintptr(unsafe.Pointer(sddl)), uintptr(sddlRevision1), uintptr(unsafe.Pointer(&sd)), 0)
	if r1 == 0 {
		return nil, e1
	}
	return sd, nil
}

func freeDescriptor(sd *windows.SECURITY_DESCRIPTOR) {
	if sd != nil {
		windows.LocalFree(windows.Handle(unsafe.Pointer(sd)))
	}
}

func securityAttributes(sd *windows.SECURITY_DESCRIPTOR) *windows.SecurityAttributes {
	return &windows.SecurityAttributes{
		Length:             uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
		SecurityDescriptor: sd,
		InheritHandle:      0,
	}
}

func (id winIdentity) trusts(sid *windows.SID) bool {
	return sid != nil && (sid.Equals(id.sid) || sid.IsWellKnown(windows.WinLocalSystemSid) || sid.IsWellKnown(windows.WinBuiltinAdministratorsSid))
}

func (id winIdentity) audit(handle windows.Handle, directory bool) (bool, bool, error) {
	sd, err := windows.GetSecurityInfo(handle, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return false, false, err
	}
	owner, _, err := sd.Owner()
	if err != nil {
		return false, false, err
	}
	owned := id.trusts(owner)
	dacl, _, err := sd.DACL()
	if err != nil {
		if errors.Is(err, windows.ERROR_OBJECT_NOT_FOUND) {
			return owned, false, nil
		}
		return false, false, err
	}
	if dacl == nil {
		return owned, false, nil
	}
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			return false, false, err
		}
		kind := ace.Header.AceType
		flags := ace.Header.AceFlags
		inheritOnly := flags&windows.INHERIT_ONLY_ACE != 0
		reachesChildren := directory && flags&(windows.OBJECT_INHERIT_ACE|windows.CONTAINER_INHERIT_ACE) != 0
		if kind == windows.ACCESS_DENIED_ACE_TYPE || (inheritOnly && !reachesChildren) {
			continue
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		if kind != windows.ACCESS_ALLOWED_ACE_TYPE || !(id.trusts(sid) || sid.IsWellKnown(windows.WinCreatorOwnerRightsSid) || (inheritOnly && sid.IsWellKnown(windows.WinCreatorOwnerSid))) {
			return owned, false, nil
		}
	}
	return owned, true, nil
}

func denied(why string) error {
	return fmt.Errorf("private path refused: %s: %w", why, fs.ErrPermission)
}

func (id winIdentity) secure(handle windows.Handle, directory bool, mode loose) error {
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		return err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || (info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0) != directory || (!directory && info.NumberOfLinks != 1) {
		return denied("not a regular file or directory of its own (reparse point or hard link)")
	}
	owned, private, err := id.audit(handle, directory)
	if err != nil {
		return err
	}
	if owned && private {
		return nil
	}
	if !owned || mode == looseRefuse {
		return denied("other Windows accounts can access it")
	}
	sd, err := id.descriptor(directory)
	if err != nil {
		return err
	}
	defer freeDescriptor(sd)
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	if err := windows.SetSecurityInfo(handle, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		return err
	}
	owned, private, err = id.audit(handle, directory)
	if err != nil {
		return err
	}
	if owned && private {
		return nil
	}
	return denied("its permissions could not be restricted to the current user")
}

func openWin(path string, access, share, disposition uint32, directory bool, mode loose) (windows.Handle, error) {
	id, err := currentIdentity()
	if err != nil {
		return 0, err
	}
	sd, err := id.descriptor(directory)
	if err != nil {
		return 0, err
	}
	defer freeDescriptor(sd)
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	dac := uint32(0)
	if mode == looseTighten {
		dac = windows.WRITE_DAC
	}
	flags := uint32(windows.FILE_FLAG_OPEN_REPARSE_POINT)
	if directory {
		flags |= windows.FILE_FLAG_BACKUP_SEMANTICS
	}
	handle, err := windows.CreateFile(name, access|dac|windows.READ_CONTROL|windows.FILE_READ_ATTRIBUTES, share, securityAttributes(sd), disposition, flags, 0)
	if err != nil {
		return 0, err
	}
	if err := id.secure(handle, directory, mode); err != nil {
		_ = windows.CloseHandle(handle)
		return 0, err
	}
	return handle, nil
}

func privateDirWin(path string, mode loose) error {
	if parent := filepath.Dir(path); parent != "." {
		if err := os.MkdirAll(parent, 0o700); err != nil {
			return err
		}
	}
	id, err := currentIdentity()
	if err != nil {
		return err
	}
	sd, err := id.descriptor(true)
	if err != nil {
		return err
	}
	defer freeDescriptor(sd)
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	if err := windows.CreateDirectory(name, securityAttributes(sd)); err != nil && !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		return err
	}
	handle, err := openWin(path, 0, shareAll, windows.OPEN_EXISTING, true, mode)
	if err != nil {
		return err
	}
	return windows.CloseHandle(handle)
}

func EnsureDataDir(path string) error {
	if err := privateDirWin(path, looseRefuse); err != nil {
		return fmt.Errorf("資料目錄 %[1]s 必須只有目前的 Windows 使用者（與 SYSTEM、Administrators）能存取。請改用使用者設定檔底下的目錄，或先在 PowerShell 執行：icacls \"%[1]s\" /reset; icacls \"%[1]s\" /inheritance:r /grant:r \"${env:USERNAME}:(OI)(CI)F\": %w", path, err)
	}
	return nil
}

func openPrivateAppend(path string) (*os.File, error) {
	handle, err := openWin(path, windows.FILE_APPEND_DATA|windows.FILE_READ_DATA, shareAll, windows.OPEN_ALWAYS, false, looseTighten)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(handle), path), nil
}

func createPrivateTruncate(path string) (*os.File, error) {
	handle, err := openWin(path, windows.GENERIC_WRITE, shareAll, windows.OPEN_ALWAYS, false, looseTighten)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(handle), path)
	if err := f.Truncate(0); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

func readPrivate(path string) (string, error) {
	handle, err := openWin(path, windows.GENERIC_READ, shareAll, windows.OPEN_EXISTING, false, looseTighten)
	if err != nil {
		return "", err
	}
	f := os.NewFile(uintptr(handle), path)
	defer f.Close()
	b, err := io.ReadAll(f)
	return string(b), err
}

func openWinInherit(path string, access, share, disposition uint32) (windows.Handle, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	return windows.CreateFile(name, access, share, nil, disposition, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
}

func writeAtomicPlatform(ctx context.Context, path string, data []byte, mode fs.FileMode, beforeRename func() error) error {
	name := filepath.Base(path)
	if name == "." || name == string(filepath.Separator) {
		return &fs.PathError{Op: "create", Path: path, Err: fs.ErrInvalid}
	}
	dir := filepath.Dir(path)
	var tmp string
	var f *os.File
	for range createAttempts {
		tmp = filepath.Join(dir, fmt.Sprintf(".%s.am-tmp.%d.%d", name, os.Getpid(), seq.Add(1)))
		var handle windows.Handle
		var err error
		if mode&0o077 != 0 {
			handle, err = openWinInherit(tmp, windows.GENERIC_WRITE, shareAll, windows.CREATE_NEW)
		} else {
			handle, err = openWin(tmp, windows.GENERIC_WRITE, shareAll, windows.CREATE_NEW, false, looseRefuse)
		}
		if err == nil {
			f = os.NewFile(uintptr(handle), tmp)
			break
		}
		if !errors.Is(err, windows.ERROR_ALREADY_EXISTS) && !errors.Is(err, windows.ERROR_FILE_EXISTS) {
			return err
		}
	}
	if f == nil {
		return &fs.PathError{Op: "createtemp", Path: dir, Err: fs.ErrExist}
	}
	_, werr := f.Write(data)
	if werr == nil {
		werr = f.Sync()
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		_ = os.Remove(tmp)
		return werr
	}
	if beforeRename != nil {
		if err := beforeRename(); err != nil {
			_ = os.Remove(tmp)
			return err
		}
	}
	if err := replaceFile(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func replaceFile(from, to string) error {
	from16, err := windows.UTF16PtrFromString(from)
	if err != nil {
		return err
	}
	to16, err := windows.UTF16PtrFromString(to)
	if err != nil {
		return err
	}
	for attempt := 1; attempt <= 10; attempt++ {
		err := windows.MoveFileEx(from16, to16, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH)
		if err == nil {
			return nil
		}
		if errors.Is(err, windows.ERROR_ACCESS_DENIED) && replaceOpenFile(from, to) == nil {
			return nil
		}
		if !errors.Is(err, windows.ERROR_ACCESS_DENIED) && !errors.Is(err, windows.ERROR_SHARING_VIOLATION) && !errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
			return err
		}
		time.Sleep(time.Duration(10*attempt) * time.Millisecond)
	}
	return windows.MoveFileEx(from16, to16, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH)
}

func replaceOpenFile(from, to string) error {
	h, err := openWinInherit(to, windows.DELETE, shareAll, windows.OPEN_EXISTING)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	dir, err := os.OpenRoot(filepath.Dir(to))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Rename(filepath.Base(from), filepath.Base(to))
}

func stripVerbatim(path string) string {
	if strings.HasPrefix(path, `\\?\UNC\`) {
		return `\\` + path[len(`\\?\UNC\`):]
	}
	if strings.HasPrefix(path, `\\?\`) {
		rest := path[len(`\\?\`):]
		if len(rest) < 248 && len(rest) >= 2 && rest[1] == ':' {
			return rest
		}
	}
	return path
}
