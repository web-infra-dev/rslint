//! Unit tests for the bidirectional shared-memory RPC transport.
// cspell:words nonoverlapping DONTWAIT

use super::channel::RpcChannelInner;
use super::napi_api::{
    lookup_channel, rpc_abort_slot, rpc_acquire_slot, rpc_release_slot, RpcChannel, RpcSlotClient,
    TestChannelGuard,
};
use super::platform;
use super::protocol::{
    Layout, RpcConfiguration, GLOBAL_MAGIC_OFFSET, JS_STATUS_CANCELLED, JS_STATUS_FALLBACK,
    JS_STATUS_OK, JS_STATUS_UNAVAILABLE, RPC_MAGIC, SLOT_CANCEL_SEQ_OFF, SLOT_CLIENT_SLEEPING_OFF,
    SLOT_REQ_LEN_OFF, SLOT_REQ_SEQ_OFF, SLOT_RESP_LEN_OFF, SLOT_RESP_SEQ_OFF, SLOT_RESP_STATUS_OFF,
    SLOT_STATE_OFF, SLOT_TOTAL_RESP_LEN_OFF, STATE_ABANDONED, STATE_IDLE, STATE_IN_FLIGHT,
    STATE_REQ_READY, STATE_RESP_CHUNK, STATE_RESP_READY, WIRE_STATUS_OK,
};
use std::ptr;
use std::sync::{atomic::Ordering, Arc};
use std::thread;
use std::time::{Duration, Instant};

fn test_config() -> RpcConfiguration {
    RpcConfiguration {
        version: 1,
        slot_count: 4,
        slot_size: 4096,
        header_size: 4096,
        slot_header_stride: 128,
    }
}

#[test]
fn layout_validation_rejects_bad_configs() {
    let valid = test_config();
    assert!(Layout::new(valid).is_ok());
    for bad in [
        RpcConfiguration {
            version: 2,
            ..valid
        },
        RpcConfiguration {
            slot_count: 0,
            ..valid
        },
        RpcConfiguration {
            slot_count: 65,
            ..valid
        },
        RpcConfiguration {
            slot_size: 1024,
            ..valid
        },
        RpcConfiguration {
            slot_header_stride: 32,
            ..valid
        },
        RpcConfiguration {
            slot_header_stride: 66,
            ..valid
        },
        RpcConfiguration {
            header_size: 256,
            ..valid
        },
    ] {
        assert!(Layout::new(bad).is_err());
    }
}

