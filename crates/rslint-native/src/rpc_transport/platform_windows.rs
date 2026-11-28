//! Windows shared-memory section and event-handle doorbell backend.
// cspell:words wakeups socketpair rsrpc

use super::DoorbellEvent;
use crate::rpc_transport::protocol::{Layout, RpcMapping, GLOBAL_MAGIC_OFFSET, RPC_MAGIC};
use crate::shm::{windows::WinHandle, ShmBacking, ShmCommit, ShmProt, ShmSection, ShmView};
use std::io;
use std::ptr;
use std::sync::atomic::{AtomicU32, Ordering};
use windows_sys::Win32::{
    Foundation::WAIT_OBJECT_0,
    System::Threading::{
        CreateEventW, OpenProcess, SetEvent, WaitForMultipleObjects, INFINITE, PROCESS_SYNCHRONIZE,
    },
};

fn create_event(manual_reset: bool) -> io::Result<WinHandle> {
    let raw = unsafe { CreateEventW(ptr::null(), i32::from(manual_reset), 0, ptr::null()) };
    // SAFETY: `raw` was just returned by `CreateEventW` and is uniquely owned here.
    unsafe { WinHandle::from_raw(raw) }.ok_or_else(io::Error::last_os_error)
}

/// Windows transfers duplicated handles dynamically during `transportRpcOpen`,
/// so no OS resources are allocated before `configure()`.
pub struct Backing {
    shm: ShmBacking,
}

impl Backing {
    pub fn new() -> io::Result<Self> {
        Ok(Self {
            shm: ShmBacking::new(c"rsrpc")?,
        })
    }

    pub fn fd(&self) -> Option<i32> {
        self.shm.fd()
    }

    pub fn doorbell_fd(&self) -> Option<i32> {
        None
    }

    pub fn after_spawn(&mut self) {}

    pub fn configure(self, layout: Layout, peer_pid: Option<u32>) -> io::Result<Mapping> {
        // Eager commit ensures both Node and Go can read/write every slot
        // without VirtualAlloc races.
        let section = self.shm.into_section(layout.capacity, ShmCommit::Eager)?;
        let view = section.map_view(layout.capacity, ShmProt::ReadWrite)?;
        let node_to_go = create_event(false)?;
        let go_to_node = create_event(false)?;
        let close_event = create_event(true)?;
        // Best-effort peer process handle for immediate crash wakeups on Windows
        // (mirrors Unix socketpair EOF). If restricted, close_event still wakes on IpcClient close.
        let peer_process = peer_pid.filter(|&pid| pid != 0).and_then(|pid| {
            // SAFETY: handle was just opened by `OpenProcess` and is uniquely owned here.
            unsafe { WinHandle::from_raw(OpenProcess(PROCESS_SYNCHRONIZE, 0, pid)) }
        });
        unsafe {
            AtomicU32::from_ptr(view.as_ptr().add(GLOBAL_MAGIC_OFFSET).cast())
                .store(RPC_MAGIC, Ordering::Release);
        }
        Ok(Mapping {
            view,
            peer_process,
            close_event,
            go_to_node,
            node_to_go,
            section,
            layout,
        })
    }
}

pub struct Mapping {
    // Drop mapped view first, then event/process handles, then backing section.
    view: ShmView,
    peer_process: Option<WinHandle>,
    close_event: WinHandle,
    go_to_node: WinHandle,
    node_to_go: WinHandle,
    section: ShmSection,
    layout: Layout,
}

impl Mapping {
    pub fn base(&self) -> *mut u8 {
        self.view.as_ptr()
    }

    pub fn layout(&self) -> Layout {
        self.layout
    }

    pub fn descriptor(
        &self,
        _inherited_fd: Option<i32>,
        _inherited_doorbell_fd: Option<i32>,
    ) -> RpcMapping {
        RpcMapping {
            version: self.layout.version,
            fd: None,
            doorbell_fd: None,
            handle: Some(self.section.handle_decimal()),
            node_to_go_event: Some(self.node_to_go.decimal()),
            go_to_node_event: Some(self.go_to_node.decimal()),
            process_id: Some(std::process::id()),
        }
    }

    pub fn ring_node_to_go(&self) {
        unsafe {
            let _ = SetEvent(self.node_to_go.as_raw());
        }
    }

    pub fn signal_close(&self) {
        unsafe {
            let _ = SetEvent(self.close_event.as_raw());
        }
    }

    pub fn wait_go_to_node(&self) -> DoorbellEvent {
        let (handles, count) = match &self.peer_process {
            Some(peer) => (
                [
                    self.go_to_node.as_raw(),
                    self.close_event.as_raw(),
                    peer.as_raw(),
                ],
                3u32,
            ),
            None => (
                [
                    self.go_to_node.as_raw(),
                    self.close_event.as_raw(),
                    ptr::null_mut(),
                ],
                2u32,
            ),
        };
        let rc = unsafe { WaitForMultipleObjects(count, handles.as_ptr(), 0, INFINITE) };
        if rc == WAIT_OBJECT_0 {
            DoorbellEvent::Wake
        } else {
            DoorbellEvent::Closed
        }
    }
}
