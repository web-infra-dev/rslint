//! N-API exports and channel registry for the bidirectional shared-memory RPC
//! transport (`RpcChannel`, `RpcSlotClient`, slot lease functions, and
//! stateless `rpc_call_sync`).
// cspell:words typedarray arraybuffer

use napi::{Env, Error, JsValue, Result, Unknown};
use napi_derive::napi;
use std::collections::HashMap;
use std::ptr;
use std::sync::{
    atomic::{AtomicI32, AtomicU32, Ordering},
    Arc, OnceLock, RwLock,
};

use super::channel::RpcChannelInner;
use super::platform;
use super::protocol::{
    Layout, RpcConfiguration, RpcMapping, RpcSlotLease, JS_STATUS_CANCELLED, JS_STATUS_UNAVAILABLE,
};
use crate::NativeResult;

static CHANNELS: OnceLock<RwLock<HashMap<u32, Arc<RpcChannelInner>>>> = OnceLock::new();
static NEXT_CHANNEL_ID: AtomicU32 = AtomicU32::new(1);

fn channels() -> &'static RwLock<HashMap<u32, Arc<RpcChannelInner>>> {
    CHANNELS.get_or_init(|| RwLock::new(HashMap::new()))
}

fn invalid() -> Error {
    Error::from_reason("invalid or closed RPC channel")
}

fn invalid_slot() -> Error {
    Error::from_reason("invalid or stale RPC slot lease")
}

/// Owned by one Node IPC session on the main thread.
#[napi]
pub struct RpcChannel {
    backing: Option<platform::Backing>,
    inner: Option<Arc<RpcChannelInner>>,
    channel_id: Option<u32>,
}

#[napi]
impl RpcChannel {
    #[napi(constructor)]
    pub fn new() -> Result<Self> {
        let backing =
            platform::Backing::new().map_err(|error| Error::from_reason(error.to_string()))?;
        Ok(Self {
            backing: Some(backing),
            inner: None,
            channel_id: None,
        })
    }

    #[napi]
    pub fn fd(&self) -> Option<i32> {
        self.backing.as_ref().and_then(platform::Backing::fd)
    }

    #[napi]
    pub fn doorbell_fd(&self) -> Option<i32> {
        self.backing
            .as_ref()
            .and_then(platform::Backing::doorbell_fd)
    }

    /// Close the parent's copy of the child's doorbell fd right after `spawn`.
    #[napi]
    pub fn after_spawn(&mut self) {
        if let Some(backing) = self.backing.as_mut() {
            backing.after_spawn();
        }
    }

    /// Lazily size, seal, map, and register the RPC shared memory when Go
    /// advertises RPC capability and Node constructs its first plugin host.
    #[napi]
    pub fn configure(
        &mut self,
        config: RpcConfiguration,
        inherited_fd: Option<i32>,
        inherited_doorbell_fd: Option<i32>,
        peer_pid: Option<u32>,
    ) -> Result<RpcMapping> {
        let backing = self.backing.take().ok_or_else(invalid)?;
        let layout = Layout::new(config)?;
        let mapping = backing
            .configure(layout, peer_pid)
            .map_err(|error| Error::from_reason(error.to_string()))?;
        let descriptor = mapping.descriptor(inherited_fd, inherited_doorbell_fd);
        let inner = Arc::new(RpcChannelInner::new(mapping));

        let mut reg = channels().write().map_err(|_| invalid())?;
        reg.try_reserve(1).map_err(|_| invalid())?;
        let id = NEXT_CHANNEL_ID
            .fetch_update(Ordering::Relaxed, Ordering::Relaxed, |id| id.checked_add(1))
            .map_err(|_| invalid())?;
        reg.insert(id, Arc::clone(&inner));

        self.inner = Some(inner);
        self.channel_id = Some(id);
        Ok(descriptor)
    }

    #[napi]
    pub fn channel_id(&self) -> Option<u32> {
        self.channel_id
    }

    #[napi]
    pub fn close(&mut self) {
        if let Some(id) = self.channel_id.take() {
            let mut reg = channels().write().unwrap_or_else(|e| e.into_inner());
            reg.remove(&id);
        }
        if let Some(inner) = self.inner.take() {
            inner.close();
        }
        self.backing = None;
    }
}

impl Drop for RpcChannel {
    fn drop(&mut self) {
        self.close();
    }
}

pub(super) fn lookup_channel(channel_id: u32) -> Option<Arc<RpcChannelInner>> {
    channels().read().ok()?.get(&channel_id).cloned()
}

#[napi]
pub fn rpc_acquire_slot(channel_id: u32) -> Option<RpcSlotLease> {
    let channel = lookup_channel(channel_id)?;
    channel.acquire_slot()
}

#[napi]
pub fn rpc_release_slot(channel_id: u32, slot: u32) {
    if let Some(channel) = lookup_channel(channel_id) {
        channel.release_slot(slot as usize);
    }
}

