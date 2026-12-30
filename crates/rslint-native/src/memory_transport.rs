//! Task-independent shared byte storage. The Go peer is the sole writer and
//! publishes immutable batches before IPC registers a reader capability.
//! One lease pins every batch of a request. Reuse is acknowledged only after
//! revocation proves all native readers have returned.

// cspell:words typedarray arraybuffer

mod mapping;

use napi::{Env, Error, JsValue, Result, Unknown};
use napi_derive::napi;
use std::collections::{HashMap, HashSet};
use std::ops::Range;
use std::sync::{
    atomic::{AtomicU32, Ordering},
    Arc, OnceLock, RwLock,
};

use crate::NativeResult;

// Native addon statics are shared by Node's worker isolates. An Arc pins both
// the immutable batch contents and their mapping across revocation and shutdown.
static READERS: OnceLock<RwLock<HashMap<u32, Arc<Lease>>>> = OnceLock::new();
static NEXT_LEASE: AtomicU32 = AtomicU32::new(1);

fn readers() -> &'static RwLock<HashMap<u32, Arc<Lease>>> {
    READERS.get_or_init(|| RwLock::new(HashMap::new()))
}

fn invalid() -> Error {
    Error::from_reason("invalid or expired shared bytes")
}

/// Selected by the Go peer for this session, before either side maps bytes.
#[napi(object)]
#[derive(Clone, Copy)]
pub struct MemoryConfiguration {
    pub version: u32,
    pub slot_count: u32,
    pub slot_size: u32,
    pub header_size: u32,
    pub publication_stride: u32,
}

#[napi(object)]
pub struct MemoryMapping {
    pub version: u32,
    pub fd: Option<i32>,
    pub handle: Option<String>,
    pub process_id: Option<u32>,
}

#[napi(object)]
#[derive(Clone, Copy)]
pub struct MemoryBatch {
    pub slot: u32,
    pub generation: u32,
    pub length: u32,
}

// SharedBytes uses u32 offsets/lengths even when the host can map more bytes.
fn logical_length(batches: &[MemoryBatch]) -> Result<u32> {
    batches.iter().try_fold(0u32, |length, batch| {
        length.checked_add(batch.length).ok_or_else(invalid)
    })
}

/// Checked once before reserving views. Only the v1 atomic word representation
/// is fixed by the reader algorithm; every layout dimension comes from Go.
#[derive(Clone, Copy)]
struct Layout {
    version: u32,
    slot_count: usize,
    slot_size: usize,
    header_size: usize,
    publication_stride: usize,
    capacity: usize,
}

impl Layout {
    fn new(config: MemoryConfiguration) -> Result<Self> {
        let invalid = || Error::from_reason("invalid shared memory configuration");
        let slot_count = usize::try_from(config.slot_count).map_err(|_| invalid())?;
        let slot_size = usize::try_from(config.slot_size).map_err(|_| invalid())?;
        let header_size = usize::try_from(config.header_size).map_err(|_| invalid())?;
        let publication_stride =
            usize::try_from(config.publication_stride).map_err(|_| invalid())?;
        let alignment = std::mem::align_of::<AtomicU32>();
        if config.version != 1
            || slot_count == 0
            || slot_size == 0
            || publication_stride < std::mem::size_of::<AtomicU32>()
            || publication_stride % alignment != 0
        {
            return Err(invalid());
        }
        let controls = slot_count
            .checked_mul(publication_stride)
            .ok_or_else(invalid)?;
        let capacity = slot_count
            .checked_mul(slot_size)
            .and_then(|payload| header_size.checked_add(payload))
            .filter(|capacity| *capacity <= isize::MAX as usize)
            .ok_or_else(invalid)?;
        if header_size < controls {
            return Err(invalid());
        }
        Ok(Self {
            version: config.version,
            slot_count,
            slot_size,
            header_size,
            publication_stride,
            capacity,
        })
    }

    fn slot_start(self, slot: usize) -> usize {
        debug_assert!(slot < self.slot_count);
        self.header_size + slot * self.slot_size
    }

    fn publication_offset(self, slot: usize) -> usize {
        debug_assert!(slot < self.slot_count);
        slot * self.publication_stride
    }
}

struct Region {
    start: usize,
    offset: usize,
    length: usize,
}

struct Lease {
    mapping: Arc<mapping::Mapping>,
    regions: Vec<Region>,
    length: usize,
}

impl Lease {
    fn range(&self, offset: u32, length: u32) -> Result<Range<usize>> {
        let offset = offset as usize;
        let length = length as usize;
        if offset > self.length || length > self.length - offset {
            return Err(invalid());
        }
        Ok(offset..offset + length)
    }

    fn chunks(&self, range: Range<usize>) -> impl Iterator<Item = &[u8]> {
        self.regions.iter().filter_map(move |region| {
            let start = range.start.max(region.offset);
            let end = range.end.min(region.offset + region.length);
            if start >= end {
                return None;
            }
            // SAFETY: registration validates every published region. The lease
            // prevents successful reuse acknowledgement while any of its bytes
            // are borrowed. Never borrow the whole arena: Go may write other slots.
            Some(unsafe {
                self.mapping
                    .bytes(region.start + start - region.offset, end - start)
            })
        })
    }

