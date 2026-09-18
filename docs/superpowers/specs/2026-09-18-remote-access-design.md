# Remote access — design

**Status:** host, client and pairing UI built, 2026-09-18
**Scope:** letting the mobile app drive the desktop engine from anywhere, with
no VPN and no account.

## The problem

Aether's engine automates the machine it runs on. A phone has no desktop to
drive, so mobile Aether is a *remote control* for a desktop Aether rather than
a second copy of it. It has to reach that desktop over the open internet —
cellular, a hotel network, behind two NATs — without the user configuring
anything.

A second, later requirement shapes this too: mobile should eventually be able
to run its own engine on-device. So the frontend's transport is a seam with
more than one implementation behind it, not a hardcoded call.

## What this is not

`backend/cmd/proxy` is not the answer and was never meant to be. It binds
`127.0.0.1` with no authentication and says so in a `ponytail:` comment on
[main.go:362](../../../backend/cmd/proxy/main.go). It is a Bruno harness. It
stays one.

## Architecture

```
phone                          desktop
┌──────────────┐               ┌──────────────────────────────┐
│ SolidJS UI   │               │ SolidJS UI                   │
│      ↓       │               │      ↓ Tauri IPC             │
│ remote       │  iroh / QUIC  │ remote host ← broadcast ←┐   │
│ transport    │◄─────────────►│                          │   │
└──────────────┘  E2E encrypted│ backend.rs ──────────────┘   │
                               │      ↓ stdio                 │
                               │ Go engine                    │
                               └──────────────────────────────┘
```

The relay lives in the **Tauri shell**, not in the Go engine. Three reasons:

1. `backend/protocol`'s package comment argues at length for stdio over a port.
   That argument is about the *local* frontend and is still correct. Adding a
   listener to the engine would undo it for every user, including the ones who
   never turn remote access on.
2. `src-tauri/src/backend.rs` already owns the event stream and the stdin
   writer. The relay is a second subscriber to a stream that exists.
3. Pairing needs UI, and the UI is in the app the user already launched.

One Rust implementation covers macOS, Windows and Linux — the same argument
that put the window in `window.ts`.

### Why iroh

`iroh = "1"` — QUIC connections dialled by public key, with hole punching and a
relay fallback for the ~10-20% of paths where hole punching fails. Verified to
compile for `aarch64-apple-darwin`, `aarch64-apple-ios` and
`aarch64-linux-android`; Windows builds natively in CI (it fails only as a
*cross*-compile from macOS, where `ring` cannot find the Windows SDK headers).

The property that matters: a peer's identity **is** its public key, and
`Connection::remote_id()` returns it only after the TLS handshake has proved
possession of the private half. Authorisation can therefore be an allowlist of
keys rather than a bearer token that can leak.

### Framing

One bidirectional QUIC stream, newline-delimited JSON, commands up and events
down. That is byte-for-byte the stdio protocol, so the relay forwards lines
without parsing them and a command added to `protocol.go` works here the day it
lands — the same property `cmd/proxy` has and for the same reason.

## Pairing

1. The user turns remote access on. Off by default, always.
2. The desktop loads or generates its iroh secret key and derives its
   `EndpointId`. It mints a **pairing token**: 32 random bytes, valid for two
   minutes, single use.
3. The desktop shows a QR of `{endpoint_id, token}`.
4. The phone scans it and dials `endpoint_id` with ALPN `aether/remote/1`.
5. The host accepts, then authorises:
   - `remote_id` already in the allowlist → authorised.
   - otherwise the first frame must be the unexpired token. Correct → the
     phone's `remote_id` is added to the allowlist and persisted. Wrong,
     expired or absent → the connection is closed and the attempt logged.
6. From then on the phone's key alone authorises it. The token is spent.

Revocation is removing a key from the allowlist.

## Threat model

I flagged that "reachable from anywhere" deserved this before building it. It
is written here rather than used as a gate.

### What an attacker gets by reaching the endpoint

Nothing without a key. An `EndpointId` is a public key and is not a secret —
knowing it lets you *dial*, not connect. The QUIC handshake proves possession
of the private half, and an unallowlisted peer is closed before a single
protocol line is read.

### The relay

n0's relays (or a self-hosted one) forward packets they cannot read: QUIC is
end-to-end encrypted between endpoint keys. A malicious relay can drop traffic
and observe that two keys are talking and roughly how much — it cannot read
commands, inject them, or impersonate either side.

### A stolen pairing token

Two-minute window, single use, and it only ever *adds one key*. An attacker who
obtains a live token during the window pairs a device the user can see and
revoke. This is the weakest link in the design and it is deliberately the
shortest-lived one.

### A paired device

Has full authority — it can submit any task the desktop UI can. This is
inherent: it is a remote control. The confirmation handshake still gates every
outward action, but a paired phone answers those confirmations too.

Mitigations, because "inherent" is not the same as "invisible":

- every remote-submitted task is logged with the peer key that sent it — built
- the allowlist is inspectable in the Devices tab and each entry individually
  revocable, and revoking cuts the session that key is holding open right then
  rather than only the next one — built
- a persistent on-screen indicator while a remote session is live — **not built
  yet**. Until it is, a live session is visible in the log and in the Devices
  tab, but not at a glance.

### A stolen phone

Inherits the paired key. Revoke from the desktop. Device-level screen lock is
the user's layer, not ours.

### What is deliberately not defended

A compromised desktop. If the machine running the engine is owned, remote
access is not what lost it.

## Frontend seam

The seam ended up in Rust, not TypeScript — see *Where the routing lives*
below. `src/backend.ts` was already the right shape: `connect(onEvent)` and
`send(command)`, with `CommandBar.tsx` unable to tell where an `AetherEvent`
came from. A `Transport` interface in front of that would have been scaffolding
with one implementation.

| Engine | Where | Status |
|---|---|---|
| local child process | desktop | shipped |
| paired desktop over iroh | mobile, or any device driving another | shipped |
| Go `-buildmode=c-archive`, in-process | mobile, later | door left open |

All three answer the same two calls. Nothing in the interface changes to add
the third.

## Build order

1. ~~The iroh link, proved by an integration test that pairs two endpoints in
   one process and round-trips a command and an event.~~ Done.
2. ~~Pairing UI and the allowlist store.~~ Done — QR and payload on the
   desktop, paste-to-pair on the phone. Camera scanning is still to come; the
   payload is shown as text precisely so a camera is not on the critical path.
   Reconnection after a dropped link is done — see *Staying connected*.
3. ~~The audit log.~~ Done — every remote command is logged with its peer key.
   A persistent on-screen indicator of a live remote session is still to come.
4. Later: the `local` transport and on-device inference. Out of scope here.

## Where the routing lives

`send` in `lib.rs`, and nowhere else. The shell is what knows there are two
possible answers to "who runs this command" — the child process it spawned, or
the desktop it is paired to. `backend.ts` asks the same question either way and
is never told which one answered.

That is the property that makes a third engine — Go linked in-process on
mobile — a change to one function rather than a change to the interface.
