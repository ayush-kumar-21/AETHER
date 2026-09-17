//! The remote link: a paired phone driving this desktop's engine.
//!
//! Aether automates the machine it runs on, so a phone has no desktop of its
//! own to drive. Mobile Aether is a remote control for a desktop Aether, and
//! this is the wire between them.
//!
//! The transport is iroh: QUIC dialled by public key, hole-punched where the
//! network allows and relayed where it does not, so it works on cellular with
//! no VPN and no port forwarding. The property that carries the security
//! design is that a peer's identity *is* its public key — [`Connection::
//! remote_id`] returns it only once the TLS handshake has proved possession of
//! the private half, so authorisation is an allowlist of keys rather than a
//! bearer token that can leak.
//!
//! Relays forward packets they cannot read. A malicious relay can drop traffic
//! and see that two keys are talking; it cannot read a command, inject one, or
//! impersonate either side.
//!
//! The frames on the wire are the protocol lines from `backend/protocol`,
//! unchanged and unparsed — commands up, events down, one JSON object per
//! line. This module forwards bytes and never inspects them, so a command
//! added to `protocol.go` works here the day it lands. The one exception is the
//! very first line, which is the handshake below.
//!
//! See `docs/superpowers/specs/2026-09-18-remote-access-design.md` for the
//! threat model this implements.

use std::collections::HashSet;
use std::sync::Mutex;
use std::time::{Duration, Instant};

use iroh::endpoint::Connection;
use iroh::{Endpoint, EndpointId};
use tokio::io::{AsyncBufRead, AsyncBufReadExt, BufReader};
use tokio::sync::broadcast;

/// The application protocol name. Bumped only for a breaking wire change; a new
/// command or event is not one, because this layer does not read them.
pub const ALPN: &[u8] = b"aether/remote/1";

/// How long a pairing token is good for.
///
/// Two minutes is long enough to walk to the other device and scan a code, and
/// short enough that a token seen over someone's shoulder is worthless by the
/// time they act on it. This is the weakest link in the design and it is
/// deliberately the shortest-lived one.
const PAIRING_WINDOW: Duration = Duration::from_secs(120);

/// A connecting peer must say hello before the stream becomes the protocol.
///
/// Bounded so a peer that opens a stream and then says nothing cannot hold a
/// task open indefinitely.
const HANDSHAKE_TIMEOUT: Duration = Duration::from_secs(10);

/// Longest handshake line accepted, in bytes. A hello is ~100 bytes; this is
/// slack, not a budget.
const MAX_HANDSHAKE: usize = 512;

/// Longest protocol line accepted from a paired peer.
///
/// A `submit` is a sentence. 64KiB is far more than one and far less than a
/// peer can use to exhaust this process.
const MAX_LINE: usize = 64 * 1024;

/// Read one newline-terminated line, refusing to buffer more than `max` bytes.
///
/// `AsyncBufReadExt::lines` reads to the newline with no ceiling, so a peer that
/// sends bytes and never a newline makes this process grow until it dies —
/// before it has authenticated, in the handshake's case. Checking the length
/// *after* the read, which is what this replaces, tests a string that has
/// already been paid for.
async fn read_capped<R>(reader: &mut R, max: usize) -> std::io::Result<Option<String>>
where
    R: AsyncBufRead + Unpin,
{
    let too_long = || std::io::Error::new(std::io::ErrorKind::InvalidData, "line too long");
    let mut line = Vec::new();
    loop {
        // The borrow of `reader` has to end before `consume`, hence the block.
        let (done, eof, consumed) = {
            let available = reader.fill_buf().await?;
            if available.is_empty() {
                (false, true, 0)
            } else {
                match available.iter().position(|&b| b == b'\n') {
                    Some(at) => {
                        if line.len() + at > max {
                            return Err(too_long());
                        }
                        line.extend_from_slice(&available[..at]);
                        (true, false, at + 1)
                    }
                    None => {
                        if line.len() + available.len() > max {
                            return Err(too_long());
                        }
                        line.extend_from_slice(available);
                        let n = available.len();
                        (false, false, n)
                    }
                }
            }
        };
        reader.consume(consumed);
        if eof {
            return Ok((!line.is_empty()).then(|| String::from_utf8_lossy(&line).into_owned()));
        }
        if done {
            return Ok(Some(String::from_utf8_lossy(&line).into_owned()));
        }
    }
}

