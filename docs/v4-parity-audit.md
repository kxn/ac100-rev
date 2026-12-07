# V4 CAPWAP parity audit (offline)

Scope: TL-AC100 V4 control plane as used by TL-XAP3007GC. V6 compatibility is
compiled out by default (`//go:build v6`) and is not registered by `acd`.

## Verified byte-exact against vendor fixtures

Fixtures live in `ghidra-export/data/`:

| Request | Response | Result |
| --- | --- | --- |
| `cw_dis_req_0074f340.bin` | `cw_dis_rsp_0074f254.bin` | exact |
| `cw_join_req_0074f150.bin` | `cw_join_rsp_0074efe8.bin` | exact |
| `cw_cfg_req_0074ef5c.bin` | `cw_cfg_rsp_0074eeb4.bin` | exact |
| `cw_cse_req_0074ee9c.bin` | `cw_cse_rsp_0074ee8c.bin` | exact |

`uacgo/cweng/v4_fixture_test.go` drives the real Engine and compares every byte.
Response headers are `Rid=0, Wbid=1, T=1`; the request Rid must not be copied.

## V4-specific behaviour

- Join/Config private envelopes use `vendor=0x12345678, field=type`.
  `VendorEnvelopeValue` documents this; `CWParseVendorPayload@0x7cf10` in the
  AP confirms field and private type are read separately.
- Config Status `0x1e` is generated from `cfg.Services` (enabled SSIDs only),
  one entry per radio, 32-byte SSID; it is always sent, with `B=0` when empty
  so APs clear stale SSIDs. Vendor `_uac_wserv_pkt_wlan_list_proc@0x5e78b0`
  confirms the wire header is `A=2, B=count` and each entry is exactly
  `radio(1) + SSID(32)`.
- AC identity `0x1b` uses the controller MAC from `--interface`; fixture
  fallback is only for tests.
- Open WLAN uses legacy private `0x09` (VLAN 1, D=10000); encrypted WLAN on a
  capable 3007 uses `0x63` (D=100). `0x63` is not a V6 leftover.
- Radio snapshot uses the V4 `0x416` byte (`0x08`), and a `0x406/0x416` pair is
  sent in one msg 7 together with the rate element; they are not split into
  separate requests.
- Cross-AP, and same-AP radio, station moves send msg 7 private `0x5a` to the
  old AP: `radio | 6 | MAC`, matching `_uac_wsta_implicit_del_cb@0x631d68`.
  The vendor callback uses `serv_packet_send(..., 0)`, so `Engine.Send` sends
  it once with no pending-command slot and no ACK wait.
- PMK deletion is armed by disassociation for 60 s and removed by the
  minute sweeper. `wsta_roam_sta_assoc_callback@0x47f130` compares the new
  slot's service ID with the cached service, regardless of AP. Same-service
  roaming cancels deletion; switching services keeps the old key scheduled
  for removal. The earlier AP-based description was incorrect; see the
  [callback and lifetime re-audit](ac-entry-callback-reaudit-20261207.md).
- Empty runtime config is filled with V4 mobility defaults (`ModeSource=v4`,
  `NetworkMode=1`); new RRM rules default to V4 with at most four channels
  per band.

## Remaining audit

- Message 8/10/11 response handling and firmware Image Data 15/16.
- Firmware Image Data 15/16 and sub-image flow for images larger than 16 MiB.
- Any private element still built outside `VendorEnvelopeValue`.

No deployment is performed from this audit; `ac100-go.service` stays inactive
until the operator runs the acceptance test.


## Message ownership in the V4 controller

`uac_wservice_pkt_init@0x5e8b50` registers only message 5 (Config Status,
priority 100). `uac_wstation_pkt_init@0x6363d0` registers only message 9
(WTP Event, priority 100). In particular the WLAN configuration and the
station event paths are not injected into Join or Config Status; the V4 join
fixture therefore contains no WLAN-configuration private element. The current
`uacgo` split (attach responses vs. admin config updates vs. observed events)
matches this ownership.


## Firmware image transport

For images over 16 MiB the controller uses the vendor large-image extension:
`0xaf` metadata (type 1, total size, sub-image count, total MD5), one `0xb0`
per 16 MiB sub-image, `0xb1` sub-image actions, and a final `0x18` image-data
record with `type=2` and an empty body.  The AP replies with `0xb1` action
results; the final action 3/255 returns flash permission.  Sub-image chunks
are sent as `0x18` records with `type=1`; the non-large path uses `type=2` on
the last chunk plus `0x1a` image information.

## Station-event dispatch

