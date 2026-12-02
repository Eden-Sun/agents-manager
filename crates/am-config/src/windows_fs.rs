//! Owner-only Windows files: the counterpart of 0600/0700 on Unix.
//!
//! New files and directories get a protected DACL with one entry for the current user. Existing ones count as private
//! when nobody but the current user, SYSTEM and Administrators (the equivalents of root) can reach them.

use std::ffi::c_void;
use std::fs::{self, File};
use std::io::{self, Read, Write};
use std::os::windows::ffi::OsStrExt;
use std::os::windows::io::{AsRawHandle, FromRawHandle, OwnedHandle};
use std::path::{Path, PathBuf};
use std::ptr::null_mut;
use std::sync::atomic::{AtomicU64, Ordering};
use windows_sys::Win32::Foundation::{LocalFree, ERROR_ALREADY_EXISTS, GENERIC_READ, GENERIC_WRITE, INVALID_HANDLE_VALUE};
use windows_sys::Win32::Security::Authorization::{
    ConvertSidToStringSidW, ConvertStringSecurityDescriptorToSecurityDescriptorW, GetSecurityInfo, SetSecurityInfo, SDDL_REVISION_1, SE_FILE_OBJECT,
};
use windows_sys::Win32::Security::{
    EqualSid, GetAce, GetSecurityDescriptorDacl, GetTokenInformation, IsWellKnownSid, TokenUser, WinBuiltinAdministratorsSid, WinCreatorOwnerRightsSid,
    WinCreatorOwnerSid, WinLocalSystemSid, ACCESS_ALLOWED_ACE, ACL, CONTAINER_INHERIT_ACE, DACL_SECURITY_INFORMATION, INHERIT_ONLY_ACE, OBJECT_INHERIT_ACE,
    OWNER_SECURITY_INFORMATION, PROTECTED_DACL_SECURITY_INFORMATION, PSECURITY_DESCRIPTOR, PSID, SECURITY_ATTRIBUTES, TOKEN_QUERY, TOKEN_USER,
};
use windows_sys::Win32::Storage::FileSystem::{
    CreateDirectoryW, CreateFileW, GetFileInformationByHandle, BY_HANDLE_FILE_INFORMATION, CREATE_NEW, FILE_APPEND_DATA, FILE_ATTRIBUTE_DIRECTORY,
    FILE_ATTRIBUTE_REPARSE_POINT, FILE_FLAG_BACKUP_SEMANTICS, FILE_FLAG_OPEN_REPARSE_POINT, FILE_READ_ATTRIBUTES, FILE_SHARE_DELETE, FILE_SHARE_READ,
    FILE_SHARE_WRITE, OPEN_ALWAYS, OPEN_EXISTING, READ_CONTROL, WRITE_DAC,
};
use windows_sys::Win32::System::SystemServices::{ACCESS_ALLOWED_ACE_TYPE, ACCESS_DENIED_ACE_TYPE};
use windows_sys::Win32::System::Threading::{GetCurrentProcess, OpenProcessToken};

const SHARE_ALL: u32 = FILE_SHARE_READ | FILE_SHARE_WRITE | FILE_SHARE_DELETE;

/// What to do with an existing object whose DACL lets other accounts in.
#[derive(Clone, Copy, PartialEq, Eq)]
enum Loose {
    Refuse,
    Tighten,
}

struct LocalMemory(*mut c_void);

impl Drop for LocalMemory {
    fn drop(&mut self) {
        unsafe { LocalFree(self.0) };
    }
}

struct Identity(Vec<usize>);

impl Identity {
    fn current() -> io::Result<Self> {
        let mut token = null_mut();
        if unsafe { OpenProcessToken(GetCurrentProcess(), TOKEN_QUERY, &mut token) } == 0 {
            return Err(io::Error::last_os_error());
        }
        let token = unsafe { OwnedHandle::from_raw_handle(token) };
        let mut size = 0;
        unsafe { GetTokenInformation(token.as_raw_handle(), TokenUser, null_mut(), 0, &mut size) };
        if (size as usize) < std::mem::size_of::<TOKEN_USER>() {
            return Err(io::Error::last_os_error());
        }
        let mut buffer = vec![0usize; (size as usize).div_ceil(std::mem::size_of::<usize>())];
        if unsafe { GetTokenInformation(token.as_raw_handle(), TokenUser, buffer.as_mut_ptr().cast(), size, &mut size) } == 0 {
            return Err(io::Error::last_os_error());
        }
        Ok(Self(buffer))
    }

