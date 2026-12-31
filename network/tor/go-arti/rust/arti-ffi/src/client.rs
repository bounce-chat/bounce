//! The long-lived object behind an `arti_client_t` handle.

use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Condvar, Mutex, Weak};
use std::time::Duration;

use arti_client::{BootstrapBehavior, DormantMode, TorClient};
use futures::StreamExt as _;
use serde::Serialize;
use tokio::runtime::Runtime;
use tokio::sync::watch;
use tor_rtcompat::PreferredRuntime;

use crate::config::Config;
use crate::events::{self, Event, Queue, Sender};
use crate::onion::{self, AddRequest, AddResponse, OnionListener};
use crate::stream::{await_signal, CancelToken, IoError, Stream};

/// The bootstrap snapshot reported by `arti_bootstrap_status`.
#[derive(Debug, Clone, Serialize)]
pub struct BootstrapStatus {
    /// Completion percentage, 0-100.
    pub progress: u8,
    /// Machine-readable phase name.
    pub tag: String,
    /// Human-readable phase description.
    pub summary: String,
    /// `"up"` or `"down"`.
    pub liveness: &'static str,
}

/// A running Arti client, holding its runtime, event queue, and live onion
/// listeners.
pub struct Client {
    /// The tokio runtime every Arti task runs on. Shared with live listeners
    /// and streams so freeing `Client` before a connection finishes closing
    /// never causes a use-after-free.
    runtime: Arc<Runtime>,
    /// The Arti client itself.
    tor: Arc<TorClient<PreferredRuntime>>,
    /// Parsed configuration.
    config: Config,
    /// Producer handle for asynchronous events.
    events: Sender,
    /// Consumer side, drained by `arti_next_event`.
    queue: Mutex<Queue>,
    /// Live onion listeners so `shutdown` can stop publishing them right away.
    listeners: Mutex<Vec<Weak<OnionListener>>>,
    /// Whether the network is currently enabled.
    net_enabled: AtomicBool,
    /// Whether `start` has run.
    started: AtomicBool,
    /// Signalled on `shutdown` to unblock connects, accepts, and streams.
    shutdown_tx: watch::Sender<bool>,
    /// Signalled by `shutdown`, awaited by `wait`.
    exit: (Mutex<bool>, Condvar),
}

impl Client {
    /// Build a client from the JSON configuration handed over by Go.
    ///
    /// This creates the Arti client without touching the network; bootstrap is
    /// started later when `set_network_enabled(true)` is called.
    pub fn new(config_json: &str) -> Result<Client, String> {
        install_crypto_provider();
        install_log_subscriber();

        let config = Config::from_json(config_json)?;
        let tor_config = config.to_tor_client_config()?;

        create_private_dir(&config.state_dir())
            .map_err(|e| format!("cannot create state directory: {e}"))?;
        purge_stale_onion_state(&config.state_dir());
        create_private_dir(&config.cache_dir())
            .map_err(|e| format!("cannot create cache directory: {e}"))?;

        let runtime = Arc::new(
            tokio::runtime::Builder::new_multi_thread()
                .enable_all()
                .build()
                .map_err(|e| format!("cannot start async runtime: {e}"))?,
        );

        let tor = runtime.block_on(async {
            let rt = PreferredRuntime::current()
                .map_err(|e| format!("cannot obtain async runtime: {e}"))?;
            TorClient::with_runtime(rt)
                .config(tor_config)
                .bootstrap_behavior(BootstrapBehavior::Manual)
                .create_unbootstrapped()
                .map_err(|e| format!("cannot create Tor client: {e}"))
        })?;

        let (events, queue) = events::channel();
        let (shutdown_tx, _) = watch::channel(false);

        Ok(Client {
            runtime,
            tor,
            config,
            events,
            queue: Mutex::new(queue),
            listeners: Mutex::new(Vec::new()),
            net_enabled: AtomicBool::new(false),
            started: AtomicBool::new(false),
            shutdown_tx,
            exit: (Mutex::new(false), Condvar::new()),
        })
    }