    /// The range is validated before the destination is allocated. Each byte is
    /// copied once, including cross-batch ranges; no temporary assembly is needed.
    fn copy_into(&self, range: Range<usize>, mut destination: &mut [u8]) {
        debug_assert_eq!(range.len(), destination.len());
        for chunk in self.chunks(range) {
            let (head, tail) = destination.split_at_mut(chunk.len());
            head.copy_from_slice(chunk);
            destination = tail;
        }
        debug_assert!(destination.is_empty());
    }
}

#[derive(Default)]
struct Slot {
    generation: u32,
    lease: u32,
}

/// Owned by one IPC session. Failure to create or configure this optional store
/// leaves transport policy free to carry the same complete bytes inline.
#[napi]
pub struct MemoryArena {
    backing: Option<mapping::Backing>,
    mapping: Option<Arc<mapping::Mapping>>,
    // Advertised slot count alone must not cause proportional heap allocation.
    slots: HashMap<u32, Slot>,
    // Revoked capabilities cannot acquire new readers. Keep their ownership
    // until the last existing reader returns, then allow a release retry.
    revoked: HashMap<u32, Arc<Lease>>,
}

#[napi]
impl MemoryArena {
    #[napi(constructor)]
    pub fn new() -> Result<Self> {
        let backing =
            mapping::Backing::new().map_err(|error| Error::from_reason(error.to_string()))?;
        Ok(Self {
            backing: Some(backing),
            mapping: None,
            slots: HashMap::new(),
            revoked: HashMap::new(),
        })
    }

    /// Unix inherits this empty backing when Go starts; Windows needs no handle
    /// until the peer supplies the runtime dimensions.
    #[napi]
    pub fn fd(&self) -> Option<i32> {
        self.backing
            .as_ref()
            .and_then(mapping::Backing::fd)
            .or_else(|| self.mapping.as_ref().and_then(|mapping| mapping.fd()))
    }

    /// One attempt per arena, including failures: configuration can resize or
    /// seal the backing even when a later step fails.
    #[napi]
    pub fn configure(&mut self, config: MemoryConfiguration) -> Result<()> {
        let backing = self.backing.take().ok_or_else(invalid)?;
        let layout = Layout::new(config)?;
        let mapping = backing
            .configure(layout)
            .map_err(|error| Error::from_reason(error.to_string()))?;
        self.mapping = Some(Arc::new(mapping));
        Ok(())
    }

    #[napi]
    pub fn descriptor(&self) -> Result<MemoryMapping> {
        Ok(self.mapping.as_ref().ok_or_else(invalid)?.descriptor())
    }

    /// Register all batches atomically as one ordered logical byte space. No
    /// slot state or capability is published until every batch has been checked.
    #[napi]
    pub fn register(&mut self, batches: Vec<MemoryBatch>) -> Result<u32> {
        let mapping = self.mapping.as_ref().ok_or_else(invalid)?;
        let layout = mapping.layout();
        if batches.is_empty() || batches.len() > layout.slot_count {
            return Err(invalid());
        }
        let length = logical_length(&batches)?;
        // Fast path: Go's memory pool uses <= 64 slots, so a u64 bitmask avoids
        // per-registration HashSet allocation; fall back lazily for slot >= 64.
        let mut seen_mask: u64 = 0;
        let mut seen_overflow: Option<HashSet<u32>> = None;
        let mut regions = Vec::new();
        regions
            .try_reserve_exact(batches.len())
            .map_err(|_| invalid())?;
        let mut offset = 0usize;
        for batch in &batches {
            if batch.slot as usize >= layout.slot_count
                || batch.length as usize > layout.slot_size
                || batch.generation == 0
            {
                return Err(invalid());
            }
            if batch.slot < 64 {
                let bit = 1u64 << batch.slot;
                if seen_mask & bit != 0 {
                    return Err(invalid());
                }
                seen_mask |= bit;
            } else {
                let seen = seen_overflow.get_or_insert_with(HashSet::new);
                seen.try_reserve(1).map_err(|_| invalid())?;
                if !seen.insert(batch.slot) {
                    return Err(invalid());
                }
            }
            if self
                .slots
                .get(&batch.slot)
                .is_some_and(|entry| entry.lease != 0 || batch.generation <= entry.generation)
            {
                return Err(invalid());
            }
            regions.push(Region {
                start: layout.slot_start(batch.slot as usize),
                offset,
                length: batch.length as usize,
            });
            offset += batch.length as usize;
        }
        debug_assert_eq!(offset, length as usize);
        for batch in &batches {
            // Pair with Go's release publication. Empty batches carry no bytes
            // whose visibility needs to be acquired.
            if batch.length != 0 && mapping.published(batch.slot as usize) != batch.generation {
                return Err(invalid());
            }
        }
        self.slots
            .try_reserve(batches.len())
            .map_err(|_| invalid())?;
        let id = {
            let mut registry = readers().write().map_err(|_| invalid())?;
            registry.try_reserve(1).map_err(|_| invalid())?;
            // Never wrap and accidentally validate a capability from an old session.
            let id = NEXT_LEASE
                .fetch_update(Ordering::Relaxed, Ordering::Relaxed, |id| id.checked_add(1))
                .map_err(|_| invalid())?;
            registry.insert(
                id,
                Arc::new(Lease {
                    mapping: Arc::clone(mapping),
                    regions,
                    length: length as usize,
                }),
            );
            id
        };
        for batch in batches {
            let entry = self.slots.entry(batch.slot).or_default();
            entry.generation = batch.generation;
            entry.lease = id;
        }
        Ok(id)
    }

