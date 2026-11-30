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
- PMK entries expire 60 s after association on a different AP, matching
  `wsta_roam_db_pmk_start_del_timer@0x4821f4`; same-AP association clears the
  expiry.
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

## Open V4 station-association detail

`cw_priv_sta_assoc_req_parse@0x5c17ec` decides whether the optional RSSI word
is present from the AP capability bit `0x40` in its per-station context, not
from the sign of the following word. `ParseLegacyAssociation` currently
infers presence from a negative word, which is equivalent for the observed
3007 traffic but not yet proven for an AP that sends a non-negative value.
The capability source in the AC station context still needs to be identified
before changing this parser.  The parser now also accepts radio 0 and WLAN 0,
matching the vendor's `< 0x20` / `< 0x11` checks.

## Station association 0x8a/0x8b subelements

`_uac_wsta_pkt_associcate_new@0x634d80` builds the 0x8b response.  On MLO
success it adds result subelement 0 with a two-byte VLAN value.  It then adds
result subelement 1 with the request subelement 0 object verbatim, and adds
result subelement 2 as an empty marker whenever request subelement 1 is
present.  The request subelement 1 payload itself is not echoed; an empty
MLO marker is valid.  This matches `cw_priv_sta_assoc_rslt_new_assemble`
(type 1 raw, type 2 empty) and the current `wsta` mapping.