The V4 listener `_uac_wsta_pkt_wtp_event_listener@0x6360ec` treats public
`0x21` only as the result code, then dispatches `0x33` to
`_uac_wsta_pkt_rssi_report@0x635db0` and `0x34` to
`_uac_wsta_pkt_sta_info_list@0x635f9c`; private elements are tried in the
order `2`, `0x8a`, `3`, `0x4d`.  The 3007 builder
`CWAssembleMsgStationStateReport@0x689f0` emits `0x33` as
`u8 radio | BE32 count | count * (MAC6 + RSSI)`; `ParseStaRSSI` matches that.
The controller does not parse `0x21` as an RSSI report.

## V4 station-association detail

`cw_priv_sta_assoc_req_parse@0x5c17ec` decides whether the optional RSSI word
is present from the AP capability mask bit `0x40` (bit 6), not from the sign
of the following word.  `ParseLegacyAssociation` now accepts that bit and the
WTP-event path supplies it from the first WTP general capability word; the
3007 capability word has bit 6 set.  Without capability data the parser keeps
the historical negative-word inference for compatibility.  The parser also
accepts radio 0 and WLAN 0, matching the vendor's `< 0x20` / `< 0x11` checks.

## Station association 0x8a/0x8b subelements

`_uac_wsta_pkt_associcate_new@0x634d80` builds the 0x8b response.  On MLO
success it adds result subelement 0 with a two-byte VLAN value.  It then adds
result subelement 1 with the request subelement 0 object verbatim, and adds
result subelement 2 as an empty marker whenever request subelement 1 is
present.  The request subelement 1 payload itself is not echoed; an empty
MLO marker is valid.  This matches `cw_priv_sta_assoc_rslt_new_assemble`
(type 1 raw, type 2 empty) and the current `wsta` mapping.

## AP image-response confirmations (msg 8 / 15 / 16)

The three apupd listeners now follow the original dispatch instead of treating
every packet as a `0xb1` action:

- msg 8 (`0x643d3c`): parse private `0xaf` first and compare it with the
  pending large-image transfer (type 0, total size, sub-image count, MD5);
  a mismatch aborts without a reset.  A `0xb1` in the same packet is still
  processed afterwards, matching the original fall-through.
- msg 16 (`0x643ab0`): strict order `0xb0` → `0xb1` → `0x1c` + public `0x21`.
  `0xb0` validates subtype, sub-image size and per-piece MD5.  A non-zero
  `0x1c` or `0x21` marks the job failed and sends Reset Request (msg 17,
  identifier + private `0x23` mask 1).  A packet with only `0x1c`/`0x21` and
  no `0xb0`/`0xb1` also reaches this branch.
- msg 15 (`0x643550`): a `0xb1` action takes precedence and returns without a
  public `0x21`; without `0xb1`, the existing `0x19`/`0x1b` handshake runs.
  The sub-image action confirmation is therefore `0xb1` only, as in
  `apupd_db_update_wtp_sub_image_action_request_confirm@0x65ebb8`.
- The final `0xb1` type 3 may use any subtype (the original does not check
  it); only type 1 is tied to the expected sub-image index.  Final flash
  permission waits up to 420 s, sub-image confirmation 30 s.

`RegisterImageActions` now takes `ImageHooks`; `admin` supplies
`confirmLargeInfo`, `confirmSubInfo` and `confirmImageResult`.  Tests cover
the msg 8/16 dispatch order, the missing-result behavior of `0xb1` and the
failure reset.

## 0x32 support-capacity bitmap

`apmngr_support_capacity_get@0x52a7ec` copies the global `cap_supp` array
(up to four words).  `apmngr_support_capacity_init@0x52a9a4` starts it with
`0x20001900`, `0xc000c04`, `0xaa6e2` (plus per-module
`apmngr_support_capacity_register(bit)` calls).  It is therefore a
config/module-dependent bitmap, not a fixed AC100 constant.  The live Join
response carries `0x32` = `ef67ffdfaf3a1e67980ebfee000000dc`, but copying
that value into uacgo would claim features this controller does not
implement.  The bitmap must be rebuilt from uacgo's actual capability
registry before 0x32 is emitted.

## Live vendor oracle

`.local/ac100/vendor-oracle/before-coldstart.pcap` frames 20/21 are a live
7AP Join Request/Response from the original AC.  The response carries a
public `0x32` (16 bytes), public `0x05` AC Name with priority (`00 54 4c 2d 41 43 31 30 30 00`), and private `0x90` inside
a `0x25` envelope; it has no public `0x90` and no `0x1b`.  The decompiled
`_apmngr_pkt_join_req_listen@0x555d80` adds `0x90` unconditionally, so that
branch is not copied blindly.  Do not confuse `0x05` with `0x0a`; the live
response uses `0x0a` for the six-byte control IPv4 address.  The 3007 fixture still carries `0x1b`, so
the current code keeps that fixture-compatible fallback when a request has
no `0x32`.