#[cfg(unix)]
#[test]
fn roundtrip_single_and_chunked_and_abandon_and_eof() {
    use std::os::fd::AsRawFd;

    let (backing, child_sock) = platform::Mapping::test_take_child_doorbell_backing().unwrap();
    let layout = Layout::new(test_config()).unwrap();
    let mapping = backing.configure(layout, None).unwrap();
    let inner = Arc::new(RpcChannelInner::new(mapping));

    // Verify magic stamped before peer maps.
    assert_eq!(
        inner
            .global_word(GLOBAL_MAGIC_OFFSET)
            .load(Ordering::Acquire),
        RPC_MAGIC
    );

    let lease = inner.acquire_slot().unwrap();
    assert_eq!(lease.slot, 0);
    assert_eq!(lease.epoch, 1);

    // Stale / wrong epoch is rejected immediately as UNAVAILABLE without touching SHM.
    let msg = b"hello shm rpc";
    let (st, reply) = inner.call_sync_raw(0, 999, msg.as_ptr(), msg.len(), || false);
    assert_eq!(st, JS_STATUS_UNAVAILABLE);
    assert!(reply.is_none());

    // Spawn simulated Go server sharing the same Arc<RpcChannelInner>.
    let srv = Arc::clone(&inner);
    let child_fd = child_sock.as_raw_fd();
    let server_thread = thread::spawn(move || {
        let mut served = 0u32;
        while served < 4 {
            let st = srv.slot_word(0, SLOT_STATE_OFF).load(Ordering::SeqCst);
            if st == STATE_REQ_READY
                && srv
                    .slot_word(0, SLOT_STATE_OFF)
                    .compare_exchange(
                        STATE_REQ_READY,
                        STATE_IN_FLIGHT,
                        Ordering::SeqCst,
                        Ordering::Acquire,
                    )
                    .is_ok()
            {
                let seq = srv.slot_word(0, SLOT_REQ_SEQ_OFF).load(Ordering::Acquire);
                let len = srv.slot_word(0, SLOT_REQ_LEN_OFF).load(Ordering::Acquire) as usize;
                let mut req = vec![0u8; len];
                unsafe {
                    ptr::copy_nonoverlapping(srv.slot_payload_ptr(0), req.as_mut_ptr(), len);
                }
                served += 1;
                if served == 1 {
                    // Case 1: Single-slot echo.
                    unsafe {
                        ptr::copy_nonoverlapping(req.as_ptr(), srv.slot_payload_ptr(0), len);
                    }
                    srv.slot_word(0, SLOT_RESP_SEQ_OFF)
                        .store(seq, Ordering::Relaxed);
                    srv.slot_word(0, SLOT_RESP_LEN_OFF)
                        .store(len as u32, Ordering::Relaxed);
                    srv.slot_word(0, SLOT_RESP_STATUS_OFF)
                        .store(WIRE_STATUS_OK, Ordering::Relaxed);
                    srv.slot_word(0, SLOT_STATE_OFF)
                        .store(STATE_RESP_READY, Ordering::SeqCst);
                    if srv
                        .slot_word(0, SLOT_CLIENT_SLEEPING_OFF)
                        .load(Ordering::SeqCst)
                        != 0
                    {
                        let b: u8 = 1;
                        unsafe {
                            libc::send(child_fd, (&raw const b).cast(), 1, libc::MSG_DONTWAIT);
                        }
                    }
                } else if served == 2 {
                    // Case 2: Multi-chunk reply (10000 bytes across 3 chunks of <=4096).
                    let big: Vec<u8> = (0..10000).map(|i| (i % 251) as u8).collect();
                    let mut off = 0usize;
                    while off < big.len() {
                        let n = (big.len() - off).min(layout.slot_size);
                        unsafe {
                            ptr::copy_nonoverlapping(
                                big.as_ptr().add(off),
                                srv.slot_payload_ptr(0),
                                n,
                            );
                        }
                        off += n;
                        srv.slot_word(0, SLOT_RESP_SEQ_OFF)
                            .store(seq, Ordering::Relaxed);
                        srv.slot_word(0, SLOT_RESP_LEN_OFF)
                            .store(n as u32, Ordering::Relaxed);
                        srv.slot_word(0, SLOT_TOTAL_RESP_LEN_OFF)
                            .store(big.len() as u32, Ordering::Relaxed);
                        srv.slot_word(0, SLOT_RESP_STATUS_OFF)
                            .store(WIRE_STATUS_OK, Ordering::Relaxed);
                        let next_state = if off < big.len() {
                            STATE_RESP_CHUNK
                        } else {
                            STATE_RESP_READY
                        };
                        srv.slot_word(0, SLOT_STATE_OFF)
                            .store(next_state, Ordering::SeqCst);
                        if srv
                            .slot_word(0, SLOT_CLIENT_SLEEPING_OFF)
                            .load(Ordering::SeqCst)
                            != 0
                        {
                            let b: u8 = 1;
                            unsafe {
                                libc::send(child_fd, (&raw const b).cast(), 1, libc::MSG_DONTWAIT);
                            }
                        }
                        if next_state == STATE_RESP_CHUNK {
                            while srv.slot_word(0, SLOT_STATE_OFF).load(Ordering::SeqCst)
                                == STATE_RESP_CHUNK
                            {
                                thread::yield_now();
                            }
                        }
                    }
                } else if served == 3 {
                    // Case 3: Wait for client to cancel via abort_slot ALONE (without is_cancelled).
                    while srv.slot_word(0, SLOT_STATE_OFF).load(Ordering::SeqCst) == STATE_IN_FLIGHT
                    {
                        thread::sleep(Duration::from_millis(1));
                    }
                    assert_eq!(
                        srv.slot_word(0, SLOT_STATE_OFF).load(Ordering::SeqCst),
                        STATE_ABANDONED
                    );
                    srv.slot_word(0, SLOT_STATE_OFF)
                        .store(STATE_IDLE, Ordering::Release);
                } else {
                    // Case 4: Verify SLOT_CANCEL_SEQ was cleared on subsequent request and echo.
                    assert_eq!(
                        srv.slot_word(0, SLOT_CANCEL_SEQ_OFF)
                            .load(Ordering::Acquire),
                        0
                    );
                    unsafe {
                        ptr::copy_nonoverlapping(req.as_ptr(), srv.slot_payload_ptr(0), len);
                    }
                    srv.slot_word(0, SLOT_RESP_SEQ_OFF)
                        .store(seq, Ordering::Relaxed);
                    srv.slot_word(0, SLOT_RESP_LEN_OFF)
                        .store(len as u32, Ordering::Relaxed);
                    srv.slot_word(0, SLOT_RESP_STATUS_OFF)
                        .store(WIRE_STATUS_OK, Ordering::Relaxed);
                    srv.slot_word(0, SLOT_STATE_OFF)
                        .store(STATE_RESP_READY, Ordering::SeqCst);
                    if srv
                        .slot_word(0, SLOT_CLIENT_SLEEPING_OFF)
                        .load(Ordering::SeqCst)
                        != 0
                    {
                        let b: u8 = 1;
                        unsafe {
                            libc::send(child_fd, (&raw const b).cast(), 1, libc::MSG_DONTWAIT);
                        }
                    }
                }
            } else {
                thread::yield_now();
            }
        }
        // Drop child_sock to trigger EOF on peer death!
        drop(child_sock);
    });

    // 1. Single-slot echo
    let (st, reply) = inner.call_sync_raw(0, lease.epoch, msg.as_ptr(), msg.len(), || false);
    assert_eq!(st, JS_STATUS_OK);
    assert_eq!(reply.unwrap(), msg);

    // 2. Multi-chunk 10000-byte reply
    let (st, reply) = inner.call_sync_raw(0, lease.epoch, msg.as_ptr(), msg.len(), || false);
    assert_eq!(st, JS_STATUS_OK);
    let expected: Vec<u8> = (0..10000).map(|i| (i % 251) as u8).collect();
    assert_eq!(reply.unwrap(), expected);

    // 3. Mid-flight abort_slot ALONE (with is_cancelled == false!) must cancel & wake immediately.
    // Also verify concurrent call on same slot returns JS_STATUS_FALLBACK via in_use guard.
    let inner_abort = Arc::clone(&inner);
    let lease_epoch = lease.epoch;
    let aborter = thread::spawn(move || {
        thread::sleep(Duration::from_millis(5));
        let probe = b"x";
        let (dup_st, dup_reply) =
            inner_abort.call_sync_raw(0, lease_epoch, probe.as_ptr(), probe.len(), || false);
        assert_eq!(dup_st, JS_STATUS_FALLBACK);
        assert!(dup_reply.is_none());
        inner_abort.abort_slot(0);
    });
    let (st, reply) = inner.call_sync_raw(0, lease.epoch, msg.as_ptr(), msg.len(), || false);
    aborter.join().unwrap();
    assert_eq!(st, JS_STATUS_CANCELLED);
    assert!(reply.is_none());

    // Wait until simulated server resets slot 0 from ABANDONED -> IDLE.
    let reset_deadline = Instant::now() + Duration::from_secs(2);
    while inner.slot_word(0, SLOT_STATE_OFF).load(Ordering::Acquire) != STATE_IDLE
        && Instant::now() < reset_deadline
    {
        thread::sleep(Duration::from_millis(1));
    }

    // 4. Next call after cancel clears SLOT_CANCEL_SEQ and succeeds.
    let (st, reply) = inner.call_sync_raw(0, lease.epoch, msg.as_ptr(), msg.len(), || false);
    assert_eq!(st, JS_STATUS_OK);
    assert_eq!(reply.unwrap(), msg);

    // Wait for server to exit and close child_sock -> triggers EOF -> peer_closed!
    server_thread.join().unwrap();
    let deadline = Instant::now() + Duration::from_secs(2);
    while !inner.is_unavailable() && Instant::now() < deadline {
        thread::sleep(Duration::from_millis(2));
    }
    assert!(inner.is_unavailable());

    // 5. Subsequent call reports UNAVAILABLE without blocking.
    let (st, reply) = inner.call_sync_raw(0, lease.epoch, msg.as_ptr(), msg.len(), || false);
    assert_eq!(st, JS_STATUS_UNAVAILABLE);
    assert!(reply.is_none());

    inner.close();
}