/// The first line a client sends. `pair` is present only while pairing.
#[derive(serde::Serialize, serde::Deserialize, Debug, Default)]
pub struct Hello {
    pub v: u32,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub pair: Option<String>,
}

/// Why a connection was refused. Returned to the peer before the close so the
/// phone can say something better than "failed".
#[derive(Debug, PartialEq, Eq)]
pub enum Denied {
    /// Not in the allowlist, and no pairing token offered.
    NotPaired,
    /// A token was offered but is wrong, expired, or already spent.
    BadToken,
    /// The hello was malformed, oversized, or never arrived.
    BadHandshake,
}

impl Denied {
    fn reason(&self) -> &'static str {
        match self {
            Denied::NotPaired => "this device is not paired with that desktop",
            Denied::BadToken => "the pairing code is wrong or has expired",
            Denied::BadHandshake => "the client did not open the connection correctly",
        }
    }
}

struct PairingToken {
    secret: [u8; 32],
    expires: Instant,
}

/// What survives a restart: this desktop's identity, and who may reach it.
///
/// Both have to be durable or the feature does not work. A regenerated secret
/// key means a new `EndpointId`, which silently unpairs every phone — the
/// desktop the QR code pointed at no longer exists. A forgotten allowlist means
/// re-pairing after every launch.
#[derive(serde::Serialize, serde::Deserialize, Default)]
struct Stored {
    /// The iroh secret key, hex. This *is* the desktop's identity; anyone
    /// holding it can be this machine to every paired device.
    secret: Option<String>,
    paired: Vec<String>,
}

/// The on-disk half of [`Auth`].
///
/// Deliberately a whole-file rewrite on every change rather than anything
/// incremental: the file is a key and a short list of keys, it changes when a
/// human pairs or revokes a device, and a partial write of an allowlist is a
/// much worse failure than a slow one.
pub struct Store {
    path: std::path::PathBuf,
}

impl Store {
    pub fn new(path: std::path::PathBuf) -> Self {
        Self { path }
    }

    fn read(&self) -> Stored {
        std::fs::read_to_string(&self.path)
            .ok()
            .and_then(|raw| serde_json::from_str(&raw).ok())
            .unwrap_or_default()
    }

    fn write(&self, stored: &Stored) {
        if let Some(parent) = self.path.parent() {
            let _ = std::fs::create_dir_all(parent);
        }
        let Ok(raw) = serde_json::to_string_pretty(stored) else {
            return;
        };
        if std::fs::write(&self.path, raw).is_err() {
            eprintln!("[aether] could not save remote-access settings");
            return;
        }
        // The secret key is in here. World-readable by default is not the
        // right answer for a file that is this machine's identity.
        #[cfg(unix)]
        {
            use std::os::unix::fs::PermissionsExt;
            let _ = std::fs::set_permissions(&self.path, std::fs::Permissions::from_mode(0o600));
        }
    }

    /// This desktop's secret key, generating and saving one on first use.
    pub fn secret_key(&self) -> iroh::SecretKey {
        let mut stored = self.read();
        if let Some(key) = stored
            .secret
            .as_deref()
            .and_then(from_hex)
            .map(|bytes| iroh::SecretKey::from_bytes(&bytes))
        {
            return key;
        }
        let mut bytes = [0u8; 32];
        getrandom::fill(&mut bytes).expect("the OS must be able to provide randomness");
        stored.secret = Some(to_hex(&bytes));
        self.write(&stored);
        iroh::SecretKey::from_bytes(&bytes)
    }

    fn paired(&self) -> Vec<EndpointId> {
        self.read()
            .paired
            .iter()
            .filter_map(|k| k.parse().ok())
            .collect()
    }

    fn set_paired(&self, keys: &HashSet<EndpointId>) {
        let mut stored = self.read();
        stored.paired = keys.iter().map(|k| k.to_string()).collect();
        self.write(&stored);
    }
}