## Sensor report 0x83

`_sensor_pkt_wtp_event_req_listen@0x4ea218` reads private 0x83 as a
single four-byte sensor value, not the TDCP JSON envelope.  `rpc.go` now
dispatches a four-byte 0x83 through `Engine.OnSensorReport` and leaves the
longer TDCP JSON form unchanged.  The sensor database/join admission path
is still missing.

## Private 0xc0 config extension

`cw_priv_config_extension_parse@0x5bf8c4` reads `u8 version, BE32 length`
followed by exactly `length` raw bytes; `cw_priv_config_extension_length@`
returns `length+5`.  `capwap.ParsePrivConfigExtension` now enforces that
framing.  No AC/AP handler consumes it yet.

## Private 0x7f radio role table

`cw_priv_radio_role_table_parse@0x5b969c` reads one role byte; when it is
non-zero the remaining bytes are stored as an opaque table, otherwise the
element must be exactly one byte.  `capwap.ParsePrivRadioRoleTable` mirrors
that rule; no handler consumes it yet.

## Multi-link result 0x40

`_multi_link_pkt_wtp_evt_req_listen@0x664354` answers a switch-link or
checksum event with a `0x25` envelope, field 0x40, four-byte status.  The
status comes from the multi-link state machine.  `Engine.MultiLinkResult`
now supplies it; returning false keeps the old no-reply behavior.  The
state machine itself is still absent, so the default is no reply.

## Mesh policy 0x76/0x1b

`_mesh_pkt_join_req_policy_listen@0x4c0a78` reads private 0x76 subtype
0x1b (two BE32 words: policy mask and policy) and writes them to the AP
DB; it adds no response element.  `mesh_control.go` now dispatches the
pair through `Engine.OnMeshPolicy`; the AP DB write is not reproduced.

## Join 0x32 AC capability bitmap

`_apmngr_pkt_join_req_listen@0x555d80` adds public 0x32 after the AP
run-info update; the live AC100 V4 response carries
`ef67ffdf af3a1e67 980ebfee 000000dc`.  The 3007 fixture request has no
0x32, so the fixture response stays byte-identical; when the AP does send
0x32, uacgo now returns the live bitmap.  The bitmap is a static vendor
snapshot, not a per-module capability registry; the extra live bits with
no `apmngr_support_capacity_register` call are still unexplained.

## Mesh child join 0x76/0x10

`_mesh_pkt_join_req_listen@0x4c1838` reads private 0x76 subtype 0x10 as
`u8 flag + child MAC`.  A refused child gets result code 1 via
`_mesh_pkt_result_code_set_err@0x4c10bc` (only when no 0x21 is already
present); malformed or flag!=1 records are ignored.  uacgo exposes
`Engine.MeshChildJoin(parent, child)`; nil leaves the request unanswered,
false returns result 1, true leaves the success path to the mesh DB that is
still unimplemented.

## Mesh discovery 0x76/0x11

`_mesh_pkt_discover_req_listen@0x4c0914` checks private 0x76 subelement
0x11 and answers a `0x25` envelope with field 0x76, private subelement
0x11, two zero bytes.  `mesh_control.go` now does that on discovery; the
mesh join child-join branch and mesh database remain open.

## 0xa5 two-way passthrough

`cw_priv_two_way_passthrough_general_info_request_parse@0x5ca370` reads
four bytes, a BE32 value, a BE32 payload length, then that many raw bytes.
`capwap/elem_passthrough.go` enforces the length; msg9 priority 120 exposes
`OnPassthrough`.  The actual passthrough socket/route is not mirrored.

## 0x8d AP time drift

`cw_priv_time_sync_parse@0x5c9840` reads two BE32 values: AP Unix time and
the allowed threshold.  The msg13 listener compares them with the AC clock
and, past the threshold, calls `ac_passthrough_time_stamp_sync_to_ap`.
`capwap/elem_timesync.go` parses the element, msg13 priority 120 exposes
`OnAPTimeDrift`, and on a positive drift it queues CAPWAP msg 7 carrying the
vendor 0x83 TDCP JSON (capability 49, one-way flag 0).  The outgoing TDCP
msg 7 now uses the vendor request timer: 3s initial interval, doubling to 60s,
`Session.RetransMax` retries, AP capability word0 bit `0x800`, and a matching
CAPWAP response stops it.  The generic command queue now shares
`Session.RetransInterval`/`Session.RetransMax` (3s initial, doubling to 60s,
at most `RetransMax+1` transmissions) instead of its former 1s/3-attempt loop;
it blocks its worker while waiting, unlike the non-blocking TDCP timer.  On
exhaustion both paths raise `EventTimeout`/`TimerRetransmit`, which tears the
session down like `cw_ac_retransmit_timeout_handler`.  The transaction id is
allocated globally.