    /// Start the bootstrap-status pump. Does not open any local sockets.
    pub fn start(&self) -> Result<(), String> {
        if self.started.swap(true, Ordering::SeqCst) {
            return Err("already started".to_string());
        }

        self.spawn_bootstrap_watcher();

        if !self.config.disable_network {
            self.set_network_enabled(true)?;
        }
        Ok(())
    }

    /// Forward Arti's bootstrap progress to the event queue.
    fn spawn_bootstrap_watcher(&self) {
        let mut stream = self.tor.bootstrap_events();
        let events = self.events.clone();
        self.runtime.spawn(async move {
            let mut last = u8::MAX;
            while let Some(status) = stream.next().await {
                let snapshot = summarize(&status);
                if snapshot.progress != last {
                    last = snapshot.progress;
                    events.send(Event::StatusClient {
                        progress: snapshot.progress,
                        tag: snapshot.tag,
                        summary: snapshot.summary,
                    });
                }
            }
        });
    }

    /// The current bootstrap phase.
    pub fn bootstrap_status(&self) -> BootstrapStatus {
        summarize(&self.tor.bootstrap_status())
    }

    /// Enable or disable use of the wider Tor network.
    pub fn set_network_enabled(&self, enabled: bool) -> Result<(), String> {
        if self.net_enabled.swap(enabled, Ordering::SeqCst) == enabled {
            return Ok(());
        }
        if enabled {
            self.tor.set_dormant(DormantMode::Normal);
            let tor = Arc::clone(&self.tor);
            self.runtime.spawn(async move {
                // Errors surface through the bootstrap status; a failed attempt
                // must not take down the client.
                let _ = tor.bootstrap().await;
            });
        } else {
            self.tor.set_dormant(DormantMode::Soft);
        }
        Ok(())
    }

    /// Whether the network is currently enabled.
    pub fn network_enabled(&self) -> bool {
        self.net_enabled.load(Ordering::SeqCst)
    }

    /// Open an outbound Tor stream directly to `host:port`, aborting promptly
    /// if `cancel` triggers or the client shuts down.
    pub fn connect(
        &self,
        host: &str,
        port: u16,
        cancel: Option<&CancelToken>,
    ) -> Result<Stream, IoError> {
        if *self.shutdown_tx.borrow() {
            return Err(IoError::Closed);
        }
        if let Some(tok) = cancel {
            if tok.is_cancelled() {
                return Err(IoError::Other("dial cancelled".to_string()));
            }
        }
        if host.is_empty() || port == 0 {
            return Err(IoError::Other("invalid target address".to_string()));
        }

        let mut shutdown_rx = self.shutdown_tx.subscribe();
        let mut cancel_rx = cancel.map(|tok| tok.subscribe());

        self.runtime.block_on(async {
            let cancel_fut = async {
                match cancel_rx.as_mut() {
                    Some(rx) => await_signal(rx).await,
                    None => std::future::pending::<()>().await,
                }
            };

            tokio::select! {
                biased;
                _ = await_signal(&mut shutdown_rx) => Err(IoError::Closed),
                _ = cancel_fut => Err(IoError::Other("dial cancelled".to_string())),
                res = self.tor.connect((host, port)) => match res {
                    Ok(data_stream) => Ok(Stream::from_data_stream(
                        Arc::clone(&self.runtime),
                        data_stream,
                        self.shutdown_tx.subscribe(),
                    )),
                    Err(e) => Err(IoError::Other(e.to_string())),
                },
            }
        })
    }