    fn sid(&self) -> PSID {
        unsafe { (*self.0.as_ptr().cast::<TOKEN_USER>()).User.Sid }
    }

    fn descriptor(&self, directory: bool) -> io::Result<LocalMemory> {
        let mut pointer = null_mut();
        if unsafe { ConvertSidToStringSidW(self.sid(), &mut pointer) } == 0 {
            return Err(io::Error::last_os_error());
        }
        let _sid_text = LocalMemory(pointer.cast());
        let length = (0..).take_while(|&i| unsafe { *pointer.add(i) } != 0).count();
        let sid = String::from_utf16_lossy(unsafe { std::slice::from_raw_parts(pointer, length) });
        let flags = if directory { "OICI" } else { "" };
        let sddl: Vec<u16> = format!("O:{sid}D:P(A;{flags};FA;;;{sid})").encode_utf16().chain([0]).collect();
        let mut descriptor = null_mut();
        if unsafe { ConvertStringSecurityDescriptorToSecurityDescriptorW(sddl.as_ptr(), SDDL_REVISION_1, &mut descriptor, null_mut()) } == 0 {
            return Err(io::Error::last_os_error());
        }
        Ok(LocalMemory(descriptor))
    }

    fn trusts(&self, sid: PSID) -> bool {
        unsafe { EqualSid(sid, self.sid()) != 0 || IsWellKnownSid(sid, WinLocalSystemSid) != 0 || IsWellKnownSid(sid, WinBuiltinAdministratorsSid) != 0 }
    }

    /// `(owner is trusted, DACL only admits trusted accounts)`.
    ///
    /// For a directory that includes entries which only its children inherit: SQLite creates its files with the inherited DACL.
    /// CREATOR OWNER is fine there, because a child gets whoever created it in its place. CREATOR GROUP is not: that becomes
    /// the creator's primary group, which can hold every local or domain user.
    fn audit(&self, file: &File, directory: bool) -> io::Result<(bool, bool)> {
        let mut owner = null_mut();
        let mut dacl: *mut ACL = null_mut();
        let mut descriptor: PSECURITY_DESCRIPTOR = null_mut();
        let status = unsafe {
            GetSecurityInfo(
                file.as_raw_handle(),
                SE_FILE_OBJECT,
                OWNER_SECURITY_INFORMATION | DACL_SECURITY_INFORMATION,
                &mut owner,
                null_mut(),
                &mut dacl,
                null_mut(),
                &mut descriptor,
            )
        };
        if status != 0 {
            return Err(io::Error::from_raw_os_error(status as i32));
        }
        let _descriptor = LocalMemory(descriptor);
        let owned = !owner.is_null() && self.trusts(owner);
        if dacl.is_null() {
            return Ok((owned, false));
        }
        for index in 0..u32::from(unsafe { (*dacl).AceCount }) {
            let mut entry = null_mut();
            if unsafe { GetAce(dacl, index, &mut entry) } == 0 {
                return Err(io::Error::last_os_error());
            }
            let ace = unsafe { &*entry.cast::<ACCESS_ALLOWED_ACE>() };
            let kind = u32::from(ace.Header.AceType);
            let flags = u32::from(ace.Header.AceFlags);
            let inherit_only = flags & INHERIT_ONLY_ACE != 0;
            let reaches_children = directory && flags & (OBJECT_INHERIT_ACE | CONTAINER_INHERIT_ACE) != 0;
            if kind == ACCESS_DENIED_ACE_TYPE || (inherit_only && !reaches_children) {
                continue;
            }
            let sid: PSID = std::ptr::addr_of!(ace.SidStart).cast_mut().cast();
            let is = |well_known| unsafe { IsWellKnownSid(sid, well_known) } != 0;
            if kind != ACCESS_ALLOWED_ACE_TYPE || !(self.trusts(sid) || is(WinCreatorOwnerRightsSid) || (inherit_only && is(WinCreatorOwnerSid))) {
                return Ok((owned, false));
            }
        }
        Ok((owned, true))
    }