#[napi]
pub fn rpc_abort_slot(channel_id: u32, slot: u32) {
    if let Some(channel) = lookup_channel(channel_id) {
        channel.abort_slot(slot as usize);
    }
}

/// Extract raw pointer + element count from a TypedArray without constructing
/// Rust slices over potentially shared (`SharedArrayBuffer`) backing memory.
unsafe fn typed_array_raw(
    env: napi::sys::napi_env,
    value: napi::sys::napi_value,
    expected_type: napi::sys::napi_typedarray_type,
    require_array_buffer: bool,
) -> Result<(*mut u8, usize)> {
    let mut ty = expected_type;
    let mut len: usize = 0;
    let mut data = ptr::null_mut();
    let mut ab = ptr::null_mut();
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
        "expected TypedArray argument"
    )?;
    if ty != expected_type {
        return Err(Error::from_reason("unexpected TypedArray element type"));
    }
    if require_array_buffer {
        let mut is_ab = false;
        napi::check_status!(
            napi::sys::napi_is_arraybuffer(env, ab, &mut is_ab),
            "failed to inspect TypedArray backing buffer"
        )?;
        if !is_ab {
            return Err(Error::from_reason(
                "RPC request buffer must be backed by an ArrayBuffer",
            ));
        }
    }
    Ok((data.cast::<u8>(), len))
}

struct ValidatedCallArgs<'a> {
    req_ptr: *const u8,
    req_len: usize,
    cancel_atomic: &'a AtomicI32,
    status_atomic: &'a AtomicI32,
}

/// Validate TypedArray arguments and borrow shared cancel/status words for the
/// duration of a synchronous N-API call.
///
/// # Safety
/// The caller must ensure the returned references do not outlive the current
/// synchronous N-API call (V8 roots all argument values for that duration).
unsafe fn validate_call_args<'a>(
    env: &'a Env,
    req_buf: Unknown<'a>,
    req_len: u32,
    cancel_flag: Unknown<'a>,
    status_out: Unknown<'a>,
) -> Result<ValidatedCallArgs<'a>> {
    let (req_ptr, req_cap) = typed_array_raw(
        env.raw(),
        req_buf.raw(),
        napi::sys::TypedarrayType::uint8_array,
        true,
    )?;
    let (cancel_ptr, cancel_len) = typed_array_raw(
        env.raw(),
        cancel_flag.raw(),
        napi::sys::TypedarrayType::int32_array,
        false,
    )?;
    let (status_ptr, status_len) = typed_array_raw(
        env.raw(),
        status_out.raw(),
        napi::sys::TypedarrayType::int32_array,
        false,
    )?;

    let req_len = req_len as usize;
    let align = std::mem::align_of::<AtomicI32>();
    if req_len > req_cap
        || (req_len > 0 && req_ptr.is_null())
        || cancel_len < 1
        || cancel_ptr.is_null()
        || !(cancel_ptr as usize).is_multiple_of(align)
        || status_len < 1
        || status_ptr.is_null()
        || !(status_ptr as usize).is_multiple_of(align)
    {
        return Err(Error::from_reason("invalid RPC TypedArray arguments"));
    }

    // SAFETY: V8 roots all TypedArray arguments for the duration of this
    // synchronous N-API call; access shared memory strictly via AtomicI32.
    let cancel_atomic = AtomicI32::from_ptr(cancel_ptr.cast());
    let status_atomic = AtomicI32::from_ptr(status_ptr.cast());

    Ok(ValidatedCallArgs {
        req_ptr,
        req_len,
        cancel_atomic,
        status_atomic,
    })
}

fn call_sync_validated<'a>(
    env: &'a Env,
    channel: Option<&Arc<RpcChannelInner>>,
    slot: usize,
    worker_epoch: u32,
    args: ValidatedCallArgs<'a>,
) -> Result<Unknown<'a>> {
    let is_cancelled = || -> bool { args.cancel_atomic.load(Ordering::SeqCst) != 0 };

    let Some(channel) = channel else {
        let status = if is_cancelled() {
            JS_STATUS_CANCELLED
        } else {
            JS_STATUS_UNAVAILABLE
        };
        args.status_atomic.store(status, Ordering::Release);
        let mut null_val = ptr::null_mut();
        napi::check_status!(
            unsafe { napi::sys::napi_get_null(env.raw(), &mut null_val) },
            "failed to create null"
        )?;
        return Ok(unsafe { Unknown::from_raw_unchecked(env.raw(), null_val) });
    };

    let (status, maybe_buf) = channel.call_sync_napi(
        env,
        slot,
        worker_epoch,
        args.req_ptr,
        args.req_len,
        is_cancelled,
    )?;
    args.status_atomic.store(status, Ordering::Release);

    let raw_val = match maybe_buf {
        Some(v) => v,
        None => {
            let mut null_val = ptr::null_mut();
            napi::check_status!(
                unsafe { napi::sys::napi_get_null(env.raw(), &mut null_val) },
                "failed to create null"
            )?;
            null_val
        }
    };
    Ok(unsafe { Unknown::from_raw_unchecked(env.raw(), raw_val) })
}

