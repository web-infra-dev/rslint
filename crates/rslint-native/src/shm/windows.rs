//! Windows anonymous pagefile-backed shared-memory sections, views, and RAII
//! kernel handle ownership.
// cspell:words READWRITE RAII

use super::{ShmCommit, ShmProt};
use std::ffi::CStr;
use std::io;
use std::ptr;
use windows_sys::Win32::{
    Foundation::{CloseHandle, HANDLE, INVALID_HANDLE_VALUE},
    System::Memory::{
        CreateFileMappingW, MapViewOfFile, UnmapViewOfFile, VirtualAlloc, FILE_MAP_READ,
        FILE_MAP_WRITE, MEMORY_MAPPED_VIEW_ADDRESS, MEM_COMMIT, PAGE_READWRITE, SEC_RESERVE,
    },
};

/// RAII wrapper around an owned Windows kernel `HANDLE` (`CloseHandle` on drop).
pub(crate) struct WinHandle(HANDLE);

impl WinHandle {
    /// Wrap a newly created kernel handle, rejecting null and `INVALID_HANDLE_VALUE`.
    ///
    /// # Safety
    /// If `raw` is non-null and not `INVALID_HANDLE_VALUE`, it must be a valid,
    /// uniquely owned closable Windows handle whose lifetime transfers to the
    /// returned `WinHandle`.
    pub(crate) unsafe fn from_raw(raw: HANDLE) -> Option<Self> {
        if raw.is_null() || raw == INVALID_HANDLE_VALUE {
            None
        } else {
            Some(Self(raw))
        }
    }

    #[inline]
    pub(crate) fn as_raw(&self) -> HANDLE {
        self.0
    }

    pub(crate) fn decimal(&self) -> String {
        (self.0 as usize).to_string()
    }
}

impl Drop for WinHandle {
    fn drop(&mut self) {
        unsafe {
            CloseHandle(self.0);
        }
    }
}

// SAFETY: Owned Windows kernel handles are process-global identifiers safe to
// send/share across threads (the OS serializes handle-table operations).
unsafe impl Send for WinHandle {}
unsafe impl Sync for WinHandle {}

/// Windows transfers mapping handles after configuration, so no OS resource is
/// allocated before `into_section()` receives the protocol layout capacity.
pub(crate) struct ShmBacking;

impl ShmBacking {
    pub(crate) fn new(_name: &'static CStr) -> io::Result<Self> {
        Ok(Self)
    }

    pub(crate) fn fd(&self) -> Option<i32> {
        None
    }

    pub(crate) fn into_section(self, capacity: usize, commit: ShmCommit) -> io::Result<ShmSection> {
        if capacity == 0 || capacity > isize::MAX as usize {
            return Err(io::Error::new(
                io::ErrorKind::InvalidInput,
                "invalid shared memory capacity",
            ));
        }
        let size = capacity as u64;
        let protect = match commit {
            ShmCommit::Eager => PAGE_READWRITE,
            ShmCommit::LazyReserve => PAGE_READWRITE | SEC_RESERVE,
        };
        let raw = unsafe {
            CreateFileMappingW(
                INVALID_HANDLE_VALUE,
                ptr::null(),
                protect,
                (size >> 32) as u32,
                size as u32,
                ptr::null(),
            )
        };
        // SAFETY: `raw` was just returned by `CreateFileMappingW` and is uniquely owned here.
        let handle = unsafe { WinHandle::from_raw(raw) }.ok_or_else(io::Error::last_os_error)?;
        Ok(ShmSection { handle, capacity })
    }
}

/// Owned Windows anonymous file-mapping section ready for mapping views.
pub(crate) struct ShmSection {
    handle: WinHandle,
    capacity: usize,
}

impl ShmSection {
    pub(crate) fn fd(&self) -> Option<i32> {
        None
    }

    pub(crate) fn handle_decimal(&self) -> String {
        self.handle.decimal()
    }

    pub(crate) fn map_view(&self, len: usize, prot: ShmProt) -> io::Result<ShmView> {
        if len == 0 || len > self.capacity {
            return Err(io::Error::new(
                io::ErrorKind::InvalidInput,
                "invalid shared memory view length",
            ));
        }
        let access = match prot {
            ShmProt::ReadOnly => FILE_MAP_READ,
            ShmProt::ReadWrite => FILE_MAP_WRITE,
        };
        let view = unsafe { MapViewOfFile(self.handle.as_raw(), access, 0, 0, len) };
        if view.Value.is_null() {
            return Err(io::Error::last_os_error());
        }
        Ok(ShmView {
            base: view.Value.cast(),
            len,
            prot,
        })
    }
}

/// RAII `MapViewOfFile` view that calls `UnmapViewOfFile` on drop.
pub(crate) struct ShmView {
    base: *mut u8,
    len: usize,
    prot: ShmProt,
}

impl ShmView {
    #[inline]
    pub(crate) fn as_ptr(&self) -> *mut u8 {
        self.base
    }

    /// Commit a reserved range inside a writable `SEC_RESERVE` view.
    pub(crate) fn commit_range(&self, offset: usize, len: usize) -> io::Result<()> {
        if self.prot != ShmProt::ReadWrite
            || len == 0
            || offset > self.len
            || len > self.len - offset
        {
            return Err(io::Error::new(
                io::ErrorKind::InvalidInput,
                "invalid shared memory commit range",
            ));
        }
        let committed = unsafe {
            VirtualAlloc(
                self.base.add(offset).cast(),
                len,
                MEM_COMMIT,
                PAGE_READWRITE,
            )
        };
        if committed.is_null() {
            return Err(io::Error::last_os_error());
        }
        Ok(())
    }
}

impl Drop for ShmView {
    fn drop(&mut self) {
        unsafe {
            UnmapViewOfFile(MEMORY_MAPPED_VIEW_ADDRESS {
                Value: self.base.cast(),
            });
        }
    }
}

// SAFETY: ShmView owns an OS mapped view whose address range remains valid
// until Drop. Callers enforce atomic/state-machine aliasing invariants.
unsafe impl Send for ShmView {}
unsafe impl Sync for ShmView {}