    /// Revoke new reads immediately. False means an existing reader still pins
    /// the whole lease (or the lease is unknown); retry after readers return.
    /// Only true authorizes reuse, and each lease can succeed exactly once.
    #[napi]
    pub fn release(&mut self, lease: u32) -> bool {
        if lease == 0 || !self.slots.values().any(|slot| slot.lease == lease) {
            return false;
        }
        let reader = self.revoked.remove(&lease).or_else(|| {
            readers()
                .write()
                .unwrap_or_else(|error| error.into_inner())
                .remove(&lease)
        });
        let Some(reader) = reader else {
            return false;
        };
        if let Err(reader) = Arc::try_unwrap(reader) {
            self.revoked.insert(lease, reader);
            return false;
        }
        for slot in self.slots.values_mut().filter(|slot| slot.lease == lease) {
            slot.lease = 0;
        }
        true
    }

    #[napi]
    pub fn close(&mut self) {
        if self.slots.values().any(|slot| slot.lease != 0) {
            let mut registry = readers().write().unwrap_or_else(|error| error.into_inner());
            for slot in self.slots.values() {
                if slot.lease != 0 {
                    registry.remove(&slot.lease);
                }
            }
        }
        self.slots.clear();
        self.revoked.clear();
        self.mapping = None;
        self.backing = None;
    }
}

impl Drop for MemoryArena {
    fn drop(&mut self) {
        self.close();
    }
}

#[cfg(feature = "test-worker-termination")]
impl MemoryArena {
    /// Test-only writer used by parser lifecycle fixtures; not a native export.
    pub(crate) fn publish_for_test(
        &self,
        slot: usize,
        generation: u32,
        bytes: &[u8],
    ) -> Result<()> {
        let mapping = self.mapping.as_ref().ok_or_else(invalid)?;
        if slot >= mapping.layout().slot_count || bytes.len() > mapping.layout().slot_size {
            return Err(invalid());
        }
        mapping.write_for_test(slot, generation, bytes);
        Ok(())
    }
}

#[napi(object)]
pub struct SharedBytes {
    pub lease: u32,
    pub offset: u32,
    pub length: u32,
}

fn acquire(bytes: &SharedBytes) -> Result<Arc<Lease>> {
    readers()
        .read()
        .map_err(|_| invalid())?
        .get(&bytes.lease)
        .cloned()
        .ok_or_else(invalid)
}

fn copy_shared_bytes_into(bytes: &SharedBytes, destination: &mut [u8]) -> Result<i64> {
    let lease = acquire(bytes)?;
    let range = lease.range(bytes.offset, bytes.length)?;
    let required = range.len();
    if destination.len() < required {
        return Ok(-(required as i64));
    }
    if !range.is_empty() {
        let output = &mut destination[..required];
        #[cfg(feature = "test-worker-termination")]
        crate::reader_worker_test::before_read(bytes.lease);
        lease.copy_into(range, output);
        #[cfg(feature = "test-worker-termination")]
        crate::reader_worker_test::after_read(bytes.lease, output);
    }
    Ok(required as i64)
}

/// Extract raw writable pointer and byte length from a `Uint8Array` backed by
/// a non-shared `ArrayBuffer`. Rejecting `SharedArrayBuffer` guarantees
/// exclusive single-isolate access for the duration of the synchronous N-API
/// call so `&mut [u8]` is sound.
unsafe fn uint8_array_mut_raw(
    env: napi::sys::napi_env,
    value: napi::sys::napi_value,
) -> Result<(*mut u8, usize)> {
    let mut ty = napi::sys::TypedarrayType::uint8_array;
    let mut len: usize = 0;
    let mut data = std::ptr::null_mut();
    let mut ab = std::ptr::null_mut();
    let mut byte_offset: usize = 0;
    napi::check_status!(
        napi::sys::napi_get_typedarray_info(
            env,
            value,
            &mut ty,
            &mut len,
            &mut data,
            &mut ab,
            &mut byte_offset,
        ),
        "expected Uint8Array destination buffer"
    )?;
    if ty != napi::sys::TypedarrayType::uint8_array {
        return Err(Error::from_reason(
            "destination buffer must be a Uint8Array",
        ));
    }
    let mut is_ab = false;
    napi::check_status!(
        napi::sys::napi_is_arraybuffer(env, ab, &mut is_ab),
        "failed to inspect destination buffer backing storage"
    )?;
    if !is_ab {
        return Err(Error::from_reason(
            "destination buffer must be backed by an ArrayBuffer",
        ));
    }
    Ok((data.cast::<u8>(), len))
}