    fn secure(&self, file: &File, directory: bool, loose: Loose) -> io::Result<()> {
        let mut info = BY_HANDLE_FILE_INFORMATION::default();
        if unsafe { GetFileInformationByHandle(file.as_raw_handle(), &mut info) } == 0 {
            return Err(io::Error::last_os_error());
        }
        if info.dwFileAttributes & FILE_ATTRIBUTE_REPARSE_POINT != 0
            || (info.dwFileAttributes & FILE_ATTRIBUTE_DIRECTORY != 0) != directory
            || (!directory && info.nNumberOfLinks != 1)
        {
            return Err(denied("not a regular file or directory of its own (reparse point or hard link)"));
        }
        let (owned, private) = self.audit(file, directory)?;
        if owned && private {
            return Ok(());
        }
        if !owned || loose == Loose::Refuse {
            return Err(denied("other Windows accounts can access it"));
        }
        let descriptor = self.descriptor(directory)?;
        let (mut present, mut dacl, mut defaulted) = (0, null_mut(), 0);
        if unsafe { GetSecurityDescriptorDacl(descriptor.0, &mut present, &mut dacl, &mut defaulted) } == 0 {
            return Err(io::Error::last_os_error());
        }
        let status = unsafe {
            SetSecurityInfo(
                file.as_raw_handle(),
                SE_FILE_OBJECT,
                DACL_SECURITY_INFORMATION | PROTECTED_DACL_SECURITY_INFORMATION,
                null_mut(),
                null_mut(),
                dacl,
                null_mut(),
            )
        };
        if status != 0 {
            return Err(io::Error::from_raw_os_error(status as i32));
        }
        match self.audit(file, directory)? {
            (true, true) => Ok(()),
            _ => Err(denied("its permissions could not be restricted to the current user")),
        }
    }
}

fn denied(why: &str) -> io::Error {
    io::Error::new(io::ErrorKind::PermissionDenied, format!("private path refused: {why}"))
}

fn wide(path: &Path) -> io::Result<Vec<u16>> {
    let mut chars: Vec<u16> = path.as_os_str().encode_wide().collect();
    if chars.contains(&0) {
        return Err(io::Error::new(io::ErrorKind::InvalidInput, "path contains an embedded NUL"));
    }
    chars.push(0);
    Ok(chars)
}

fn attributes(descriptor: &LocalMemory) -> SECURITY_ATTRIBUTES {
    SECURITY_ATTRIBUTES { nLength: std::mem::size_of::<SECURITY_ATTRIBUTES>() as u32, lpSecurityDescriptor: descriptor.0, bInheritHandle: 0 }
}

fn open(path: &Path, access: u32, share: u32, disposition: u32, directory: bool, loose: Loose) -> io::Result<File> {
    let identity = Identity::current()?;
    let name = wide(path)?;
    let descriptor = identity.descriptor(directory)?;
    let attrs = attributes(&descriptor);
    let dac = if loose == Loose::Tighten { WRITE_DAC } else { 0 };
    let flags = FILE_FLAG_OPEN_REPARSE_POINT | if directory { FILE_FLAG_BACKUP_SEMANTICS } else { 0 };
    let handle = unsafe { CreateFileW(name.as_ptr(), access | dac | READ_CONTROL | FILE_READ_ATTRIBUTES, share, &attrs, disposition, flags, null_mut()) };
    if handle == INVALID_HANDLE_VALUE {
        return Err(io::Error::last_os_error());
    }
    let file = unsafe { File::from_raw_handle(handle) };
    identity.secure(&file, directory, loose)?;
    Ok(file)
}

