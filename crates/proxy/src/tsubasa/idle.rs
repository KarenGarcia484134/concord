use std::ops::Deref;
use std::sync::atomic::{AtomicUsize, Ordering};
use std::sync::{Arc, Mutex, Weak};
use std::time::Duration;

use concord_common::sync::lock;
use tokio::sync::Notify;
use tokio::time::Instant;

use super::Session;
use crate::session_slot::SessionSlot;

pub(super) const IDLE_TIMEOUT: Duration = Duration::from_secs(60);

pub(super) struct Activity {
    active: AtomicUsize,
    last_active: Mutex<Instant>,
    changed: Notify,
}

impl Activity {
    pub(super) fn new() -> Arc<Self> {
        Arc::new(Self {
            active: AtomicUsize::new(0),
            last_active: Mutex::new(Instant::now()),
            changed: Notify::new(),
        })
    }

    pub(super) fn stopped(&self) {
        self.changed.notify_one();
    }
}

pub(super) struct Lease(Arc<Session>);

impl Lease {
    pub(super) fn acquire(session: Arc<Session>) -> Option<Self> {
        {
            let _last = lock(&session.activity.last_active);
            if session.stopping.load(Ordering::Acquire) {
                return None;
            }
            session.activity.active.fetch_add(1, Ordering::Relaxed);
        }
        Some(Self(session))
    }
}

impl Deref for Lease {
    type Target = Session;

    fn deref(&self) -> &Session {
        &self.0
    }
}

impl Drop for Lease {
    fn drop(&mut self) {
        let activity = &self.0.activity;
        let mut last = lock(&activity.last_active);
        if activity.active.fetch_sub(1, Ordering::Relaxed) == 1 {
            *last = Instant::now();
            activity.changed.notify_one();
        }
    }
}

pub(super) async fn evict_idle(
    session: Weak<Session>,
    slot: Weak<SessionSlot<Session>>,
    activity: Arc<Activity>,
) {
    loop {
        if session
            .upgrade()
            .is_none_or(|s| s.stopping.load(Ordering::Acquire))
        {
            return;
        }
        let deadline = {
            let last = lock(&activity.last_active);
            (activity.active.load(Ordering::Relaxed) == 0).then(|| *last + IDLE_TIMEOUT)
        };
        if let Some(deadline) = deadline {
            tokio::select! {
                _ = activity.changed.notified() => continue,
                () = tokio::time::sleep_until(deadline) => {}
            }
            let Some(session) = session.upgrade() else {
                return;
            };
            let evict = {
                let last = lock(&activity.last_active);
                if activity.active.load(Ordering::Relaxed) == 0 && last.elapsed() >= IDLE_TIMEOUT {
                    session.stop();
                    true
                } else {
                    false
                }
            };
            if evict {
                if let Some(slot) = slot.upgrade() {
                    slot.forget(&session);
                }
                return;
            }
        } else {
            activity.changed.notified().await;
        }
    }
}