/// Copy shared bytes directly into a caller-provided `Uint8Array` scratch
/// buffer backed by a non-shared `ArrayBuffer`.
///
/// Returns `>= 0` (exact bytes written, including `0` for empty payloads) when
/// `target.byteLength >= bytes.length`, or `-requiredLength` (`< 0`) without
/// writing any bytes when `target` is too small. Invalid/revoked leases and
/// out-of-bounds ranges return the same error as `read_bytes` even if `target`
/// is undersized.
#[napi(catch_unwind, ts_return_type = "number")]
pub fn read_bytes_into<'a>(
    env: &'a Env,
    bytes: SharedBytes,
    target: Unknown<'a>,
) -> NativeResult<i64> {
    NativeResult((|| {
        let (dst_ptr, dst_len) = unsafe { uint8_array_mut_raw(env.raw(), target.raw()) }?;
        let destination = if dst_len == 0 {
            &mut []
        } else {
            if dst_ptr.is_null() {
                return Err(Error::from_reason("missing destination byte buffer"));
            }
            // SAFETY: `uint8_array_mut_raw` validated `target` is a `Uint8Array`
            // backed by a non-shared `ArrayBuffer` rooted by V8 for this
            // synchronous N-API call, with `dst_len` writable bytes at `dst_ptr`.
            unsafe { std::slice::from_raw_parts_mut(dst_ptr, dst_len) }
        };
        copy_shared_bytes_into(&bytes, destination)
    })())
}

/// Return independent, writable Node memory. Never expose read-only mapped
/// pages as a Buffer or rely on JavaScript to honor Rust's immutable borrows.
#[napi(catch_unwind, ts_return_type = "Buffer")]
pub fn read_bytes(env: &Env, bytes: SharedBytes) -> NativeResult<Unknown<'_>> {
    NativeResult((|| {
        let lease = acquire(&bytes)?;
        let range = lease.range(bytes.offset, bytes.length)?;
        let mut value = std::ptr::null_mut();
        let mut destination = std::ptr::null_mut();
        // Node owns the allocation from this point. Unlike external Vec-backed
        // buffers, failure/worker termination cannot strand a Rust finalizer.
        napi::check_status!(
            unsafe {
                napi::sys::napi_create_buffer(env.raw(), range.len(), &mut destination, &mut value)
            },
            "failed to allocate byte buffer"
        )?;
        if !range.is_empty() {
            if destination.is_null() {
                return Err(Error::from_reason("missing allocated byte buffer"));
            }
            // SAFETY: successful napi_create_buffer supplies range.len() writable
            // bytes owned by this env. The value has not been exposed to JS, so
            // no user code can observe a partially copied buffer or mutate it.
            let output =
                unsafe { std::slice::from_raw_parts_mut(destination.cast::<u8>(), range.len()) };
            #[cfg(feature = "test-worker-termination")]
            crate::reader_worker_test::before_read(bytes.lease);
            lease.copy_into(range, output);
            #[cfg(feature = "test-worker-termination")]
            crate::reader_worker_test::after_read(bytes.lease, output);
        }
        // SAFETY: creation succeeded in this env. Returning the existing value
        // requires no further N-API calls; NativeResult preserves pending errors.
        Ok(unsafe { Unknown::from_raw_unchecked(env.raw(), value) })
    })())
}