## 0x40/0x41 multi-link requests

`cw_priv_ap_switch_link_parse@0x5a89e0` is one BE32 (0 standby, 1 master);
`cw_priv_ap_config_checksum_parse@0x5a4870` is 16 opaque bytes.
`capwap/elem_multilink.go` parses both, and msg9 priority 100 exposes them
through `OnMultiLink`.  The vendor replies with a 0x40 result code (2/3/4)
only after consulting the multi-link state machine and config-checksum
array; uacgo does not mirror that state machine, so it accepts the request
but does not fabricate a status code.

## 0x6e sniffing statistics

`cw_priv_sniffing_statistics_parse@0x5c0874` reads a BE32 count (must be
under 501, `0x1f5`), then 14-byte wire rows: `u8 kind, u8 channel, BSSID[6],
u8 rssi, BE32 timestamp, u8 flag` (`0x14` is only the in-memory stride).  `capwap/elem_sniff.go`
implements that layout; `observed.go` registers it at msg9 priority 80 and
exposes `OnSniffingStats`.  The audit database/server itself is not mirrored.

## Remaining V4 listener gaps (not yet claimed complete)

The full original registry has 32 listener registrations.  Current gaps still
being worked through:

- msg 1/3: mesh, multi-link, sensor, apupd, mesh-policy listeners are absent;
  msg 3 missing AP-update/mesh branches.
- msg 5: balance bit is applied inside the 80 handler rather than a separate
  5/50 listener; acpdt 5/200 ownership is still not separated; mesh is
  registered at 130, not the original 100.
- msg 9: audit `0x6e`, passthrough `0xa5`, multi-link `0x40/0x41` and the
  remaining mesh subtypes.  LLDP `0x68` and AP log `0x5f` are parsed and
  delivered to `OnLLDP`/`OnAPLog`; Admin does not persist either view yet.
- msg 13: LED status `0x38` is parsed into `APEntry.LEDStatus` and delivered
  to `OnLEDStatus`; the passthrough time-sync `0x8d` side effect (TDCP, not a
  CAPWAP response) is still not implemented.
- private elements without Go parsers: `0x03`, `0x06`, `0x07`, `0x0e`,
  `0x23`, `0x25`, `0x39`, `0x40`, `0x43`, `0x44`, `0x52`, `0x59`,
  `0x60`, `0x66`, `0x6e`, `0x70`–`0x74`, `0x7f`, `0x80`,
  `0x83`, `0x86`, `0x8c`, `0x8d`, `0x8e`, `0x90`, `0x94`, `0x96`–`0x98`,
  `0x9a`–`0x9c`, `0xa2`, `0xa5`, `0xa7`, `0xb5`, `0xc0`.
- `0x8b` MLO success now adds result type 0 from the committed service
  binding (Admin `resolveServiceVLAN`); untagged/zero VLAN is valid.
- Config Status `0x26` now toggles bit 0 from `V4BalanceEnabled`, matching
  `balance_capwap_callback_cfg_status_request_listen@0x458cb4`; the Admin
  default keeps the vendor's bit-0-set behavior when no rules exist.
- Join `0x1b` (AC info) is gated on capability word 2 mask `0x400` in
  `_apmngr_pkt_join_req_listen@0x555d80`; a request without `0x32` keeps the
  fixture's legacy unconditional form.
- Config Status `0x3d` (64-byte AP name) is now sent when `APDisplayName` is
  set; the fixture path leaves it out because the fixture has no AP entry.

- V4 private 0x0e frame statistics: `cw_priv_frame_stat_parse@0x5b1c68`, fixed 124 bytes (`radio + 3 reserved + 30 BE32`); `capwap.ParsePrivFrameStat` added, no event entry point wired yet.

## AP retransmission parameters (private 0x86)

`ac_msg_handle@0x59270c` copies the AP's private `0x86` (msg 3) into the session:

- byte 0 -> `+0xf7` maximum retransmissions
- `BE16` bytes 2..3 -> `+0xf0` retransmission interval (seconds)
- byte 4 -> `+0xf2` retransmission mode

`uacgo` now parses the same five bytes in `capwap.ParsePrivRetransmit` and applies
them to `Session.RetransMax`, `Session.RetransInterval` (milliseconds), and
`Session.RetransMode` while handling msg 3.  The outgoing TDCP msg 7 now uses
`cw_ac_retransmit_timer_start@0x59253c` semantics.  The generic command queue
now also honors `Session.RetransMax`/`Session.RetransInterval` with the same
3s doubling and 60s cap; retransmit exhaustion drives the FSM timeout event
and tears the session down.