#[cfg(unix)]
#[test]
fn release_invalidates_epoch_and_rejects_truncated_or_empty_chunks() {
    let (backing, _child_sock) = platform::Mapping::test_take_child_doorbell_backing().unwrap();
    let layout = Layout::new(test_config()).unwrap();
    let mapping = backing.configure(layout, None).unwrap();
    let inner = Arc::new(RpcChannelInner::new(mapping));

    let lease1 = inner.acquire_slot().unwrap();
    assert_eq!(lease1.slot, 0);
    assert_eq!(lease1.epoch, 1);
    inner.release_slot(0);
    // Released slot rejects old epoch.
    let msg = b"hi";
    let (st, _) = inner.call_sync_raw(0, lease1.epoch, msg.as_ptr(), msg.len(), || false);
    assert_eq!(st, JS_STATUS_UNAVAILABLE);

    // Re-acquiring yields a strictly new epoch; old epoch remains rejected.
    let lease2 = inner.acquire_slot().unwrap();
    assert_eq!(lease2.slot, 0);
    assert_eq!(lease2.epoch, 2);
    let (st, _) = inner.call_sync_raw(0, lease1.epoch, msg.as_ptr(), msg.len(), || false);
    assert_eq!(st, JS_STATUS_UNAVAILABLE);

    // Simulated buggy peer sending a 0-byte RESP_CHUNK must fall back instead of looping forever.
    let srv = Arc::clone(&inner);
    let server_thread = thread::spawn(move || {
        while srv.slot_word(0, SLOT_STATE_OFF).load(Ordering::SeqCst) != STATE_REQ_READY {
            thread::yield_now();
        }
        let seq = srv.slot_word(0, SLOT_REQ_SEQ_OFF).load(Ordering::Acquire);
        srv.slot_word(0, SLOT_RESP_SEQ_OFF)
            .store(seq, Ordering::Relaxed);
        srv.slot_word(0, SLOT_RESP_LEN_OFF)
            .store(0, Ordering::Relaxed);
        srv.slot_word(0, SLOT_TOTAL_RESP_LEN_OFF)
            .store(100, Ordering::Relaxed);
        srv.slot_word(0, SLOT_RESP_STATUS_OFF)
            .store(WIRE_STATUS_OK, Ordering::Relaxed);
        srv.slot_word(0, SLOT_STATE_OFF)
            .store(STATE_RESP_CHUNK, Ordering::SeqCst);
    });
    let (st, reply) = inner.call_sync_raw(0, lease2.epoch, msg.as_ptr(), msg.len(), || false);
    server_thread.join().unwrap();
    assert_eq!(st, JS_STATUS_FALLBACK);
    assert!(reply.is_none());

    inner.close();
}

