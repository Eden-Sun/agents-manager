//! The process tree and TCP listeners of this Windows machine, in the text formats the Unix probes print.

use std::collections::HashSet;
use std::io;
use std::net::{Ipv4Addr, Ipv6Addr};

use windows_sys::Win32::Foundation::{CloseHandle, ERROR_INSUFFICIENT_BUFFER, INVALID_HANDLE_VALUE, NO_ERROR};
use windows_sys::Win32::NetworkManagement::IpHelper::{
    GetExtendedTcpTable, MIB_TCP6ROW_OWNER_PID, MIB_TCP6TABLE_OWNER_PID, MIB_TCPROW_OWNER_PID, MIB_TCPTABLE_OWNER_PID, TCP_TABLE_OWNER_PID_LISTENER,
};
use windows_sys::Win32::Networking::WinSock::{AF_INET, AF_INET6};
use windows_sys::Win32::System::Diagnostics::ToolHelp::{CreateToolhelp32Snapshot, Process32FirstW, Process32NextW, PROCESSENTRY32W, TH32CS_SNAPPROCESS};

/// Every process as a `memproc` dump: `pid ppid rss name`, without sizes, arguments or environments.
pub fn dump() -> io::Result<String> {
    let mut out = String::new();
    unsafe {
        let snapshot = CreateToolhelp32Snapshot(TH32CS_SNAPPROCESS, 0);
        if snapshot == INVALID_HANDLE_VALUE {
            return Err(io::Error::last_os_error());
        }
        let mut entry: PROCESSENTRY32W = std::mem::zeroed();
        entry.dwSize = size_of::<PROCESSENTRY32W>() as u32;
        let mut more = Process32FirstW(snapshot, &mut entry);
        while more != 0 {
            let len = entry.szExeFile.iter().position(|c| *c == 0).unwrap_or(entry.szExeFile.len());
            let name = String::from_utf16_lossy(&entry.szExeFile[..len]);
            let name = name.strip_suffix(".exe").unwrap_or(&name);
            out.push_str(&format!("{} {} 0 {name}\n", entry.th32ProcessID, entry.th32ParentProcessID));
            more = Process32NextW(snapshot, &mut entry);
        }
        CloseHandle(snapshot);
    }
    out.push_str("---AM-ENV---\n");
    Ok(out)
}

fn table(family: u16) -> io::Result<Vec<u32>> {
    let mut bytes = 0u32;
    let mut buffer: Vec<u32> = Vec::new();
    loop {
        let into = if buffer.is_empty() { std::ptr::null_mut() } else { buffer.as_mut_ptr().cast() };
        let code = unsafe { GetExtendedTcpTable(into, &mut bytes, 0, u32::from(family), TCP_TABLE_OWNER_PID_LISTENER, 0) };
        match code {
            NO_ERROR if !buffer.is_empty() => return Ok(buffer),
            NO_ERROR | ERROR_INSUFFICIENT_BUFFER => buffer = vec![0; (bytes as usize).div_ceil(4) + 64],
            error => return Err(io::Error::from_raw_os_error(error as i32)),
        }
        bytes = (buffer.len() * 4) as u32;
    }
}

fn port(network_order: u32) -> u16 {
    u16::from_be(network_order as u16)
}

/// `lsof -Fpn` lines for the listeners of `pids` (all processes when `None`).
pub fn listen_fpn(pids: Option<&[i32]>) -> io::Result<String> {
    let wanted: Option<HashSet<u32>> = pids.map(|pids| pids.iter().filter_map(|pid| u32::try_from(*pid).ok()).collect());
    let mut found: Vec<(u32, String)> = Vec::new();
    let v4 = table(AF_INET)?;
    let v6 = table(AF_INET6)?;
    unsafe {
        let head = v4.as_ptr().cast::<MIB_TCPTABLE_OWNER_PID>();
        let rows: *const MIB_TCPROW_OWNER_PID = std::ptr::addr_of!((*head).table).cast();
        for row in std::slice::from_raw_parts(rows, (*head).dwNumEntries as usize) {
            found.push((row.dwOwningPid, format!("{}:{}", Ipv4Addr::from(row.dwLocalAddr.to_ne_bytes()), port(row.dwLocalPort))));
        }
        let head = v6.as_ptr().cast::<MIB_TCP6TABLE_OWNER_PID>();
        let rows: *const MIB_TCP6ROW_OWNER_PID = std::ptr::addr_of!((*head).table).cast();
        for row in std::slice::from_raw_parts(rows, (*head).dwNumEntries as usize) {
            found.push((row.dwOwningPid, format!("[{}]:{}", Ipv6Addr::from(row.ucLocalAddr), port(row.dwLocalPort))));
        }
    }
    found.retain(|(pid, _)| wanted.as_ref().is_none_or(|wanted| wanted.contains(pid)));
    Ok(found.into_iter().map(|(pid, address)| format!("p{pid}\nn{address}\n")).collect())
}
