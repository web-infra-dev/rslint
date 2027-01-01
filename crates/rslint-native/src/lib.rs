//! Shared byte transport for rslint's IPC host and plugin workers.
mod memory_transport;
#[cfg(feature = "test-worker-termination")]
mod reader_worker_test;
mod rpc_transport;
mod shm;
pub use memory_transport::{read_bytes, read_bytes_into};
#[cfg(feature = "test-worker-termination")]
pub use reader_worker_test::{
    create_worker_termination_fixture, republish_worker_fixture, resume_worker_read,
    wait_for_worker_read, worker_read_bytes,
};
pub use rpc_transport::{
    rpc_abort_slot, rpc_acquire_slot, rpc_call_sync, rpc_release_slot, RpcChannel, RpcSlotClient,
};

/// A terminated worker may reject N-API conversion with PendingException even
/// though no ordinary JavaScript exception exists. Return directly to Node in
/// that case: trying to manufacture and throw another error can abort a debug
/// addon. Application callers remain responsible for ignoring cancelled results.
pub struct NativeResult<T>(napi::Result<T>);

impl<T: napi::bindgen_prelude::ToNapiValue> napi::bindgen_prelude::ToNapiValue for NativeResult<T> {
    unsafe fn to_napi_value(
        env: napi::sys::napi_env,
        value: Self,
    ) -> napi::Result<napi::sys::napi_value> {
        match value.0.and_then(|value| T::to_napi_value(env, value)) {
            // Node-API callbacks may return NULL with an exception pending.
            // Preserve the original exception/termination; make no N-API calls.
            Err(error) if error.status == napi::Status::PendingException => {
                Ok(std::ptr::null_mut())
            }
            result => result,
        }
    }
}

// cspell:ignore typedarray arraybuffer
fn typed_array_type_name(ty: napi::sys::napi_typedarray_type) -> &'static str {
    if ty == napi::sys::TypedarrayType::uint8_array {
        "Uint8Array"
    } else if ty == napi::sys::TypedarrayType::int32_array {
        "Int32Array"
    } else {
        "TypedArray"
    }
}

/// Extract raw pointer and element count from a TypedArray without constructing
/// Rust slices over potentially shared (`SharedArrayBuffer`) backing memory.
///
/// When `require_array_buffer` is true, rejects `SharedArrayBuffer`-backed
/// views so the caller can rely on exclusive single-isolate access for the
/// duration of the synchronous N-API call.
pub(crate) unsafe fn typed_array_raw(
    env: napi::sys::napi_env,
    value: napi::sys::napi_value,
    expected_type: napi::sys::napi_typedarray_type,
    require_array_buffer: bool,
    label: &str,
) -> napi::Result<(*mut u8, usize)> {
    let type_name = typed_array_type_name(expected_type);
    let mut ty = expected_type;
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
        "expected {type_name} for {label}"
    )?;
    if ty != expected_type {
        return Err(napi::Error::from_reason(format!(
            "{label} must be a {type_name}"
        )));
    }
    if require_array_buffer {
        let mut is_ab = false;
        napi::check_status!(
            napi::sys::napi_is_arraybuffer(env, ab, &mut is_ab),
            "failed to inspect backing storage for {label}"
        )?;
        if !is_ab {
            return Err(napi::Error::from_reason(format!(
                "{label} must be backed by an ArrayBuffer"
            )));
        }
    }
    Ok((data.cast::<u8>(), len))
}