/// Who may drive this engine.
///
/// Two pieces of state: the durable allowlist of paired device keys, and at
/// most one live pairing token. One token rather than a set, because pairing is
/// a thing the user is doing *right now* at the desktop — a second code minted
/// while the first is live means the first was abandoned.
pub struct Auth {
    allowed: Mutex<HashSet<EndpointId>>,
    pending: Mutex<Option<PairingToken>>,
    /// Fires when a device loses its authority.
    ///
    /// Removing a key from the set only stops the *next* connection. Revoking is
    /// what you do about a phone someone else is holding, and that phone has an
    /// open session right now — so every serving task watches this and drops the
    /// peer it names.
    revoked: broadcast::Sender<EndpointId>,
    /// Absent in tests, present in the app. The allowlist is written through on
    /// every change rather than at shutdown, because the change is a human
    /// pairing a device and a crash must not quietly undo it.
    store: Option<Store>,
}

impl Default for Auth {
    fn default() -> Self {
        let (revoked, _) = broadcast::channel(16);
        Self {
            allowed: Mutex::default(),
            pending: Mutex::default(),
            revoked,
            store: None,
        }
    }
}

impl Auth {
    /// Restore the allowlist from `store`, and write every later change back.
    pub fn restored(store: Store) -> Self {
        Self {
            allowed: Mutex::new(store.paired().into_iter().collect()),
            store: Some(store),
            ..Self::default()
        }
    }

    /// An allowlist held only in memory. Tests, and nothing else.
    #[cfg(test)]
    fn with_allowed(keys: impl IntoIterator<Item = EndpointId>) -> Self {
        Self {
            allowed: Mutex::new(keys.into_iter().collect()),
            ..Self::default()
        }
    }

    /// Watch for devices losing their authority. One subscription per session.
    pub fn watch_revocations(&self) -> broadcast::Receiver<EndpointId> {
        self.revoked.subscribe()
    }

    fn persist(&self, keys: &HashSet<EndpointId>) {
        if let Some(store) = &self.store {
            store.set_paired(keys);
        }
    }

    /// Mint a pairing token, replacing any that was outstanding.
    ///
    /// Returned as hex for the QR code. 32 bytes from the OS CSPRNG: this is
    /// the one secret in the system that travels out of band, and it has to be
    /// unguessable within its window.
    pub fn mint(&self) -> String {
        let mut secret = [0u8; 32];
        getrandom::fill(&mut secret).expect("the OS must be able to provide randomness");
        let hex = to_hex(&secret);
        *self.pending.lock().unwrap() = Some(PairingToken {
            secret,
            expires: Instant::now() + PAIRING_WINDOW,
        });
        hex
    }

    /// Forget any outstanding token. Called when the user closes the pairing
    /// sheet, so a code that is no longer on screen is no longer live.
    pub fn cancel_pairing(&self) {
        *self.pending.lock().unwrap() = None;
    }

    /// Decide whether `peer` may proceed, consuming the pairing token if that
    /// is what admitted them.
    ///
    /// An already-paired peer is admitted without looking at `hello.pair` at
    /// all — a returning phone does not present a token and must not need one.
    pub fn authorize(&self, peer: EndpointId, hello: &Hello) -> Result<(), Denied> {
        if self.allowed.lock().unwrap().contains(&peer) {
            return Ok(());
        }
        let offered = hello.pair.as_deref().ok_or(Denied::NotPaired)?;
        let offered = from_hex(offered).ok_or(Denied::BadToken)?;

        let mut pending = self.pending.lock().unwrap();
        let token = pending.as_ref().ok_or(Denied::BadToken)?;
        if Instant::now() > token.expires {
            *pending = None;
            return Err(Denied::BadToken);
        }
        // Constant-time. The window is short and single-use, so a timing oracle
        // here is not a realistic attack — but a byte-at-a-time comparison of a
        // secret is the kind of thing that is free to get right and awkward to
        // explain afterwards.
        if !constant_time_eq(&offered, &token.secret) {
            return Err(Denied::BadToken);
        }
        // Spent. A token pairs exactly one device.
        *pending = None;
        let mut allowed = self.allowed.lock().unwrap();
        allowed.insert(peer);
        self.persist(&allowed);
        Ok(())
    }