#[test]
fn concurrent_channel_lookups_and_lifecycle_mutations() {
    use std::sync::Barrier;

    let mut primary = RpcChannel::new().unwrap();
    primary.configure(test_config(), None, None, None).unwrap();
    let primary_id = primary.channel_id().unwrap();

    let lookup_threads = 8;
    let iterations = 250;
    let start = Arc::new(Barrier::new(lookup_threads + 1));

    let mut handles = Vec::with_capacity(lookup_threads);
    for _ in 0..lookup_threads {
        let start = Arc::clone(&start);
        handles.push(thread::spawn(move || {
            start.wait();
            for _ in 0..iterations {
                let found = lookup_channel(primary_id);
                assert!(found.is_some());
                if let Some(lease) = rpc_acquire_slot(primary_id) {
                    rpc_abort_slot(primary_id, lease.slot);
                    rpc_release_slot(primary_id, lease.slot);
                }
            }
        }));
    }

    // Concurrently register and close independent channels while readers take shared locks.
    start.wait();
    for _ in 0..16 {
        let mut temp = RpcChannel::new().unwrap();
        temp.configure(test_config(), None, None, None).unwrap();
        let temp_id = temp.channel_id().unwrap();
        assert_ne!(temp_id, primary_id);
        assert!(lookup_channel(temp_id).is_some());
        temp.close();
        assert!(lookup_channel(temp_id).is_none());
    }

    for handle in handles {
        handle.join().unwrap();
    }

    primary.close();
    assert!(lookup_channel(primary_id).is_none());
    assert!(rpc_acquire_slot(primary_id).is_none());
}

