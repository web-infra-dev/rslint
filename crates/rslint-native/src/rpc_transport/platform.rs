//! Platform-specific bidirectional shared memory and anonymous OS doorbell
//! backing for the synchronous RPC transport.

#[cfg(unix)]
#[path = "platform_unix.rs"]
mod imp;

#[cfg(windows)]
#[path = "platform_windows.rs"]
mod imp;

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum DoorbellEvent {
    Wake,
    Closed,
}

pub(super) use imp::{Backing, Mapping};

// Ensure `Mapping` stays `Send + Sync` via auto-trait derivation from its
// `ShmView`/`ShmSection`/OS handle fields without `unsafe impl`.
const _: fn() = || {
    fn assert_send_sync<T: Send + Sync>() {}
    assert_send_sync::<Mapping>();
};
