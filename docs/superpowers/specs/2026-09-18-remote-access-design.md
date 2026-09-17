# Remote access — design

**Status:** in progress, 2026-09-18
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

- the desktop shows a persistent indicator whenever a remote session is live
- every remote-submitted task is logged with the peer key that sent it
- the allowlist is inspectable and each entry individually revocable

### A stolen phone

Inherits the paired key. Revoke from the desktop. Device-level screen lock is
the user's layer, not ours.

### What is deliberately not defended

A compromised desktop. If the machine running the engine is owned, remote
access is not what lost it.

## Frontend seam

`src/backend.ts` becomes a `Transport` with implementations chosen at runtime:

| Transport | Where | Status |
|---|---|---|
| `ipc` | desktop — Tauri commands and events over the existing pipe | shipped |
| `remote` | mobile — iroh to a paired desktop | this design |
| `local` | mobile — Go compiled `-buildmode=c-archive`, in-process | door left open |

`CommandBar.tsx` does not change and must not learn which is in use: it already
cannot tell where an `AetherEvent` came from, and that is the property that
makes the third row cheap when it arrives.

## Build order

1. Transport seam plus the iroh link, proved by an integration test that pairs
   two endpoints in one process and round-trips a command and an event.
2. Pairing UI — QR on the desktop, camera on the phone — and the allowlist
   store.
3. The remote-session indicator and the audit log.
4. Later: the `local` transport and on-device inference. Out of scope here.