#[cfg(unix)]
#[test]
fn large_multi_chunk_replies_preserve_all_bytes() {
    use std::os::fd::AsRawFd;

    let (backing, child_sock) = platform::Mapping::test_take_child_doorbell_backing().unwrap();
    let layout = Layout::new(test_config()).unwrap();
    let mapping = backing.configure(layout, None).unwrap();
    let inner = Arc::new(RpcChannelInner::new(mapping));

    let lease = inner.acquire_slot().unwrap();
    let payloads: Vec<Vec<u8>> = vec![
        // >64 KiB with partial final chunk (33 * 4096 + 3 = 135,171 bytes).
        (0..135_171usize)
            .map(|i| ((i * 31 + 17) % 251) as u8)
            .collect(),
        // Exact multiple of slot_size >64 KiB (32 * 4096 = 131,072 bytes).
        (0..131_072usize)
            .map(|i| ((i * 13 + 5) % 251) as u8)
            .collect(),
    ];

    let srv = Arc::clone(&inner);
    let expected_server = payloads.clone();
    let child_fd = child_sock.as_raw_fd();
    let server_thread = thread::spawn(move || {
        for payload in &expected_server {
            loop {
                if srv
                    .slot_word(0, SLOT_STATE_OFF)
                    .compare_exchange(
                        STATE_REQ_READY,
                        STATE_IN_FLIGHT,
                        Ordering::SeqCst,
                        Ordering::Acquire,
                    )
                    .is_ok()
                {
                    break;
                }
                thread::yield_now();
            }
            let seq = srv.slot_word(0, SLOT_REQ_SEQ_OFF).load(Ordering::Acquire);
            let mut off = 0usize;
            while off < payload.len() {
                let n = (payload.len() - off).min(layout.slot_size);
                unsafe {
                    ptr::copy_nonoverlapping(payload.as_ptr().add(off), srv.slot_payload_ptr(0), n);
                }
                off += n;
                srv.slot_word(0, SLOT_RESP_SEQ_OFF)
                    .store(seq, Ordering::Relaxed);
                srv.slot_word(0, SLOT_RESP_LEN_OFF)
                    .store(n as u32, Ordering::Relaxed);
                srv.slot_word(0, SLOT_TOTAL_RESP_LEN_OFF)
                    .store(payload.len() as u32, Ordering::Relaxed);
                srv.slot_word(0, SLOT_RESP_STATUS_OFF)
                    .store(WIRE_STATUS_OK, Ordering::Relaxed);
                let next_state = if off < payload.len() {
                    STATE_RESP_CHUNK
                } else {
                    STATE_RESP_READY
                };
                srv.slot_word(0, SLOT_STATE_OFF)
                    .store(next_state, Ordering::SeqCst);
                if srv
                    .slot_word(0, SLOT_CLIENT_SLEEPING_OFF)
                    .load(Ordering::SeqCst)
                    != 0
                {
                    let b: u8 = 1;
                    unsafe {
                        libc::send(child_fd, (&raw const b).cast(), 1, libc::MSG_DONTWAIT);
                    }
                }
                if next_state == STATE_RESP_CHUNK {
                    while srv.slot_word(0, SLOT_STATE_OFF).load(Ordering::SeqCst)
                        == STATE_RESP_CHUNK
                    {
                        thread::yield_now();
                    }
                }
            }
        }
        drop(child_sock);
    });

    let req = b"chunked";
    for expected in &payloads {
        let (st, reply) = inner.call_sync_raw(0, lease.epoch, req.as_ptr(), req.len(), || false);
        assert_eq!(st, JS_STATUS_OK);
        assert_eq!(reply.as_deref(), Some(expected.as_slice()));
    }

    server_thread.join().unwrap();
    inner.close();
}

