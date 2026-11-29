//! Low-level cross-platform anonymous shared-memory primitives shared by both
//! `memory_transport` (unidirectional large attachments) and `rpc_transport`
//! (per-worker synchronous binary RPC slots).
//!
//! Upper-layer transports own protocol layout, atomic state machines, aliasing
//! invariants, and OS wakeups; this module owns only OS handle creation,
//! sizing/sealing, mapping views, and deterministic RAII cleanup.
// cspell:words wakeups RAII READWRITE nonoverlapping

#[cfg(unix)]
#[path = "shm/unix.rs"]
pub(crate) mod unix;

#[cfg(windows)]
#[path = "shm/windows.rs"]
pub(crate) mod windows;

#[cfg(unix)]
use unix as imp;
#[cfg(windows)]
use windows as imp;

/// Memory protection requested for a mapped shared-memory view.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub(crate) enum ShmProt {
    ReadOnly,
    ReadWrite,
}

/// Backing commit strategy when creating a shared-memory section.
///
/// On Unix, anonymous memory objects are demand-paged regardless of mode.
/// On Windows, `LazyReserve` maps with `SEC_RESERVE` so large attachment arenas
/// do not charge the pagefile for unused slots, whereas `Eager` uses plain
/// `PAGE_READWRITE` (implicit `SEC_COMMIT`) so bidirectional RPC slots are
/// immediately accessible without `VirtualAlloc` coordination.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub(crate) enum ShmCommit {
    Eager,
    LazyReserve,
}

pub(crate) use imp::{ShmBacking, ShmSection, ShmView};

#[cfg(test)]
mod tests {
    use super::*;
    use std::ptr;

    #[test]
    fn round_trips_bytes_between_read_write_and_read_only_views() {
        let backing = ShmBacking::new(c"rstest").unwrap();
        let section = backing.into_section(4096, ShmCommit::Eager).unwrap();
        let writer = section.map_view(4096, ShmProt::ReadWrite).unwrap();
        let reader = section.map_view(4096, ShmProt::ReadOnly).unwrap();

        let payload = b"unified-shm-primitives";
        unsafe {
            ptr::copy_nonoverlapping(payload.as_ptr(), writer.as_ptr().add(64), payload.len());
            let observed = std::slice::from_raw_parts(reader.as_ptr().add(64), payload.len());
            assert_eq!(observed, payload);
        }
    }

    #[test]
    fn rejects_invalid_capacities_and_out_of_bounds_views() {
        let backing = ShmBacking::new(c"rstest").unwrap();
        assert!(backing.into_section(0, ShmCommit::Eager).is_err());

        let backing = ShmBacking::new(c"rstest").unwrap();
        assert!(backing
            .into_section((isize::MAX as usize) + 1, ShmCommit::Eager)
            .is_err());

        let backing = ShmBacking::new(c"rstest").unwrap();
        let section = backing.into_section(4096, ShmCommit::Eager).unwrap();
        assert!(section.map_view(0, ShmProt::ReadOnly).is_err());
        assert!(section.map_view(8192, ShmProt::ReadOnly).is_err());
    }

    #[test]
    fn commit_range_validates_protection_and_bounds() {
        let backing = ShmBacking::new(c"rstest").unwrap();
        let section = backing.into_section(8192, ShmCommit::LazyReserve).unwrap();
        let rw = section.map_view(8192, ShmProt::ReadWrite).unwrap();
        let ro = section.map_view(8192, ShmProt::ReadOnly).unwrap();

        assert!(rw.commit_range(0, 4096).is_ok());
        assert!(rw.commit_range(4096, 4096).is_ok());
        assert!(rw.commit_range(0, 0).is_err());
        assert!(rw.commit_range(4096, 4097).is_err());
        assert!(rw.commit_range(8193, 1).is_err());
        assert!(ro.commit_range(0, 4096).is_err());
    }
}