fn private_dir(path: &Path, loose: Loose) -> io::Result<()> {
    if let Some(parent) = path.parent().filter(|p| !p.as_os_str().is_empty()) {
        fs::create_dir_all(parent)?;
    }
    let descriptor = Identity::current()?.descriptor(true)?;
    let name = wide(path)?;
    if unsafe { CreateDirectoryW(name.as_ptr(), &attributes(&descriptor)) } == 0 {
        let error = io::Error::last_os_error();
        if error.raw_os_error() != Some(ERROR_ALREADY_EXISTS as i32) {
            return Err(error);
        }
    }
    open(path, 0, SHARE_ALL, OPEN_EXISTING, true, loose).map(drop)
}

/// Create the data directory. An existing one that other accounts can reach is refused, not changed: it may be a folder the user shares.
pub fn create_data_dir(path: &Path) -> io::Result<()> {
    private_dir(path, Loose::Refuse)
}

/// `mkdir -p` with an owner-only DACL; an existing directory that is too open is restricted.
pub fn create_private_dir(path: &Path) -> io::Result<()> {
    private_dir(path, Loose::Tighten)
}

/// The share mode is the lock: a second daemon cannot open the file for writing, and Windows releases it when the process ends.
pub fn open_instance_lock(path: &Path) -> io::Result<File> {
    open(path, GENERIC_READ | GENERIC_WRITE, FILE_SHARE_READ, OPEN_ALWAYS, false, Loose::Tighten)
}

/// Read a credential file, restricting it first when it is too open.
pub fn read_private(path: &Path) -> io::Result<String> {
    let mut value = String::new();
    open(path, GENERIC_READ, SHARE_ALL, OPEN_EXISTING, false, Loose::Tighten)?.read_to_string(&mut value)?;
    Ok(value)
}

pub fn create_private_truncate(path: &Path) -> io::Result<File> {
    let file = open(path, GENERIC_WRITE, SHARE_ALL, OPEN_ALWAYS, false, Loose::Tighten)?;
    file.set_len(0)?;
    Ok(file)
}

pub fn append_private(path: &Path) -> io::Result<File> {
    open(path, FILE_APPEND_DATA, SHARE_ALL, OPEN_ALWAYS, false, Loose::Tighten)
}

/// Replace `path` with an owner-only file holding `bytes`.
pub fn write_atomic(path: &Path, bytes: &[u8]) -> io::Result<()> {
    static NEXT: AtomicU64 = AtomicU64::new(0);
    let name = path.file_name().ok_or_else(|| io::Error::new(io::ErrorKind::InvalidInput, format!("{} has no file name", path.display())))?;
    let temp = path.with_file_name(format!(".{}.am-tmp.{}.{}", name.to_string_lossy(), std::process::id(), NEXT.fetch_add(1, Ordering::Relaxed)));
    let mut file = open(&temp, GENERIC_WRITE, SHARE_ALL, CREATE_NEW, false, Loose::Refuse)?;
    let written = file.write_all(bytes).and_then(|()| file.sync_all());
    drop(file);
    let result = written.and_then(|()| replace(&temp, path));
    if result.is_err() {
        let _ = fs::remove_file(&temp);
    }
    result
}

/// Virus scanners and indexers briefly hold new files open, which makes a rename fail with access denied or a sharing violation.
fn replace(from: &Path, to: &Path) -> io::Result<()> {
    const BUSY: [i32; 3] = [5, 32, 33];
    for attempt in 1..=10 {
        match fs::rename(from, to) {
            Err(error) if error.raw_os_error().is_some_and(|code| BUSY.contains(&code)) => std::thread::sleep(std::time::Duration::from_millis(10 * attempt)),
            result => return result,
        }
    }
    fs::rename(from, to)
}

/// `canonicalize` answers with a `\\?\` path, which other programs and `/`-joined strings do not accept.
pub fn strip_verbatim(path: PathBuf) -> PathBuf {
    let Some(text) = path.to_str() else { return path };
    match text.strip_prefix(r"\\?\UNC\") {
        Some(share) => PathBuf::from(format!(r"\\{share}")),
        None => match text.strip_prefix(r"\\?\") {
            Some(rest) if rest.as_bytes().get(1) == Some(&b':') && rest.len() < 248 => PathBuf::from(rest),
            _ => path,
        },
    }
}