#[test]
fn slot_client_validation_close_and_bounds_parity() {
    let mut channel = RpcChannel::new().unwrap();
    channel.configure(test_config(), None, None, None).unwrap();
    let channel_id = channel.channel_id().unwrap();

    // Unknown channel, out-of-bounds slot, zero epoch, and unassigned slot are rejected.
    assert!(RpcSlotClient::new(u32::MAX, 0, 1).is_err());
    assert!(RpcSlotClient::new(channel_id, 4, 1).is_err());
    assert!(RpcSlotClient::new(channel_id, 0, 0).is_err());
    assert!(RpcSlotClient::new(channel_id, 0, 1).is_err());

    let lease = rpc_acquire_slot(channel_id).unwrap();
    // Stale/wrong epoch is rejected at construction.
    assert!(RpcSlotClient::new(channel_id, lease.slot, lease.epoch + 1).is_err());

    let inner = lookup_channel(channel_id).unwrap();
    let count_before = Arc::strong_count(&inner);

    let mut client = RpcSlotClient::new(channel_id, lease.slot, lease.epoch).unwrap();
    assert_eq!(client.slot(), lease.slot);
    assert_eq!(client.epoch(), lease.epoch);
    assert_eq!(Arc::strong_count(&inner), count_before + 1);

    // Pre-cancelled call reports CANCELLED without touching SHM.
    let req = b"ping";
    let (st, reply) = client.call_sync_raw(req.as_ptr(), req.len(), || true);
    assert_eq!(st, JS_STATUS_CANCELLED);
    assert!(reply.is_none());

    // Oversized request (> slot_size) falls back cleanly.
    let oversized = vec![0u8; 4097];
    let (st, reply) = client.call_sync_raw(oversized.as_ptr(), oversized.len(), || false);
    assert_eq!(st, JS_STATUS_FALLBACK);
    assert!(reply.is_none());

    // Closing the client releases its Arc reference immediately, is idempotent,
    // and leaves the underlying RpcChannel open for other leases.
    client.close();
    assert_eq!(Arc::strong_count(&inner), count_before);
    client.close();
    assert_eq!(Arc::strong_count(&inner), count_before);
    assert!(!inner.is_unavailable());

    // Calls on a closed client match lookup_channel == None parity.
    let (st, reply) = client.call_sync_raw(req.as_ptr(), req.len(), || false);
    assert_eq!(st, JS_STATUS_UNAVAILABLE);
    assert!(reply.is_none());
    let (st, reply) = client.call_sync_raw(req.as_ptr(), req.len(), || true);
    assert_eq!(st, JS_STATUS_CANCELLED);
    assert!(reply.is_none());

    // Releasing the slot invalidates an already-constructed client's epoch, even
    // after the same slot is re-leased with a newer epoch.
    let active_client = RpcSlotClient::new(channel_id, lease.slot, lease.epoch).unwrap();
    rpc_release_slot(channel_id, lease.slot);
    let (st, reply) = active_client.call_sync_raw(req.as_ptr(), req.len(), || false);
    assert_eq!(st, JS_STATUS_UNAVAILABLE);
    assert!(reply.is_none());
    let (st, reply) = active_client.call_sync_raw(req.as_ptr(), req.len(), || true);
    assert_eq!(st, JS_STATUS_CANCELLED);
    assert!(reply.is_none());

    let lease2 = rpc_acquire_slot(channel_id).unwrap();
    assert_eq!(lease2.slot, lease.slot);
    assert_ne!(lease2.epoch, lease.epoch);
    let (st, reply) = active_client.call_sync_raw(req.as_ptr(), req.len(), || false);
    assert_eq!(st, JS_STATUS_UNAVAILABLE);
    assert!(reply.is_none());

    // Closing the channel invalidates live clients and prevents new ones.
    let client2 = RpcSlotClient::new(channel_id, lease2.slot, lease2.epoch).unwrap();
    channel.close();
    assert!(RpcSlotClient::new(channel_id, lease2.slot, lease2.epoch).is_err());
    let (st, reply) = client2.call_sync_raw(req.as_ptr(), req.len(), || false);
    assert_eq!(st, JS_STATUS_UNAVAILABLE);
    assert!(reply.is_none());
    let (st, reply) = client2.call_sync_raw(req.as_ptr(), req.len(), || true);
    assert_eq!(st, JS_STATUS_CANCELLED);
    assert!(reply.is_none());
    drop(active_client);
    drop(client2);
    drop(inner);
}