#[cfg(test)]
fn test_configuration() -> MemoryConfiguration {
    MemoryConfiguration {
        version: 1,
        slot_count: 3,
        slot_size: 32 * 1024 + 3,
        header_size: 8 * 1024 + 1,
        publication_stride: 16,
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn batch(slot: u32, generation: u32, length: u32) -> MemoryBatch {
        MemoryBatch {
            slot,
            generation,
            length,
        }
    }

    fn configured_arena() -> MemoryArena {
        let mut arena = MemoryArena::new().unwrap();
        arena.configure(test_configuration()).unwrap();
        arena
    }

    fn read(lease: u32, offset: u32, length: u32) -> Result<Vec<u8>> {
        let lease = acquire(&SharedBytes {
            lease,
            offset,
            length,
        })?;
        let range = lease.range(offset, length)?;
        let mut bytes = vec![0; range.len()];
        lease.copy_into(range, &mut bytes);
        Ok(bytes)
    }

    #[test]
    fn requires_one_configuration_before_reading() {
        let mut arena = MemoryArena::new().unwrap();
        let fd = arena.fd();
        #[cfg(unix)]
        assert!(fd.is_some());
        #[cfg(windows)]
        assert!(fd.is_none());
        assert!(arena.descriptor().is_err());
        assert!(arena.register(vec![batch(0, 1, 0)]).is_err());

        let config = test_configuration();
        arena.configure(config).unwrap();
        assert_eq!(arena.fd(), fd);
        assert_eq!(arena.descriptor().unwrap().version, config.version);
        assert!(arena.slots.is_empty());
        let lease = arena.register(vec![batch(0, 1, 0)]).unwrap();
        assert!(arena.configure(config).is_err());
        assert!(arena.release(lease));
    }

    #[test]
    fn close_before_configuration_disposes_backing() {
        let mut arena = MemoryArena::new().unwrap();
        arena.close();
        arena.close();
        assert!(arena.fd().is_none());
        assert!(arena.descriptor().is_err());
        assert!(arena.configure(test_configuration()).is_err());
        assert!(arena.register(vec![batch(0, 1, 0)]).is_err());
    }

    #[test]
    fn rejects_invalid_layouts_without_allowing_reconfiguration() {
        let valid = test_configuration();
        for config in [
            MemoryConfiguration {
                version: 0,
                ..valid
            },
            MemoryConfiguration {
                version: 2,
                ..valid
            },
            MemoryConfiguration {
                slot_count: 0,
                ..valid
            },
            MemoryConfiguration {
                slot_size: 0,
                ..valid
            },
            MemoryConfiguration {
                header_size: 0,
                ..valid
            },
            MemoryConfiguration {
                header_size: 4,
                ..valid
            },
            MemoryConfiguration {
                publication_stride: 0,
                ..valid
            },
            MemoryConfiguration {
                publication_stride: 2,
                ..valid
            },
            MemoryConfiguration {
                publication_stride: 6,
                ..valid
            },
            MemoryConfiguration {
                slot_count: u32::MAX,
                slot_size: u32::MAX - 3,
                header_size: u32::MAX - 3,
                publication_stride: 4,
                ..valid
            },
        ] {
            let mut arena = MemoryArena::new().unwrap();
            assert!(arena.configure(config).is_err());
            assert!(arena.fd().is_none());
            assert!(arena.descriptor().is_err());
            assert!(arena.configure(valid).is_err());
            assert!(arena.slots.is_empty());
        }
    }

    #[test]
    fn slot_state_is_allocated_only_for_registered_slots() {
        let config = MemoryConfiguration {
            slot_count: 1_000_000,
            slot_size: 4,
            header_size: 4_000_000,
            publication_stride: 4,
            ..test_configuration()
        };
        let mut arena = MemoryArena::new().unwrap();
        arena.configure(config).unwrap();
        assert!(arena.slots.is_empty());
        let lease = arena
            .register(vec![batch(config.slot_count - 1, 1, 0)])
            .unwrap();
        assert_eq!(arena.slots.len(), 1);
        assert!(arena.release(lease));
    }

    #[test]
    fn rejects_invalid_and_replayed_leases() {
        let mut arena = configured_arena();
        let config = test_configuration();
        assert!(arena
            .register(vec![batch(config.slot_count, 1, 1)])
            .is_err());
        assert!(arena.register(vec![batch(0, 0, 1)]).is_err());
        assert!(arena
            .register(vec![batch(0, 1, config.slot_size + 1)])
            .is_err());
        assert!(arena.register(vec![batch(0, 1, 8)]).is_err()); // no producer publication
        arena.mapping.as_ref().unwrap().publish_for_test(0, 1);
        let id = arena.register(vec![batch(0, 1, 8)]).unwrap();
        assert!(arena.register(vec![batch(0, 2, 8)]).is_err());
        assert_eq!(read(id, 8, 0).unwrap(), b"");
        assert!(read(id, 8, 1).is_err());
        assert!(read(id, u32::MAX, u32::MAX).is_err());
        assert!(arena.release(id));
        assert!(!arena.release(id));
        assert!(!readers().read().unwrap().contains_key(&id));
        assert!(arena.register(vec![batch(0, 1, 8)]).is_err());
        arena.mapping.as_ref().unwrap().publish_for_test(0, 2);
        let next = arena.register(vec![batch(0, 2, 8)]).unwrap();
        assert_ne!(id, next);
        assert!(!arena.release(id));
        assert!(arena.release(next));
    }

    #[test]
    fn arenas_cannot_revoke_each_others_bytes() {
        let mut first = configured_arena();
        let mut second = configured_arena();
        let one = first.register(vec![batch(0, 1, 0)]).unwrap();
        let two = second.register(vec![batch(0, 1, 0)]).unwrap();
        assert_ne!(one, two);
        assert!(!first.release(two));
        first.close();
        assert!(!readers().read().unwrap().contains_key(&one));
        assert!(second.release(two));
    }

    #[test]
    fn non_default_layout_bounds_the_last_slot() {
        let mut arena = configured_arena();
        let config = test_configuration();
        let slot = config.slot_count - 1;
        let mapping = arena.mapping.as_ref().unwrap();
        let mut source = vec![0; config.slot_size as usize];
        source[0] = 17;
        source[config.slot_size as usize - 1] = 29;
        mapping.write_for_test(slot as usize, 1, &source);
        assert_eq!(mapping.published(slot as usize), 1);
        assert_eq!(mapping.published(0), 0);
        let lease = arena
            .register(vec![batch(slot, 1, config.slot_size)])
            .unwrap();
        assert_eq!(read(lease, 0, config.slot_size).unwrap(), source);
        assert_eq!(read(lease, config.slot_size - 1, 1).unwrap(), &[29]);
        assert!(read(lease, config.slot_size, 1).is_err());
        assert!(arena.release(lease));
    }

    #[test]
    fn registration_checks_all_batches_before_publishing_any_lease() {
        let mut arena = configured_arena();
        let mapping = arena.mapping.as_ref().unwrap();
        mapping.write_for_test(0, 1, b"first");
        mapping.write_for_test(1, 1, b"second");
        assert!(arena.register(vec![]).is_err());
        for batches in [
            vec![batch(0, 1, 5), batch(0, 1, 5)],
            vec![batch(0, 1, 5), batch(3, 1, 6)],
            vec![batch(0, 1, 5), batch(1, 2, 6)],
            vec![batch(0, 1, 5), batch(1, 0, 6)],
            vec![
                batch(0, 1, 5),
                batch(1, 1, test_configuration().slot_size + 1),
            ],
        ] {
            assert!(arena.register(batches).is_err());
            assert!(arena.slots.is_empty());
        }
        let occupied = arena.register(vec![batch(2, 1, 0)]).unwrap();
        assert!(arena
            .register(vec![batch(0, 1, 5), batch(2, 2, 0)])
            .is_err());
        assert!(!arena.slots.contains_key(&0));
        assert_eq!(arena.slots[&2].lease, occupied);
        let lease = arena
            .register(vec![batch(0, 1, 5), batch(1, 1, 6)])
            .unwrap();
        assert_eq!(arena.slots[&0].lease, lease);
        assert_eq!(arena.slots[&1].lease, lease);
        assert!(arena.release(lease));
        assert!(arena.release(occupied));
    }

    #[test]
    fn logical_space_must_fit_capability_offsets() {
        assert_eq!(
            logical_length(&[batch(0, 1, u32::MAX - 3), batch(1, 1, 3)]).unwrap(),
            u32::MAX
        );
        assert!(logical_length(&[batch(0, 1, u32::MAX - 3), batch(1, 1, 4)]).is_err());
    }

    #[test]
    fn ordered_batches_preserve_binary_bytes_and_cross_batch_ranges() {
        let mut arena = configured_arena();
        let mapping = arena.mapping.as_ref().unwrap();
        // Reverse physical slot order and split a UTF-8 scalar across batches.
        mapping.write_for_test(2, 1, &[0, 0xff, 0xf0]);
        mapping.write_for_test(0, 1, &[0x9f, 0x92, 0xa9, 42, 0]);
        let id = arena
            .register(vec![batch(2, 1, 3), batch(1, 1, 0), batch(0, 1, 5)])
            .unwrap();
        assert_eq!(read(id, 0, 2).unwrap(), &[0, 0xff]);
        assert_eq!(
            std::str::from_utf8(&read(id, 2, 4).unwrap()).unwrap(),
            "\u{1f4a9}"
        );
        let expected = [0, 0xff, 0xf0, 0x9f, 0x92, 0xa9, 42, 0];
        let mut copy = read(id, 0, 8).unwrap();
        assert_eq!(copy, expected);
        copy.fill(9);
        assert_eq!(read(id, 0, 8).unwrap(), expected);
        assert_eq!(read(id, 8, 0).unwrap(), b"");
        assert!(read(id, 9, 0).is_err());
        assert!(read(id, 8, 1).is_err());
        assert!(read(id, u32::MAX, 1).is_err());
        assert!(arena.release(id));
        assert!(read(id, 8, 0).is_err());
    }

    #[test]
    fn release_waits_for_every_reader_then_reuses_all_batches() {
        let mut arena = configured_arena();
        let mapping = arena.mapping.as_ref().unwrap();
        mapping.write_for_test(2, 1, b"abc");
        mapping.write_for_test(0, 1, b"de");
        let id = arena
            .register(vec![batch(2, 1, 3), batch(0, 1, 2)])
            .unwrap();
        let last_reader = acquire(&SharedBytes {
            lease: id,
            offset: 0,
            length: 5,
        })
        .unwrap();
        {
            let reader = acquire(&SharedBytes {
                lease: id,
                offset: 1,
                length: 1,
            })
            .unwrap();
            assert!(!arena.release(id));
            assert!(!arena.release(id));
            assert_eq!(arena.slots[&0].lease, id);
            assert_eq!(arena.slots[&2].lease, id);
            assert!(read(id, 0, 0).is_err());
            let mapping = arena.mapping.as_ref().unwrap();
            mapping.publish_for_test(0, 2);
            mapping.publish_for_test(2, 2);
            assert!(arena.register(vec![batch(0, 2, 2)]).is_err());
            assert!(arena.register(vec![batch(2, 2, 3)]).is_err());
            let unrelated = arena.register(vec![batch(1, 1, 0)]).unwrap();
            assert!(arena.release(unrelated));
            let mut bytes = [0; 1];
            reader.copy_into(reader.range(1, 1).unwrap(), &mut bytes);
            assert_eq!(&bytes, b"b");
        }
        assert!(!arena.release(id));
        let mut bytes = [0; 5];
        last_reader.copy_into(last_reader.range(0, 5).unwrap(), &mut bytes);
        assert_eq!(&bytes, b"abcde");
        drop(last_reader);
        assert!(arena.release(id));
        assert!(arena.revoked.is_empty());
        assert!(!arena.release(id));
        // Reader completion restores capacity without reopening the arena or
        // reviving the old capability across successive generations.
        for generation in 2..4 {
            let mapping = arena.mapping.as_ref().unwrap();
            mapping.publish_for_test(0, generation);
            mapping.publish_for_test(2, generation);
            let current = arena
                .register(vec![batch(2, generation, 3), batch(0, generation, 2)])
                .unwrap();
            let reader = acquire(&SharedBytes {
                lease: current,
                offset: 0,
                length: 5,
            })
            .unwrap();
            assert!(!arena.release(id));
            assert!(!arena.release(current));
            drop(reader);
            assert!(arena.release(current));
            assert!(arena.revoked.is_empty());
        }
    }

    #[test]
    fn cross_batch_reader_pins_whole_lease_through_close() {
        let mut arena = configured_arena();
        let mapping = arena.mapping.as_ref().unwrap();
        mapping.write_for_test(0, 1, b"ab");
        mapping.write_for_test(1, 1, b"cd");
        let id = arena
            .register(vec![batch(0, 1, 2), batch(1, 1, 2)])
            .unwrap();
        let reader = acquire(&SharedBytes {
            lease: id,
            offset: 1,
            length: 2,
        })
        .unwrap();
        assert!(!arena.release(id));
        assert_eq!(arena.slots[&0].lease, id);
        assert_eq!(arena.slots[&1].lease, id);
        arena.close();
        assert!(arena.revoked.is_empty());
        assert!(arena.descriptor().is_err());
        assert!(arena.configure(test_configuration()).is_err());
        let mut bytes = [0; 2];
        reader.copy_into(reader.range(1, 2).unwrap(), &mut bytes);
        assert_eq!(&bytes, b"bc");
    }

    #[test]
    fn successful_release_reuses_all_batches_without_reviving_old_capabilities() {
        let mut arena = configured_arena();
        let mapping = arena.mapping.as_ref().unwrap();
        mapping.write_for_test(0, 1, b"ab");
        mapping.write_for_test(1, 1, b"cd");
        let old = arena
            .register(vec![batch(0, 1, 2), batch(1, 1, 2)])
            .unwrap();
        assert!(arena.release(old));
        assert_eq!(arena.slots[&0].lease, 0);
        assert_eq!(arena.slots[&1].lease, 0);
        let mapping = arena.mapping.as_ref().unwrap();
        mapping.write_for_test(0, 2, b"new");
        mapping.write_for_test(1, 2, b"data");
        let current = arena
            .register(vec![batch(1, 2, 4), batch(0, 2, 3)])
            .unwrap();
        assert_ne!(old, current);
        assert!(!arena.release(old));
        assert!(read(old, 0, 1).is_err());
        assert_eq!(read(current, 0, 7).unwrap(), b"datanew"); // cspell:ignore datanew
        assert!(arena.release(current));
    }

    #[test]
    fn concurrent_reader_lookups_and_independent_mutations() {
        use std::sync::Barrier;
        use std::thread;

        let mut arena = configured_arena();
        let mapping = arena.mapping.as_ref().unwrap();
        let payload_a: Vec<u8> = (0..1024).map(|i| (i % 251) as u8).collect();
        let payload_b: Vec<u8> = (0..512).map(|i| ((i * 7 + 3) % 251) as u8).collect();
        mapping.write_for_test(0, 1, &payload_a);
        mapping.write_for_test(1, 1, &payload_b);
        let pinned_lease = arena
            .register(vec![
                batch(0, 1, payload_a.len() as u32),
                batch(1, 1, payload_b.len() as u32),
            ])
            .unwrap();
        let mut expected = Vec::with_capacity(payload_a.len() + payload_b.len());
        expected.extend_from_slice(&payload_a);
        expected.extend_from_slice(&payload_b);
        let expected = Arc::new(expected);

        let reader_threads = 8;
        let iterations = 250;
        let start = Arc::new(Barrier::new(reader_threads + 1));

        let mut handles = Vec::with_capacity(reader_threads);
        for _ in 0..reader_threads {
            let start = Arc::clone(&start);
            let expected = Arc::clone(&expected);
            handles.push(thread::spawn(move || {
                start.wait();
                for _ in 0..iterations {
                    let bytes = read(pinned_lease, 0, expected.len() as u32).unwrap();
                    assert_eq!(bytes, *expected);
                }
            }));
        }

        // Concurrently mutate READERS on an independent slot while readers take shared locks.
        start.wait();
        for generation in 1..=64u32 {
            let mapping = arena.mapping.as_ref().unwrap();
            mapping.write_for_test(2, generation, b"ephemeral");
            let temp = arena.register(vec![batch(2, generation, 9)]).unwrap();
            assert_eq!(read(temp, 0, 9).unwrap(), b"ephemeral");
            assert!(arena.release(temp));
        }

        for handle in handles {
            handle.join().unwrap();
        }
        assert!(arena.release(pinned_lease));
        assert!(!readers().read().unwrap().contains_key(&pinned_lease));
    }

    #[test]
    fn duplicate_slot_detection_covers_bitmask_and_overflow_slots() {
        let config = MemoryConfiguration {
            slot_count: 128,
            slot_size: 16,
            header_size: 128 * 16,
            publication_stride: 16,
            ..test_configuration()
        };
        let mut arena = MemoryArena::new().unwrap();
        arena.configure(config).unwrap();

        // Duplicate within u64 bitmask (slot 0 and slot 63).
        assert!(arena
            .register(vec![batch(0, 1, 0), batch(63, 1, 0), batch(63, 1, 0)])
            .is_err());
        assert!(arena.slots.is_empty());

        // Duplicate in overflow HashSet path (slot >= 64).
        assert!(arena
            .register(vec![batch(63, 1, 0), batch(64, 1, 0), batch(64, 1, 0)])
            .is_err());
        assert!(arena.slots.is_empty());

        // Valid mixed registration across bitmask boundary (0, 63, 64, 127).
        let lease = arena
            .register(vec![
                batch(0, 1, 0),
                batch(63, 1, 0),
                batch(64, 1, 0),
                batch(127, 1, 0),
            ])
            .unwrap();
        assert_eq!(arena.slots.len(), 4);
        assert!(arena.release(lease));
    }

    #[test]
    fn read_bytes_into_exact_fit_oversized_and_cross_batch_reuse() {
        let mut arena = configured_arena();
        let mapping = arena.mapping.as_ref().unwrap();
        mapping.write_for_test(2, 1, b"hello ");
        mapping.write_for_test(0, 1, b"world!");
        let lease1 = arena
            .register(vec![batch(2, 1, 6), batch(0, 1, 6)])
            .unwrap();

        // Exact-fit cross-batch copy.
        let mut exact = [0u8; 12];
        assert_eq!(
            copy_shared_bytes_into(
                &SharedBytes {
                    lease: lease1,
                    offset: 0,
                    length: 12,
                },
                &mut exact,
            )
            .unwrap(),
            12
        );
        assert_eq!(&exact, b"hello world!");

        // Oversized buffer writes only the requested prefix and leaves trailing bytes intact.
        let mut scratch = vec![0xCCu8; 20];
        assert_eq!(
            copy_shared_bytes_into(
                &SharedBytes {
                    lease: lease1,
                    offset: 3,
                    length: 7,
                },
                &mut scratch,
            )
            .unwrap(),
            7
        );
        assert_eq!(&scratch[..7], b"lo worl"); // cspell:ignore worl
        assert!(scratch[7..].iter().all(|&b| b == 0xCC));

        // Reuse the same scratch buffer for a second lease with a shorter payload.
        let mapping = arena.mapping.as_ref().unwrap();
        mapping.write_for_test(1, 1, b"xyz");
        let lease2 = arena.register(vec![batch(1, 1, 3)]).unwrap();
        assert_eq!(
            copy_shared_bytes_into(
                &SharedBytes {
                    lease: lease2,
                    offset: 0,
                    length: 3,
                },
                &mut scratch,
            )
            .unwrap(),
            3
        );
        assert_eq!(&scratch[..3], b"xyz");
        assert_eq!(&scratch[3..7], b"worl");
        assert!(scratch[7..].iter().all(|&b| b == 0xCC));

        assert!(arena.release(lease1));
        assert!(arena.release(lease2));
    }

    #[test]
    fn read_bytes_into_undersized_signals_required_length_without_writing() {
        let mut arena = configured_arena();
        let mapping = arena.mapping.as_ref().unwrap();
        mapping.write_for_test(0, 1, b"abcdef");
        let lease = arena.register(vec![batch(0, 1, 6)]).unwrap();
        let req = SharedBytes {
            lease,
            offset: 1,
            length: 5,
        };

        // Empty destination signals -5 without failing.
        assert_eq!(copy_shared_bytes_into(&req, &mut []).unwrap(), -5);

        // One byte short signals -5 and leaves every byte untouched.
        let mut small = [0xAAu8; 4];
        assert_eq!(copy_shared_bytes_into(&req, &mut small).unwrap(), -5);
        assert_eq!(small, [0xAAu8; 4]);

        // Exact grown destination succeeds.
        let mut grown = vec![0u8; 5];
        assert_eq!(copy_shared_bytes_into(&req, &mut grown).unwrap(), 5);
        assert_eq!(&grown, b"bcdef"); // cspell:ignore bcdef

        assert!(arena.release(lease));
    }

    #[test]
    fn read_bytes_into_empty_payload_succeeds_for_empty_and_non_empty_buffers() {
        let mut arena = configured_arena();
        let mapping = arena.mapping.as_ref().unwrap();
        mapping.write_for_test(0, 1, b"abcd");
        let lease = arena.register(vec![batch(0, 1, 4)]).unwrap();

        for offset in [0u32, 2, 4] {
            let empty_req = SharedBytes {
                lease,
                offset,
                length: 0,
            };
            assert_eq!(copy_shared_bytes_into(&empty_req, &mut []).unwrap(), 0);
            let mut sentinel = [0x55u8; 4];
            assert_eq!(
                copy_shared_bytes_into(&empty_req, &mut sentinel).unwrap(),
                0
            );
            assert_eq!(sentinel, [0x55u8; 4]);
        }

        assert!(arena.release(lease));
    }

    #[test]
    fn read_bytes_into_rejects_stale_revoked_and_oob_even_when_undersized() {
        let mut arena = configured_arena();
        let mapping = arena.mapping.as_ref().unwrap();
        mapping.write_for_test(0, 1, b"12345678");
        let lease = arena.register(vec![batch(0, 1, 8)]).unwrap();

        let mut sentinel = [0x77u8; 16];
        // Out-of-bounds offset / length / u32 overflow must error before capacity check.
        for bad in [
            SharedBytes {
                lease,
                offset: 9,
                length: 0,
            },
            SharedBytes {
                lease,
                offset: 8,
                length: 1,
            },
            SharedBytes {
                lease,
                offset: 4,
                length: 5,
            },
            SharedBytes {
                lease,
                offset: u32::MAX,
                length: 1,
            },
            SharedBytes {
                lease,
                offset: 1,
                length: u32::MAX,
            },
            SharedBytes {
                lease: u32::MAX,
                offset: 0,
                length: 1,
            },
        ] {
            assert!(copy_shared_bytes_into(&bad, &mut []).is_err());
            assert!(copy_shared_bytes_into(&bad, &mut sentinel).is_err());
            assert_eq!(sentinel, [0x77u8; 16]);
        }

        // Revoked lease must error even with empty or oversized buffer.
        assert!(arena.release(lease));
        let revoked = SharedBytes {
            lease,
            offset: 0,
            length: 4,
        };
        assert!(copy_shared_bytes_into(&revoked, &mut []).is_err());
        assert!(copy_shared_bytes_into(&revoked, &mut sentinel).is_err());
        assert_eq!(sentinel, [0x77u8; 16]);
    }
}
