# V4 CAPWAP gap matrix (offline audit)

Last updated: 2026-12-01, HEAD `edaf583` + Wservice radio params.

This file records the **known** remaining gaps after the V4 listener/state audit. It is not a claim of completeness. The reference remains the AC100 V4 `uac` binary; 3007 traces are cross-checks only.

## Message listeners

- msg1/3/5:
  - `0x90` role/control conditions and persistence are partial.
  - msg1 `0x76/0x10`, msg5 `0x76/0x1b/0x0f/0x0a` go through mesh handlers, but the mesh DB state machine is incomplete.
  - msg3 `0x32` / `0x8f` / `0x1b` conditions are only partly modelled (`0x32` is a live snapshot, not a registry).
  - msg3 `0x21` result-code pre-add: original adds before the chain; Go still adds inside `wsta`, so a msg3 with no station listener can lack `0x21`.
  - msg3 sensor `0x8c`, apupd `0x27`, mesh-policy branches are not complete.
  - msg5 acpdt 5/200 (`0x10/0x28/0x02`) is still merged into the apmngr handler.
- msg9:
  - `0x6e` audit is parsed and dispatched.
  - `0xa5` passthrough is parsed and dispatched; no response semantics beyond the original request.
  - `0x40/0x41` multi-link replies cover the common 2/3/4 path and `0x85`; replies are gated on AP-entry `0x250` bit 4 / `0x254` bit 19; the pending change is stored per AP in the Engine and survives reconnect.
  - mesh `0x76` subtypes 1/4/6/7/0x15/0x16 depend on mesh DB rows; `0x15` is stored on the session, not the vendor mesh table.
- msg13:
  - `0x38` LED status is stored and exposed as `ap_status.led_status`.
  - `0x8d` AP time drift is decoded and triggers a msg7 vendor-0x83 TDCP time sync; vendor retransmit/global-id semantics remain.

## Private elements

- Parsers/tests exist for 0x03, 0x06, 0x07, 0x0e, 0x1c, 0x23, 0x38/0x39, 0x40, 0x41, 0x51, 0x55, 0x5f, 0x68, 0x6e, 0x7f, 0x83, 0x8b, 0x8d, 0xa5, 0xb1, 0xc0.
- 0x0e frame statistics and 0x06/0x07 radio state have no known V4 event entry yet.
- Remaining private elements from the `0x00..0xc0` table are not all wired; do not infer a gap from a missing `case` alone, search `ParsePriv*` first.
- 0x8f sub-capability table is parsed from AP Join but not synthesized into an AC capability registry.

## Config / production wiring

- `RegisterWserviceHandlers` is registered from `admin/server.go` via `adminWservice`. It emits `0x1e` on msg 5 plus `0x09` (open) / `0x63` (PSK) service parameters from persisted services, filtered by the service's `aps`/`groups` selectors and per-AP/radio `bindings` (VLAN from the binding). Radio `0x08/0x0a` are built from the handler-provided AP snapshot (falling back to `defaultAPRadio`) and the default rate policy; enterprise/WEP payloads are still skipped until verified.
- AP log, LLDP and sensor callbacks are surfaced to admin events; they are not persisted to AP state/DB.
- APDB `0x51` blobs are stored on the session (>=16 bytes); apdb negotiation DB is absent.

## Verification

- `go test ./...` passes.
- `go test -race ./...` passes.
- `ac100-go.service` is inactive; nothing has been deployed.