    /// Launch an onion service and return its metadata and in-process listener.
    pub fn onion_listen(
        &self,
        req: &AddRequest,
    ) -> Result<(AddResponse, Arc<OnionListener>), String> {
        if *self.shutdown_tx.borrow() {
            return Err("tor client is closed".to_string());
        }

        // Onion services need a bootstrapped client.
        self.set_network_enabled(true)?;

        // Wait for bootstrap rather than racing the background bootstrap task,
        // while staying responsive to shutdown.
        let mut shutdown_rx = self.shutdown_tx.subscribe();
        self.runtime.block_on(async {
            tokio::select! {
                biased;
                _ = await_signal(&mut shutdown_rx) => Err("tor client is closed".to_string()),
                res = self.tor.bootstrap() => res.map_err(|e| format!("failed to bootstrap: {e}")),
            }
        })?;

        let _guard = self.runtime.enter();
        let (resp, listener) = onion::launch(
            Arc::clone(&self.runtime),
            &self.tor,
            req,
            self.events.clone(),
            self.shutdown_tx.subscribe(),
        )?;

        let mut listeners = self.listeners.lock().expect("poisoned lock");
        listeners.retain(|w| w.strong_count() > 0);
        listeners.push(Arc::downgrade(&listener));

        Ok((resp, listener))
    }

    /// Wait up to `timeout` for the next asynchronous event.
    pub fn next_event(&self, timeout: Duration) -> Option<Event> {
        let queue = self.queue.lock().expect("poisoned lock");
        queue.next(timeout)
    }

    /// Ask the client to stop; unblocks `wait`, connects, accepts, and streams.
    pub fn shutdown(&self) {
        self.shutdown_tx.send_replace(true);

        let listeners: Vec<_> = self
            .listeners
            .lock()
            .expect("poisoned lock")
            .drain(..)
            .filter_map(|w| w.upgrade())
            .collect();
        for listener in listeners {
            listener.close();
        }

        let (lock, cvar) = &self.exit;
        *lock.lock().expect("poisoned lock") = true;
        cvar.notify_all();
    }

    /// Block until `shutdown` is called.
    pub fn wait(&self) {
        let (lock, cvar) = &self.exit;
        let mut done = lock.lock().expect("poisoned lock");
        while !*done {
            done = cvar.wait(done).expect("poisoned lock");
        }
    }
}

/// Discard onion service state left by earlier runs.
///
/// Our keystore is ephemeral, so the introduction point keys backing any
/// persisted service state are gone the moment the process exits. Leaving that
/// state behind means the next launch either adopts it and finds the keys
/// missing, or simply accumulates a directory per run forever. Neither is
/// useful, so it goes.
///
/// Best-effort: a failure here costs disk space, not correctness, and Arti's
/// own liveness checks keep this from touching an instance another process is
/// using.
fn purge_stale_onion_state(state_dir: &std::path::Path) {
    use fs_mistrust::Mistrust;
    use tor_persist::slug::SlugRef;
    use tor_persist::state_dir::{
        InstancePurgeHandler, InstancePurgeInfo, InstanceStateHandle, Liveness, StateDirectory,
    };

    /// Disposes of every instance offered to it.
    struct PurgeAll;

    impl InstancePurgeHandler for PurgeAll {
        fn kind(&self) -> &'static str {
            // Matches the directory tor-hsservice stores its instances under.
            "hss"
        }
        fn name_filter(
            &mut self,
            _: &SlugRef,
        ) -> std::result::Result<Liveness, tor_persist::Error> {
            Ok(Liveness::PossiblyUnused)
        }
        fn age_filter(
            &mut self,
            _: &SlugRef,
            _: Duration,
        ) -> std::result::Result<Liveness, tor_persist::Error> {
            Ok(Liveness::PossiblyUnused)
        }
        fn dispose(
            &mut self,
            _info: &InstancePurgeInfo,
            handle: InstanceStateHandle,
        ) -> std::result::Result<(), tor_persist::Error> {
            handle.purge()
        }
    }

    // Match the permission policy used for the client itself: police what we
    // create, not the directories above it.
    let mut mistrust = Mistrust::builder();
    mistrust.ignore_prefix(state_dir.to_path_buf());
    let Ok(mistrust) = mistrust.build() else {
        return;
    };

    let Ok(dir) = StateDirectory::new(state_dir, &mistrust) else {
        return;
    };
    let _ = dir.purge_instances(std::time::SystemTime::now(), &mut PurgeAll);
}

