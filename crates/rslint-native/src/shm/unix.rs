//! Unix (Linux/macOS) anonymous shared-memory backing, sealing, and `mmap` views.
// cspell:words munmap syscall memfd CLOEXEC CREAT RDWR fcntl SETFD ftruncate PSHMNAMLEN fstat EEXIST RAII

use super::{ShmCommit, ShmProt};
use std::ffi::CStr;
use std::io;
use std::os::fd::{AsRawFd, FromRawFd, OwnedFd};
use std::ptr;

/// Mark a file descriptor close-on-exec so unrelated child processes never
/// inherit internal transport descriptors.
pub(crate) fn set_cloexec(fd: libc::c_int) -> io::Result<()> {
    if unsafe { libc::fcntl(fd, libc::F_SETFD, libc::FD_CLOEXEC) } < 0 {
        return Err(io::Error::last_os_error());
    }
    Ok(())
}

#[cfg(target_os = "linux")]
fn create_shm_fd(name: &'static CStr) -> io::Result<OwnedFd> {
    let raw = unsafe {
        libc::syscall(
            libc::SYS_memfd_create,
            name.as_ptr(),
            libc::MFD_CLOEXEC | libc::MFD_ALLOW_SEALING,
        ) as i32
    };
    if raw < 0 {
        return Err(io::Error::last_os_error());
    }
    let fd = unsafe { OwnedFd::from_raw_fd(raw) };
    set_cloexec(fd.as_raw_fd())?;
    Ok(fd)
}

#[cfg(not(target_os = "linux"))]
fn create_shm_fd(name: &'static CStr) -> io::Result<OwnedFd> {
    use std::ffi::CString;
    use std::sync::atomic::{AtomicU32, Ordering};
    static NEXT: AtomicU32 = AtomicU32::new(0);
    const MAX_EEXIST_ATTEMPTS: usize = 16;

    let prefix = name.to_str().map_err(|error| {
        io::Error::new(
            io::ErrorKind::InvalidInput,
            format!("non-UTF-8 shm prefix: {error}"),
        )
    })?;
    let pid = std::process::id();
    for _ in 0..MAX_EEXIST_ATTEMPTS {
        // Keep well below macOS PSHMNAMLEN (31 bytes).
        let shm_name = CString::new(format!(
            "/{}-{}-{}",
            prefix,
            pid,
            NEXT.fetch_add(1, Ordering::Relaxed)
        ))
        .map_err(|error| io::Error::new(io::ErrorKind::InvalidInput, error))?;
        let raw = unsafe {
            libc::shm_open(
                shm_name.as_ptr(),
                libc::O_CREAT | libc::O_EXCL | libc::O_RDWR,
                0o600,
            )
        };
        if raw < 0 {
            let error = io::Error::last_os_error();
            if error.raw_os_error() == Some(libc::EEXIST) {
                continue;
            }
            return Err(error);
        }
        // Wrap immediately so an unlink or fcntl failure still closes the fd.
        let fd = unsafe { OwnedFd::from_raw_fd(raw) };
        if unsafe { libc::shm_unlink(shm_name.as_ptr()) } != 0 {
            return Err(io::Error::last_os_error());
        }
        set_cloexec(fd.as_raw_fd())?;
        return Ok(fd);
    }
    Err(io::Error::from_raw_os_error(libc::EEXIST))
}

/// Pre-spawn anonymous shared-memory backing (zero bytes allocated until
/// `into_section()` sizes and seals it).
pub(crate) struct ShmBacking {
    fd: OwnedFd,
}

impl ShmBacking {
    pub(crate) fn new(name: &'static CStr) -> io::Result<Self> {
        Ok(Self {
            fd: create_shm_fd(name)?,
        })
    }

    pub(crate) fn fd(&self) -> Option<i32> {
        Some(self.fd.as_raw_fd())
    }

    pub(crate) fn into_section(
        self,
        capacity: usize,
        _commit: ShmCommit,
    ) -> io::Result<ShmSection> {
        if capacity == 0 || capacity > isize::MAX as usize {
            return Err(io::Error::new(
                io::ErrorKind::InvalidInput,
                "invalid shared memory capacity",
            ));
        }
        let raw = self.fd.as_raw_fd();
        let length = libc::off_t::try_from(capacity)
            .map_err(|error| io::Error::new(io::ErrorKind::InvalidInput, error))?;
        if unsafe { libc::ftruncate(raw, length) } != 0 {
            return Err(io::Error::last_os_error());
        }
        #[cfg(target_os = "linux")]
        if unsafe {
            libc::fcntl(
                raw,
                libc::F_ADD_SEALS,
                libc::F_SEAL_GROW | libc::F_SEAL_SHRINK | libc::F_SEAL_SEAL,
            )
        } < 0
        {
            return Err(io::Error::last_os_error());
        }
        Ok(ShmSection {
            fd: self.fd,
            capacity,
        })
    }
}

/// Sized, sealed anonymous shared-memory object ready for creating `mmap` views.
pub(crate) struct ShmSection {
    fd: OwnedFd,
    capacity: usize,
}

impl ShmSection {
    pub(crate) fn fd(&self) -> Option<i32> {
        Some(self.fd.as_raw_fd())
    }

    pub(crate) fn map_view(&self, len: usize, prot: ShmProt) -> io::Result<ShmView> {
        if len == 0 || len > self.capacity {
            return Err(io::Error::new(
                io::ErrorKind::InvalidInput,
                "invalid shared memory view length",
            ));
        }
        let flags = match prot {
            ShmProt::ReadOnly => libc::PROT_READ,
            ShmProt::ReadWrite => libc::PROT_READ | libc::PROT_WRITE,
        };
        let ptr = unsafe {
            libc::mmap(
                ptr::null_mut(),
                len,
                flags,
                libc::MAP_SHARED,
                self.fd.as_raw_fd(),
                0,
            )
        };
        if ptr == libc::MAP_FAILED {
            return Err(io::Error::last_os_error());
        }
        Ok(ShmView {
            base: ptr.cast(),
            len,
            prot,
        })
    }
}

/// RAII `mmap` view that calls `munmap` on drop.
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

    /// Validate range and protection symmetrically with Windows `commit_range`.
    /// Unix anonymous mappings are demand-paged by the kernel, so no syscall is needed.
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
        Ok(())
    }
}

impl Drop for ShmView {
    fn drop(&mut self) {
        unsafe {
            libc::munmap(self.base.cast(), self.len);
        }
    }
}

// SAFETY: ShmView owns an OS mapping whose address range remains valid until
// Drop. Callers enforce atomic/state-machine aliasing invariants for reads and
// writes through `as_ptr()`.
unsafe impl Send for ShmView {}
unsafe impl Sync for ShmView {}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn backing_starts_zero_sized_before_into_section() {
        let backing = ShmBacking::new(c"rstest").unwrap();
        let mut stat: libc::stat = unsafe { std::mem::zeroed() };
        assert_eq!(unsafe { libc::fstat(backing.fd().unwrap(), &mut stat) }, 0);
        assert_eq!(stat.st_size, 0);
        let section = backing.into_section(4096, ShmCommit::LazyReserve).unwrap();
        assert_eq!(unsafe { libc::fstat(section.fd().unwrap(), &mut stat) }, 0);
        assert!(stat.st_size >= 4096);
    }
}