/// Worker-local handle bound to one `(RpcChannelInner, slot, worker_epoch)` lease.
///
/// Avoids acquiring the global `CHANNELS` `RwLock`, hashing `channel_id`, and
/// bouncing `Arc<RpcChannelInner>`'s refcount across CPU cores on every query.
/// Dropping or calling `close()` releases only this worker's `Arc` reference
/// without closing the shared channel or mutating slot ownership.
#[napi]
pub struct RpcSlotClient {
    inner: Option<Arc<RpcChannelInner>>,
    slot: usize,
    worker_epoch: u32,
}

#[napi]
impl RpcSlotClient {
    #[napi(constructor)]
    pub fn new(channel_id: u32, slot: u32, worker_epoch: u32) -> Result<Self> {
        let inner = lookup_channel(channel_id).ok_or_else(invalid)?;
        if inner.is_unavailable() {
            return Err(invalid());
        }
        let slot_idx = usize::try_from(slot).map_err(|_| invalid_slot())?;
        if slot_idx >= inner.slot_count() || !inner.has_active_epoch(slot_idx, worker_epoch) {
            return Err(invalid_slot());
        }
        Ok(Self {
            inner: Some(inner),
            slot: slot_idx,
            worker_epoch,
        })
    }

    #[napi]
    pub fn slot(&self) -> u32 {
        self.slot as u32
    }

    #[napi]
    pub fn epoch(&self) -> u32 {
        self.worker_epoch
    }

    /// Synchronous RPC call bound to this slot lease.
    /// Preserves exact status/cancel/bounds/epoch/close parity with `rpc_call_sync`.
    #[napi(catch_unwind, ts_return_type = "Buffer | null")]
    pub fn call_sync<'a>(
        &self,
        env: &'a Env,
        req_buf: Unknown<'a>,
        req_len: u32,
        cancel_flag: Unknown<'a>,
        status_out: Unknown<'a>,
    ) -> NativeResult<Unknown<'a>> {
        NativeResult((|| {
            let args =
                unsafe { validate_call_args(env, req_buf, req_len, cancel_flag, status_out)? };
            call_sync_validated(env, self.inner.as_ref(), self.slot, self.worker_epoch, args)
        })())
    }

    /// Detach this client early, releasing its `Arc<RpcChannelInner>` reference
    /// without affecting the underlying `RpcChannel` or other workers.
    #[napi]
    pub fn close(&mut self) {
        self.inner = None;
    }
}

#[cfg(test)]
impl RpcSlotClient {
    pub(super) fn call_sync_raw<F>(
        &self,
        req_ptr: *const u8,
        req_len: usize,
        is_cancelled: F,
    ) -> (i32, Option<Vec<u8>>)
    where
        F: Fn() -> bool,
    {
        let Some(channel) = self.inner.as_ref() else {
            return (
                if is_cancelled() {
                    JS_STATUS_CANCELLED
                } else {
                    JS_STATUS_UNAVAILABLE
                },
                None,
            );
        };
        channel.call_sync_raw(self.slot, self.worker_epoch, req_ptr, req_len, is_cancelled)
    }
}

#[cfg(test)]
pub(super) struct TestChannelGuard {
    id: u32,
}

#[cfg(test)]
impl TestChannelGuard {
    pub(super) fn register(inner: Arc<RpcChannelInner>) -> Self {
        let mut reg = channels().write().unwrap_or_else(|e| e.into_inner());
        let id = NEXT_CHANNEL_ID
            .fetch_update(Ordering::Relaxed, Ordering::Relaxed, |id| id.checked_add(1))
            .expect("test channel id overflow");
        reg.insert(id, inner);
        Self { id }
    }

    pub(super) fn id(&self) -> u32 {
        self.id
    }
}

#[cfg(test)]
impl Drop for TestChannelGuard {
    fn drop(&mut self) {
        let mut reg = channels().write().unwrap_or_else(|e| e.into_inner());
        reg.remove(&self.id);
    }
}

/// Synchronous RPC call invoked directly from worker threads.
/// Writes one of `JS_STATUS_*` into `status_out[0]` and returns `Buffer` for
/// `OK`/`ERROR` payloads or `null` otherwise.
#[allow(clippy::too_many_arguments)]
#[napi(catch_unwind, ts_return_type = "Buffer | null")]
pub fn rpc_call_sync<'a>(
    env: &'a Env,
    channel_id: u32,
    slot: u32,
    worker_epoch: u32,
    req_buf: Unknown<'a>,
    req_len: u32,
    cancel_flag: Unknown<'a>,
    status_out: Unknown<'a>,
) -> NativeResult<Unknown<'a>> {
    NativeResult((|| {
        let args = unsafe { validate_call_args(env, req_buf, req_len, cancel_flag, status_out)? };
        let channel = lookup_channel(channel_id);
        call_sync_validated(env, channel.as_ref(), slot as usize, worker_epoch, args)
    })())
}