/// Create a directory that only its owner can read.
///
/// These hold onion keys and directory state, and Arti refuses to use them if
/// they are group- or world-accessible, so the mode has to be set at creation
/// rather than left to the umask.
fn create_private_dir(path: &std::path::Path) -> std::io::Result<()> {
    let mut builder = std::fs::DirBuilder::new();
    builder.recursive(true);
    #[cfg(unix)]
    {
        use std::os::unix::fs::DirBuilderExt as _;
        builder.mode(0o700);
    }
    match builder.create(path) {
        // recursive(true) already tolerates an existing directory, but a
        // pre-existing one keeps whatever mode it had; Arti will complain if
        // that is too permissive, which is the right outcome.
        Ok(()) => Ok(()),
        Err(e) if e.kind() == std::io::ErrorKind::AlreadyExists => Ok(()),
        Err(e) => Err(e),
    }
}

/// Install Arti's log subscriber from the `LIBTOR_LOG` environment variable.
///
/// Records are queued for the caller either way; `LIBTOR_LOG` additionally
/// mirrors them to stderr, which is the quickest way to see what Arti is doing
/// without wiring anything up. A library has no business installing a global
/// subscriber uninvited, so this does nothing unless the variable is set or
/// the caller asks via `arti_log_enable`.
fn install_log_subscriber() {
    static ONCE: std::sync::Once = std::sync::Once::new();
    ONCE.call_once(|| {
        let Ok(directives) = std::env::var("LIBTOR_LOG") else {
            return;
        };
        if directives.trim().is_empty() {
            return;
        }
        crate::logs::install(&directives, true);
    });
}

/// Select the rustls crypto provider for this process.
///
/// rustls 0.23 requires the application to choose, and Arti deliberately does
/// not choose on our behalf. Installing it is idempotent and racy-safe: a
/// second call returns an error, which is exactly the "someone already chose"
/// case and is fine to ignore.
fn install_crypto_provider() {
    static ONCE: std::sync::Once = std::sync::Once::new();
    ONCE.call_once(|| {
        let _ = rustls::crypto::ring::default_provider().install_default();
    });
}

/// Condense Arti's bootstrap status into the shape reported over FFI.
fn summarize(status: &arti_client::status::BootstrapStatus) -> BootstrapStatus {
    use arti_client::status::BlockageKind;

    // `ready_for_traffic` is the authority for everything here. Arti's
    // `as_frac` is an explicitly heuristic progress estimate that can reach 1.0
    // shortly before the client can actually act on a request. Deriving
    // completion and liveness from the same signal keeps the two from
    // disagreeing.
    let ready = status.ready_for_traffic();

    let mut progress = (status.as_frac() * 100.0).round().clamp(0.0, 100.0) as u8;
    if ready {
        progress = 100;
    } else {
        progress = progress.min(99);
    }

    let (tag, summary) = if ready {
        ("done", "Done".to_string())
    } else if let Some(blockage) = status.blocked() {
        // Being disabled is the normal state before the caller enables the
        // network, and briefly after, until the bootstrap task gets going. It
        // is not a fault, so it must not be reported as one.
        if matches!(blockage.kind(), BlockageKind::Disabled) {
            ("starting", "Waiting to bootstrap".to_string())
        } else {
            ("problem", blockage.to_string())
        }
    } else if progress > 0 {
        ("loading_status", status.to_string())
    } else {
        ("starting", "Starting".to_string())
    };

    BootstrapStatus {
        progress,
        tag: tag.to_string(),
        summary,
        liveness: if ready { "up" } else { "down" },
    }
}