    /// Every paired device, for the desktop's settings list.
    pub fn paired(&self) -> Vec<EndpointId> {
        self.allowed.lock().unwrap().iter().copied().collect()
    }

    /// Withdraw a device's authority. Returns whether it was paired.
    ///
    /// This is the answer to a lost phone, so it takes effect immediately and
    /// in both directions: the key is removed, and any session that key is
    /// holding open right now is dropped.
    pub fn revoke(&self, peer: &EndpointId) -> bool {
        let mut allowed = self.allowed.lock().unwrap();
        let removed = allowed.remove(peer);
        if removed {
            self.persist(&allowed);
            // Cut the session it is using right now. Errors only when nothing
            // is serving, which is exactly when there is nothing to cut.
            let _ = self.revoked.send(*peer);
        }
        removed
    }
}

/// Serve one accepted connection: authorise it, then relay until it closes.
///
/// `events` is a subscription to every protocol line the engine emits;
/// `submit` takes a line from the peer and hands it to the engine's stdin. They
/// are passed in rather than reached for so this loop can be tested against a
/// channel and a closure, with no engine and no Tauri app.
pub async fn serve_connection<F>(
    conn: Connection,
    auth: &Auth,
    mut events: broadcast::Receiver<String>,
    submit: F,
) -> Result<EndpointId, Denied>
where
    F: Fn(&str) + Send + 'static,
{
    // Infallible on an established connection: the key is what the TLS
    // handshake authenticated, so by the time we hold a Connection it is known.
    let peer = conn.remote_id();
    let (mut send, recv) = conn.accept_bi().await.map_err(|_| Denied::BadHandshake)?;
    let mut lines = BufReader::new(recv);

    let hello =
        match tokio::time::timeout(HANDSHAKE_TIMEOUT, read_capped(&mut lines, MAX_HANDSHAKE)).await
        {
            Ok(Ok(Some(line))) => {
                serde_json::from_str::<Hello>(&line).map_err(|_| Denied::BadHandshake)?
            }
            _ => return Err(Denied::BadHandshake),
        };

    if let Err(denied) = auth.authorize(peer, &hello) {
        // Told, not just dropped: "not paired" and "wrong code" are different
        // problems for the person holding the phone, and a silent close makes
        // them the same problem.
        let _ = send
            .write_all(format!(r#"{{"event":"error","text":"{}"}}"#, denied.reason()).as_bytes())
            .await;
        let _ = send.write_all(b"\n").await;
        let _ = send.finish();
        return Err(denied);
    }

    // Events down. A lagging peer is disconnected rather than allowed to stall
    // the broadcast for everyone else — a phone that has gone through a tunnel
    // reconnects, and the alternative is the desktop's own UI stuttering
    // because a subscriber on a train is behind.
    let down = tokio::spawn(async move {
        loop {
            match events.recv().await {
                Ok(line) => {
                    if send.write_all(line.as_bytes()).await.is_err()
                        || send.write_all(b"\n").await.is_err()
                    {
                        break;
                    }
                }
                Err(broadcast::error::RecvError::Lagged(_)) => break,
                Err(broadcast::error::RecvError::Closed) => break,
            }
        }
    });

    // Commands up, until the peer goes away or loses its authority.
    let mut revoked = auth.watch_revocations();
    loop {
        tokio::select! {
            line = read_capped(&mut lines, MAX_LINE) => {
                let Ok(Some(line)) = line else { break };
                if line.trim().is_empty() {
                    continue;
                }
                // Named, every time. A remote control that cannot say which
                // device asked for something is not one worth having, and this
                // log is what makes "someone used my paired phone" a
                // discoverable fact rather than a suspicion.
                eprintln!("[aether] remote command from {peer}: {line}");
                submit(&line);
            }
            gone = revoked.recv() => {
                match gone {
                    Ok(gone) if gone == peer => {
                        eprintln!("[aether] remote session cut: {peer} was revoked");
                        break;
                    }
                    // Another device revoked, or the channel lagged. Neither
                    // says anything about this session.
                    Ok(_) | Err(broadcast::error::RecvError::Lagged(_)) => continue,
                    Err(broadcast::error::RecvError::Closed) => break,
                }
            }
        }
    }
    down.abort();
    Ok(peer)
}

/// Accept connections until the endpoint closes.
///
/// One task per connection. A refused peer is logged with its key — a remote
/// control that cannot say who tried to use it is not one worth having.
pub async fn serve<F>(
    endpoint: Endpoint,
    auth: std::sync::Arc<Auth>,
    events: broadcast::Sender<String>,
    submit: F,
) where
    F: Fn(&str) + Send + Sync + Clone + 'static,
{
    while let Some(incoming) = endpoint.accept().await {
        let auth = auth.clone();
        let submit = submit.clone();
        // Subscribed per connection, and *here* rather than inside the task:
        // a subscription taken after the task is scheduled misses whatever the
        // engine said in between, and "whatever it said in between" includes
        // the confirm_request the phone connected in order to answer.
        let events = events.subscribe();
        tokio::spawn(async move {
            let Ok(conn) = incoming.await else { return };
            let peer = conn.remote_id();
            match serve_connection(conn, &auth, events, submit).await {
                Ok(peer) => eprintln!("[aether] remote session ended: {peer}"),
                Err(denied) => {
                    eprintln!("[aether] remote connection refused ({denied:?}) from {peer}")
                }
            }
        });
    }
}

// -- The client half ---------------------------------------------------------

/// A live link to a desktop, held by the phone.
///
/// The two directions are a task and a channel rather than a lock around the
/// stream: a QUIC `SendStream` cannot be written from two places at once, and
/// the alternative is a mutex that the reply pump would contend with on every
/// event.
pub struct Link {
    outbound: tokio::sync::mpsc::UnboundedSender<String>,
    conn: Connection,
}

impl Link {
    /// Hand one protocol line to the desktop.
    pub fn send(&self, line: &str) -> Result<(), String> {
        self.outbound
            .send(line.to_string())
            .map_err(|_| "the link to your desktop has closed".to_string())
    }

    /// The desktop this is linked to.
    pub fn host(&self) -> EndpointId {
        self.conn.remote_id()
    }

    pub fn close(&self) {
        self.conn.close(0u32.into(), b"bye");
    }
}

/// Dial a desktop and start pumping its protocol both ways.
///
/// `pair` carries the one-time token the first time this device connects, and
/// is `None` for ever afterwards — the desktop remembers the key.
///
/// `on_line` is called with every protocol line the desktop sends. It is handed
/// the raw line rather than a parsed event for the same reason the host side
/// forwards bytes: this layer does not know the vocabulary and must not have to
/// learn it when the vocabulary grows.
///
/// `host` is normally a bare [`EndpointId`] — the key from the QR code, which
/// discovery resolves to an address. It accepts a full `EndpointAddr` too,
/// which is what a test with no discovery has to pass.
pub async fn connect<F>(
    endpoint: &Endpoint,
    host: impl Into<iroh::EndpointAddr>,
    pair: Option<String>,
    on_line: F,
) -> Result<Link, String>
where
    F: Fn(String) + Send + 'static,
{
    let conn = endpoint
        .connect(host, ALPN)
        .await
        .map_err(|e| format!("could not reach that desktop: {e}"))?;
    let (mut send, recv) = conn
        .open_bi()
        .await
        .map_err(|e| format!("could not open the link: {e}"))?;

    let hello = serde_json::to_string(&Hello { v: 1, pair }).map_err(|e| e.to_string())?;
    send.write_all(format!("{hello}\n").as_bytes())
        .await
        .map_err(|e| format!("could not say hello: {e}"))?;

    let (outbound, mut queue) = tokio::sync::mpsc::unbounded_channel::<String>();
    tokio::spawn(async move {
        while let Some(line) = queue.recv().await {
            if send.write_all(line.as_bytes()).await.is_err()
                || send.write_all(b"\n").await.is_err()
            {
                break;
            }
        }
    });

    tokio::spawn(async move {
        let mut lines = BufReader::new(recv);
        while let Ok(Some(line)) = read_capped(&mut lines, MAX_LINE).await {
            if !line.trim().is_empty() {
                on_line(line);
            }
        }
    });

    Ok(Link { outbound, conn })
}

// -- Hex ---------------------------------------------------------------------
//
// A pairing token has to survive a QR code and a round trip through JSON, and
// hex is the encoding with no alphabet arguments. Written out rather than
// pulled in: it is twelve lines against a dependency.

fn to_hex(bytes: &[u8]) -> String {
    let mut out = String::with_capacity(bytes.len() * 2);
    for b in bytes {
        out.push(char::from_digit((b >> 4) as u32, 16).unwrap());
        out.push(char::from_digit((b & 0x0f) as u32, 16).unwrap());
    }
    out
}

fn from_hex(s: &str) -> Option<[u8; 32]> {
    if s.len() != 64 {
        return None;
    }
    let mut out = [0u8; 32];
    let raw = s.as_bytes();
    for (i, slot) in out.iter_mut().enumerate() {
        let hi = (raw[i * 2] as char).to_digit(16)?;
        let lo = (raw[i * 2 + 1] as char).to_digit(16)?;
        *slot = ((hi << 4) | lo) as u8;
    }
    Some(out)
}

/// Compare without leaking where the first difference is.
fn constant_time_eq(a: &[u8; 32], b: &[u8; 32]) -> bool {
    let mut diff = 0u8;
    for i in 0..32 {
        diff |= a[i] ^ b[i];
    }
    diff == 0
}

#[cfg(test)]
mod tests {
    use super::*;

    fn peer(seed: u8) -> EndpointId {
        iroh::SecretKey::from_bytes(&[seed; 32]).public()
    }

    #[test]
    fn an_unpaired_peer_with_no_token_is_refused() {
        let auth = Auth::default();
        let hello = Hello { v: 1, pair: None };
        assert_eq!(auth.authorize(peer(1), &hello), Err(Denied::NotPaired));
        assert!(auth.paired().is_empty());
    }

    #[test]
    fn a_valid_token_pairs_exactly_one_device() {
        let auth = Auth::default();
        let token = auth.mint();

        let first = Hello {
            v: 1,
            pair: Some(token.clone()),
        };
        assert_eq!(auth.authorize(peer(1), &first), Ok(()));
        assert_eq!(auth.paired(), vec![peer(1)]);

        // Spent. Replaying the same code must not enrol a second device — this
        // is what stops a code seen over a shoulder being reusable.
        let replay = Hello {
            v: 1,
            pair: Some(token),
        };
        assert_eq!(auth.authorize(peer(2), &replay), Err(Denied::BadToken));
        assert_eq!(auth.paired(), vec![peer(1)]);
    }

    #[test]
    fn a_paired_device_needs_no_token_afterwards() {
        let auth = Auth::with_allowed([peer(3)]);
        let hello = Hello { v: 1, pair: None };
        assert_eq!(auth.authorize(peer(3), &hello), Ok(()));
    }

    #[test]
    fn a_wrong_or_malformed_token_is_refused_and_does_not_spend_the_real_one() {
        let auth = Auth::default();
        let real = auth.mint();

        let wrong = Hello {
            v: 1,
            pair: Some(to_hex(&[0xab; 32])),
        };
        assert_eq!(auth.authorize(peer(1), &wrong), Err(Denied::BadToken));

        let garbage = Hello {
            v: 1,
            pair: Some("not-hex".into()),
        };
        assert_eq!(auth.authorize(peer(1), &garbage), Err(Denied::BadToken));

        // The genuine code still works: a failed guess must not lock the user
        // out of the pairing they were in the middle of.
        let good = Hello {
            v: 1,
            pair: Some(real),
        };
        assert_eq!(auth.authorize(peer(1), &good), Ok(()));
    }

    #[test]
    fn revoking_a_device_takes_its_authority_away() {
        let auth = Auth::with_allowed([peer(4)]);
        assert!(auth.revoke(&peer(4)));
        assert!(!auth.revoke(&peer(4)));
        let hello = Hello { v: 1, pair: None };
        assert_eq!(auth.authorize(peer(4), &hello), Err(Denied::NotPaired));
    }

    #[test]
    fn a_token_is_dead_once_its_window_closes() {
        let auth = Auth::default();
        let token = auth.mint();
        // Reach in and age it rather than sleeping two minutes.
        auth.pending.lock().unwrap().as_mut().unwrap().expires =
            Instant::now() - Duration::from_secs(1);

        let hello = Hello {
            v: 1,
            pair: Some(token),
        };
        assert_eq!(auth.authorize(peer(1), &hello), Err(Denied::BadToken));
        assert!(auth.paired().is_empty());
    }

    #[test]
    fn hex_round_trips_and_rejects_the_wrong_length() {
        let bytes = [0x00, 0x0f, 0xf0, 0xff]
            .iter()
            .cycle()
            .take(32)
            .copied()
            .collect::<Vec<_>>();
        let mut fixed = [0u8; 32];
        fixed.copy_from_slice(&bytes);
        assert_eq!(from_hex(&to_hex(&fixed)), Some(fixed));
        assert_eq!(from_hex("abcd"), None);
        assert_eq!(from_hex(&"a".repeat(63)), None);
    }

    fn scratch(name: &str) -> std::path::PathBuf {
        let dir = std::env::temp_dir().join(format!("aether-remote-{}-{name}", std::process::id()));
        std::fs::create_dir_all(&dir).unwrap();
        dir.join("remote.json")
    }

    /// The bug this guards: nothing used to persist, so a restart gave the
    /// desktop a brand-new identity and every paired phone was silently talking
    /// to a machine that no longer existed.
    #[test]
    fn identity_and_pairings_survive_a_restart() {
        let path = scratch("restart");
        let _ = std::fs::remove_file(&path);

        let first = Store::new(path.clone()).secret_key().public();
        let again = Store::new(path.clone()).secret_key().public();
        assert_eq!(first, again, "the desktop must keep its identity");

        // Pair a device, then reload from the same file.
        let auth = Auth::restored(Store::new(path.clone()));
        let token = auth.mint();
        let hello = Hello {
            v: 1,
            pair: Some(token),
        };
        assert_eq!(auth.authorize(peer(7), &hello), Ok(()));

        let reloaded = Auth::restored(Store::new(path.clone()));
        assert_eq!(reloaded.paired(), vec![peer(7)]);
        // And it still does not need a token second time round.
        assert_eq!(
            reloaded.authorize(peer(7), &Hello { v: 1, pair: None }),
            Ok(())
        );

        // Revoking writes through too, or a lost phone comes back on restart.
        assert!(reloaded.revoke(&peer(7)));
        assert!(Auth::restored(Store::new(path.clone())).paired().is_empty());

        let _ = std::fs::remove_dir_all(path.parent().unwrap());
    }

    #[cfg(unix)]
    #[test]
    fn the_stored_secret_key_is_not_world_readable() {
        use std::os::unix::fs::PermissionsExt;
        let path = scratch("perms");
        let _ = std::fs::remove_file(&path);
        Store::new(path.clone()).secret_key();

        let mode = std::fs::metadata(&path).unwrap().permissions().mode() & 0o777;
        assert_eq!(mode, 0o600, "this file is the machine's identity");
        let _ = std::fs::remove_dir_all(path.parent().unwrap());
    }

    async fn host_and_client() -> (Endpoint, Endpoint) {
        use iroh::endpoint::presets;
        let host = Endpoint::builder(presets::Minimal)
            .alpns(vec![ALPN.to_vec()])
            .bind()
            .await
            .unwrap();
        let client = Endpoint::builder(presets::Minimal).bind().await.unwrap();
        (host, client)
    }

    /// The end-to-end shape: two real endpoints, a pairing handshake, a command
    /// travelling up and an event travelling down — through the real client
    /// half, so both sides of the wire are exercised. No engine and no Tauri
    /// app: `submit` is a channel and `events` is a broadcast.
    #[tokio::test]
    async fn a_paired_client_round_trips_a_command_and_an_event() {
        let (host, client) = host_and_client().await;
        let auth = std::sync::Arc::new(Auth::default());
        let token = auth.mint();
        let (events_tx, events_rx) = broadcast::channel::<String>(8);
        let (cmd_tx, mut cmd_rx) = tokio::sync::mpsc::unbounded_channel::<String>();

        let host_addr = host.addr();
        {
            let auth = auth.clone();
            tokio::spawn(async move {
                let conn = host.accept().await.unwrap().await.unwrap();
                serve_connection(conn, &auth, events_rx, move |line| {
                    let _ = cmd_tx.send(line.to_string());
                })
                .await
            });
        }

        let (down_tx, mut down_rx) = tokio::sync::mpsc::unbounded_channel::<String>();
        let link = connect(&client, host_addr, Some(token), move |line| {
            let _ = down_tx.send(line);
        })
        .await
        .unwrap();

        // Up: a command from the phone reaches the engine's stdin.
        link.send(r#"{"cmd":"submit","task":"empty the trash"}"#)
            .unwrap();
        let got = tokio::time::timeout(Duration::from_secs(10), cmd_rx.recv())
            .await
            .expect("the command should arrive")
            .unwrap();
        assert!(got.contains("empty the trash"));

        // Down: an event from the engine reaches the phone.
        events_tx
            .send(r#"{"event":"response","text":"Done."}"#.to_string())
            .unwrap();
        let echoed = tokio::time::timeout(Duration::from_secs(10), down_rx.recv())
            .await
            .expect("the event should arrive")
            .unwrap();
        assert!(echoed.contains("Done."));

        assert_eq!(auth.paired().len(), 1, "the device is paired for next time");
        link.close();
    }

    /// The bug: the handshake used to read the whole line and *then* check its
    /// length, so an unauthenticated peer could stream bytes with no newline
    /// until this process died. The cap was decorative.
    #[tokio::test]
    async fn a_flood_before_authentication_is_refused_rather_than_buffered() {
        let (host, client) = host_and_client().await;
        let auth = std::sync::Arc::new(Auth::default());
        let (_events_tx, events_rx) = broadcast::channel::<String>(8);

        let host_addr = host.addr();
        let serving = {
            let auth = auth.clone();
            tokio::spawn(async move {
                let conn = host.accept().await.unwrap().await.unwrap();
                serve_connection(conn, &auth, events_rx, |_| {}).await
            })
        };

        let conn = client.connect(host_addr, ALPN).await.unwrap();
        let (mut send, _recv) = conn.open_bi().await.unwrap();
        // Well over MAX_HANDSHAKE, and deliberately never a newline.
        let flood = vec![b'x'; MAX_HANDSHAKE * 8];
        let _ = send.write_all(&flood).await;

        let outcome = tokio::time::timeout(Duration::from_secs(20), serving)
            .await
            .expect("the host must not sit buffering it")
            .unwrap();
        assert_eq!(outcome, Err(Denied::BadHandshake));
        assert!(auth.paired().is_empty());
    }

    /// The bug: revoking removed the key but left the session it was using wide
    /// open. Revoking is what you do about a phone someone else is holding, so
    /// "from the next connection onwards" is not an answer.
    #[tokio::test]
    async fn revoking_a_device_cuts_the_session_it_is_holding() {
        let (host, client) = host_and_client().await;
        let auth = std::sync::Arc::new(Auth::default());
        let token = auth.mint();
        let (_events_tx, events_rx) = broadcast::channel::<String>(8);

        let host_addr = host.addr();
        let serving = {
            let auth = auth.clone();
            tokio::spawn(async move {
                let conn = host.accept().await.unwrap().await.unwrap();
                serve_connection(conn, &auth, events_rx, |_| {}).await
            })
        };

        let link = connect(&client, host_addr, Some(token), |_| {})
            .await
            .unwrap();
        let phone = client.id();

        // Wait for the pairing to land, so the revoke below is not a no-op race.
        for _ in 0..200 {
            if !auth.paired().is_empty() {
                break;
            }
            tokio::time::sleep(Duration::from_millis(25)).await;
        }
        assert_eq!(auth.paired(), vec![phone]);

        assert!(auth.revoke(&phone));
        let outcome = tokio::time::timeout(Duration::from_secs(20), serving)
            .await
            .expect("the session must end when the device is revoked")
            .unwrap();
        assert_eq!(outcome, Ok(phone));
        link.close();
    }
}
