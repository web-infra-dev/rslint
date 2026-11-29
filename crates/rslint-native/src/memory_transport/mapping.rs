//! OS handles are local implementation details. The wire carries a descriptor,
//! never a process address or an application-file path. All supported npm targets
//! use the same fixed-slot protocol above this module, backed by `crate::shm`.
// cspell:words READWRITE EFAULT nonoverlapping fstat

use super::{Layout, MemoryMapping};
use crate::shm::{ShmBacking, ShmCommit, ShmProt, ShmSection, ShmView};
use std::io;
use std::sync::atomic::{AtomicU32, Ordering};

unsafe fn publication(control: *mut u8, offset: usize) -> u32 {
    // AtomicU32::from_ptr requires readable and writable memory, even for loads.
    // The separate control view satisfies that contract; byte slices always
    // use the read-only data view.
    AtomicU32::from_ptr(control.add(offset).cast()).load(Ordering::Acquire)
}

/// Created before spawn so Unix children inherit the same anonymous object.
/// Its dimensions and memory views do not exist until Go supplies a layout.
pub(super) struct Backing {
    shm: ShmBacking,
}

impl Backing {
    pub(super) fn new() -> io::Result<Self> {
        Ok(Self {
            shm: ShmBacking::new(c"rslint")?,
        })
    }

    pub(super) fn fd(&self) -> Option<i32> {
        self.shm.fd()
    }

    pub(super) fn configure(self, layout: Layout) -> io::Result<Mapping> {
        // Reserve payload pages on Windows until the Go writer needs a slot.
        // Only the control header is committed up front.
        let section = self
            .shm
            .into_section(layout.capacity, ShmCommit::LazyReserve)?;
        // Request only the header for the writable control view. The OS may
        // round this view up to a host page (for example, 16 KiB on macOS), so
        // never borrow payload bytes through it.
        let control = section.map_view(layout.header_size, ShmProt::ReadWrite)?;
        control.commit_range(0, layout.header_size)?;
        let data = section.map_view(layout.capacity, ShmProt::ReadOnly)?;
        Ok(Mapping {
            data,
            control,
            section,
            layout,
        })
    }
}

pub(super) struct Mapping {
    // Drop views before closing the backing section handle/fd.
    data: ShmView,
    control: ShmView,
    section: ShmSection,
    layout: Layout,
}

impl Mapping {
    pub(super) fn layout(&self) -> Layout {
        self.layout
    }

    pub(super) fn fd(&self) -> Option<i32> {
        self.section.fd()
    }

    pub(super) fn published(&self, slot: usize) -> u32 {
        // The caller bounds slot against the configured count. This control
        // word is never included in an immutable byte slice.
        unsafe { publication(self.control.as_ptr(), self.layout.publication_offset(slot)) }
    }

    #[cfg(test)]
    pub(super) fn publish_for_test(&self, slot: usize, generation: u32) {
        self.write_for_test(slot, generation, &[]);
    }

    #[cfg(any(test, feature = "test-worker-termination"))]
    pub(super) fn write_for_test(&self, slot: usize, generation: u32, bytes: &[u8]) {
        assert!(bytes.len() <= self.layout.slot_size);
        let view = self
            .section
            .map_view(self.layout.capacity, ShmProt::ReadWrite)
            .expect("map writable test view");
        let start = self.layout.header_size + slot * self.layout.slot_size;
        view.commit_range(start, self.layout.slot_size)
            .expect("commit test slot");
        unsafe {
            std::ptr::copy_nonoverlapping(bytes.as_ptr(), view.as_ptr().add(start), bytes.len());
            let word = view
                .as_ptr()
                .add(slot * self.layout.publication_stride)
                .cast();
            AtomicU32::from_ptr(word).store(generation, Ordering::Release);
        }
    }

    pub(super) fn descriptor(&self) -> MemoryMapping {
        #[cfg(unix)]
        {
            MemoryMapping {
                version: self.layout.version,
                fd: self.fd(),
                handle: None,
                process_id: None,
            }
        }
        #[cfg(windows)]
        {
            MemoryMapping {
                version: self.layout.version,
                fd: None,
                handle: Some(self.section.handle_decimal()),
                process_id: Some(std::process::id()),
            }
        }
    }