#[cfg(unix)]
#[test]
fn slot_client_roundtrip_chunked_abort_rebind_and_eof() {
    use std::os::fd::AsRawFd;

    let (backing, child_sock) = platform::Mapping::test_take_child_doorbell_backing().unwrap();
    let layout = Layout::new(test_config()).unwrap();
    let mapping = backing.configure(layout, None).unwrap();
    let inner = Arc::new(RpcChannelInner::new(mapping));
    let reg = TestChannelGuard::register(Arc::clone(&inner));

    let lease1 = inner.acquire_slot().unwrap();
    let client1 = RpcSlotClient::new(reg.id(), lease1.slot, lease1.epoch).unwrap();

    // Deterministic signal sent once the server claims request 3 as IN_FLIGHT.
    let (in_flight_tx, in_flight_rx) = std::sync::mpsc::sync_channel::<()>(1);

    let srv = Arc::clone(&inner);
    let child_fd = child_sock.as_raw_fd();
    let server_thread = thread::spawn(move || {
        let mut served = 0u32;
        while served < 4 {
            let st = srv.slot_word(0, SLOT_STATE_OFF).load(Ordering::SeqCst);
            if st == STATE_REQ_READY
                && srv
                    .slot_word(0, SLOT_STATE_OFF)
                    .compare_exchange(
                        STATE_REQ_READY,
                        STATE_IN_FLIGHT,
                        Ordering::SeqCst,
                        Ordering::Acquire,
                    )
                    .is_ok()
            {
                let seq = srv.slot_word(0, SLOT_REQ_SEQ_OFF).load(Ordering::Acquire);
                let len = srv.slot_word(0, SLOT_REQ_LEN_OFF).load(Ordering::Acquire) as usize;
                let mut req = vec![0u8; len];
                unsafe {
                    ptr::copy_nonoverlapping(srv.slot_payload_ptr(0), req.as_mut_ptr(), len);
                }
                served += 1;
                if served == 1 || served == 4 {
                    // Single-slot echo (first on epoch 1, fourth after rebinding to epoch 2).
                    unsafe {
                        ptr::copy_nonoverlapping(req.as_ptr(), srv.slot_payload_ptr(0), len);
                    }
                    srv.slot_word(0, SLOT_RESP_SEQ_OFF)
                        .store(seq, Ordering::Relaxed);
                    srv.slot_word(0, SLOT_RESP_LEN_OFF)
                        .store(len as u32, Ordering::Relaxed);
                    srv.slot_word(0, SLOT_RESP_STATUS_OFF)
                        .store(WIRE_STATUS_OK, Ordering::Relaxed);
                    srv.slot_word(0, SLOT_STATE_OFF)
                        .store(STATE_RESP_READY, Ordering::SeqCst);
                    if srv
                        .slot_word(0, SLOT_CLIENT_SLEEPING_OFF)
                        .load(Ordering::SeqCst)
                        != 0
                    {
                        let b: u8 = 1;
                        unsafe {
                            libc::send(child_fd, (&raw const b).cast(), 1, libc::MSG_DONTWAIT);
                        }
                    }
                } else if served == 2 {
                    // Multi-chunk reply across 3 chunks.
                    let big: Vec<u8> = (0..10_000usize).map(|i| (i % 241) as u8).collect();
                    let mut off = 0usize;
                    while off < big.len() {
                        let n = (big.len() - off).min(layout.slot_size);
                        unsafe {
                            ptr::copy_nonoverlapping(
                                big.as_ptr().add(off),
                                srv.slot_payload_ptr(0),
                                n,
                            );
                        }
                        off += n;
                        srv.slot_word(0, SLOT_RESP_SEQ_OFF)
                            .store(seq, Ordering::Relaxed);
                        srv.slot_word(0, SLOT_RESP_LEN_OFF)
                            .store(n as u32, Ordering::Relaxed);
                        srv.slot_word(0, SLOT_TOTAL_RESP_LEN_OFF)
                            .store(big.len() as u32, Ordering::Relaxed);
                        srv.slot_word(0, SLOT_RESP_STATUS_OFF)
                            .store(WIRE_STATUS_OK, Ordering::Relaxed);
                        let next_state = if off < big.len() {
                            STATE_RESP_CHUNK
                        } else {
                            STATE_RESP_READY
                        };
                        srv.slot_word(0, SLOT_STATE_OFF)
                            .store(next_state, Ordering::SeqCst);
                        if srv
                            .slot_word(0, SLOT_CLIENT_SLEEPING_OFF)
                            .load(Ordering::SeqCst)
                            != 0
                        {
                            let b: u8 = 1;
                            unsafe {
                                libc::send(child_fd, (&raw const b).cast(), 1, libc::MSG_DONTWAIT);
                            }
                        }
                        if next_state == STATE_RESP_CHUNK {
                            while srv.slot_word(0, SLOT_STATE_OFF).load(Ordering::SeqCst)
                                == STATE_RESP_CHUNK
                            {
                                thread::yield_now();
                            }
                        }
                    }
                } else {
                    // Signal aborter once request 3 is deterministically IN_FLIGHT,
                    // then wait for client abort_slot and clear quarantine.
                    in_flight_tx.send(()).unwrap();
                    while srv.slot_word(0, SLOT_STATE_OFF).load(Ordering::SeqCst) == STATE_IN_FLIGHT
                    {
                        thread::sleep(Duration::from_millis(1));
                    }
                    assert_eq!(
                        srv.slot_word(0, SLOT_STATE_OFF).load(Ordering::SeqCst),
                        STATE_ABANDONED
                    );
                    srv.slot_word(0, SLOT_STATE_OFF)
                        .store(STATE_IDLE, Ordering::Release);
                }
            } else {
                thread::yield_now();
            }
        }
        drop(child_sock);
    });

    // 1. Single-slot echo via RpcSlotClient.
    let msg = b"slot client echo";
    let (st, reply) = client1.call_sync_raw(msg.as_ptr(), msg.len(), || false);
    assert_eq!(st, JS_STATUS_OK);
    assert_eq!(reply.as_deref(), Some(msg.as_slice()));

    // 2. Multi-chunk reply via RpcSlotClient.
    let (st, reply) = client1.call_sync_raw(msg.as_ptr(), msg.len(), || false);
    assert_eq!(st, JS_STATUS_OK);
    let expected: Vec<u8> = (0..10_000usize).map(|i| (i % 241) as u8).collect();
    assert_eq!(reply, Some(expected));

    // 3. Mid-flight abort_slot cancels RpcSlotClient and concurrent call falls back.
    let dup_client = RpcSlotClient::new(reg.id(), lease1.slot, lease1.epoch).unwrap();
    let abort_inner = Arc::clone(&inner);
    let aborter = thread::spawn(move || {
        in_flight_rx
            .recv_timeout(Duration::from_secs(5))
            .expect("server did not claim request 3 as IN_FLIGHT in time");
        let probe = b"x";
        let (dup_st, dup_reply) = dup_client.call_sync_raw(probe.as_ptr(), probe.len(), || false);
        assert_eq!(dup_st, JS_STATUS_FALLBACK);
        assert!(dup_reply.is_none());
        abort_inner.abort_slot(0);
    });
    let (st, reply) = client1.call_sync_raw(msg.as_ptr(), msg.len(), || false);
    aborter.join().unwrap();
    assert_eq!(st, JS_STATUS_CANCELLED);
    assert!(reply.is_none());

    // Wait for simulated server to clear ABANDONED -> IDLE.
    let reset_deadline = Instant::now() + Duration::from_secs(2);
    while inner.slot_word(0, SLOT_STATE_OFF).load(Ordering::Acquire) != STATE_IDLE
        && Instant::now() < reset_deadline
    {
        thread::sleep(Duration::from_millis(1));
    }

    // 4. Release & re-acquire slot: old client1 is rejected as UNAVAILABLE while
    // new client2 bound to lease2 succeeds.
    inner.release_slot(0);
    let lease2 = inner.acquire_slot().unwrap();
    assert_ne!(lease2.epoch, lease1.epoch);
    let (st, reply) = client1.call_sync_raw(msg.as_ptr(), msg.len(), || false);
    assert_eq!(st, JS_STATUS_UNAVAILABLE);
    assert!(reply.is_none());

    let client2 = RpcSlotClient::new(reg.id(), lease2.slot, lease2.epoch).unwrap();
    let msg2 = b"rebound epoch";
    let (st, reply) = client2.call_sync_raw(msg2.as_ptr(), msg2.len(), || false);
    assert_eq!(st, JS_STATUS_OK);
    assert_eq!(reply.as_deref(), Some(msg2.as_slice()));

    // 5. Peer EOF makes live RpcSlotClient immediately report UNAVAILABLE.
    server_thread.join().unwrap();
    let deadline = Instant::now() + Duration::from_secs(2);
    while !inner.is_unavailable() && Instant::now() < deadline {
        thread::sleep(Duration::from_millis(2));
    }
    assert!(inner.is_unavailable());
    let (st, reply) = client2.call_sync_raw(msg2.as_ptr(), msg2.len(), || false);
    assert_eq!(st, JS_STATUS_UNAVAILABLE);
    assert!(reply.is_none());

    inner.close();
}
