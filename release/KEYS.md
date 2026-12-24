# Aboard Official Plugins Signing Keys

`release/plugins.json` is authenticated by a detached Ed25519 signature at [`release/plugins.json.sig`](plugins.json.sig) using public keys anchored in [`release/root-keys.json`](root-keys.json) and compiled into `aboard-host` (`internal/discovery/plugin_ledger.go`).

This decouples individual official plugin releases from Aboard Host releases: once a new `(id, version, platform)` archive is built reproducibly, recorded in `release/plugins.json`, and signed by an active root key with a strictly non-decreasing `sequence` number, existing Aboard Host installations can verify and install the new plugin release without waiting for a Host binary upgrade.

## Active Root Keys

| Key ID | Algorithm | Public Key (Base64, 32-byte raw Ed25519) | Status | Created At |
| --- | --- | --- | --- | --- |
| `aboard-plugins-root-2026-v1` | `ed25519` | `+SGSM0sc1JAHtYecHmqFkne4vcxhr274EQvqdbI87dE=` | `active` | `2026-12-24T18:11:53Z` |

## Signed Transcript Format

Every signature covers the canonical domain-separated transcript (LF line endings):

```text
ABOARD-PLUGINS-LEDGER/v1
keyId=<keyId>
sequence=<sequence>
signedAt=<RFC3339 UTC>
payloadSha256=<lowercase hex SHA-256 of raw release/plugins.json bytes>
```

Host verification enforces all of the following fail-closed invariants:
1. `keyId` must exist in the pinned trusted root key set with status `active`.
2. `payloadSha256` must equal the SHA-256 digest of the raw `release/plugins.json` bytes.
3. The Ed25519 signature must verify over the canonical transcript above.
4. `sequence` must be `>= 1` and strictly non-decreasing against the highest `sequence` already accepted by the Host process (anti-rollback protection).
5. Any `(id, version)` present in `release/plugins.json`'s optional `"yanked"` array is immediately blocked from discovery and installation, even if it was previously compiled into `plugin_pins.go`.

## Offline Verification

Verify the repository ledger locally with zero network access:

```bash
python -B tools/plugin_ctl.py verify-ledger
```

Or invoke the zero-dependency Go verifier directly:

```bash
cd tools/ledgersign
GOPROXY=off go run . verify -ledger ../../release/plugins.json -sig ../../release/plugins.json.sig -keys ../../release/root-keys.json
```

## Signing & Key Rotation Policy

- **Private key custody**: The Ed25519 private key JSON produced by `tools/ledgersign keygen` is never committed to Git. It is stored in GitHub Actions secret `ABOARD_RELEASE_SIGNING_KEY` and an offline maintainer backup.
- **Re-signing after ledger updates**: Always increment `sequence` (`--sequence <prev+1>`, or let `tools/plugin_ctl.py sign-ledger` auto-increment from the current `release/plugins.json.sig`).
- **Planned key rotation**:
  1. Generate a new keypair with `tools/ledgersign keygen -key-id aboard-plugins-root-<year>-v<n>` and add the new `active` public key to `release/root-keys.json` and `aboard-host/internal/discovery/plugin_ledger.go` at least one Host release ahead of cutover.
  2. Switch `ABOARD_RELEASE_SIGNING_KEY` to the new private key and re-sign `release/plugins.json` with incremented `sequence`.
  3. Mark the retired key as `retired` in `release/root-keys.json` and remove it from `aboard-host` after the transition window.
- **Emergency compromise response**:
  1. Immediately revoke the compromised `keyId` in `aboard-host` and ship a Host patch release.
  2. If a single published plugin version is compromised (without root key compromise), append `{id, version, reason, replacementVersion}` to `"yanked"` in `release/plugins.json` and re-sign with `sequence + 1` so existing Hosts block the version immediately without waiting for a Host upgrade.