    pub(super) unsafe fn bytes(&self, offset: usize, length: usize) -> &[u8] {
        debug_assert!(offset <= self.layout.capacity && length <= self.layout.capacity - offset);
        std::slice::from_raw_parts(self.data.as_ptr().add(offset), length)
    }
}

// Ensure `Mapping` stays `Send + Sync` through auto-trait derivation from its
// `ShmView`/`ShmSection` fields without bypassing compiler checks via `unsafe impl`.
const _: fn() = || {
    fn assert_send_sync<T: Send + Sync>() {}
    assert_send_sync::<Mapping>();
};

#[cfg(all(test, unix))]
#[test]
fn control_is_writable_and_data_is_read_only() {
    use std::os::fd::AsRawFd;

    let layout = Layout::new(super::test_configuration()).unwrap();
    let backing = Backing::new().unwrap();
    let mut stat: libc::stat = unsafe { std::mem::zeroed() };
    assert_eq!(unsafe { libc::fstat(backing.fd().unwrap(), &mut stat) }, 0);
    assert_eq!(stat.st_size, 0);
    let mapping = backing.configure(layout).unwrap();
    let zero = std::fs::File::open("/dev/zero").unwrap();
    mapping.publish_for_test(0, 1);
    assert_eq!(mapping.published(0), 1);
    // Kernel writes report inaccessible destinations as EFAULT instead of
    // deliberately crashing the test process with a direct write.
    assert_eq!(
        unsafe { libc::read(zero.as_raw_fd(), mapping.control.as_ptr().cast(), 4) },
        4,
    );
    assert_eq!(mapping.published(0), 0);
    let result = unsafe {
        libc::read(
            zero.as_raw_fd(),
            mapping.data.as_ptr().add(layout.header_size).cast(),
            1,
        )
    };
    let error = io::Error::last_os_error();
    assert_eq!(result, -1);
    assert_eq!(error.raw_os_error(), Some(libc::EFAULT));
}

#[cfg(all(test, windows))]
#[test]
fn payload_is_committed_only_when_published() {
    use windows_sys::Win32::System::Memory::{
        VirtualQuery, MEMORY_BASIC_INFORMATION, MEM_COMMIT, MEM_RESERVE, PAGE_READONLY,
        PAGE_READWRITE,
    };

    let layout = Layout::new(super::test_configuration()).unwrap();
    let mapping = Backing::new().unwrap().configure(layout).unwrap();
    let page = |base: *mut u8, offset: usize| {
        let mut info = MEMORY_BASIC_INFORMATION::default();
        assert_ne!(
            unsafe {
                VirtualQuery(
                    base.add(offset).cast(),
                    &mut info,
                    std::mem::size_of::<MEMORY_BASIC_INFORMATION>(),
                )
            },
            0,
        );
        info
    };
    assert_eq!(page(mapping.control.as_ptr(), 0).State, MEM_COMMIT);
    assert_eq!(page(mapping.control.as_ptr(), 0).Protect, PAGE_READWRITE);
    assert_eq!(page(mapping.data.as_ptr(), 0).State, MEM_COMMIT);
    assert_eq!(page(mapping.data.as_ptr(), 0).Protect, PAGE_READONLY);
    // Query inside the payload, away from any rounding of the control page.
    let first = layout.header_size + layout.slot_size / 2;
    let second = first + layout.slot_size;
    assert_eq!(page(mapping.data.as_ptr(), first).State, MEM_RESERVE);
    assert_eq!(page(mapping.data.as_ptr(), second).State, MEM_RESERVE);

    mapping.publish_for_test(0, 1);

    assert_eq!(page(mapping.control.as_ptr(), 0).Protect, PAGE_READWRITE);
    assert_eq!(page(mapping.data.as_ptr(), first).State, MEM_COMMIT);
    assert_eq!(page(mapping.data.as_ptr(), first).Protect, PAGE_READONLY);
    assert_eq!(page(mapping.data.as_ptr(), second).State, MEM_RESERVE);
    assert_eq!(mapping.published(0), 1);
}
