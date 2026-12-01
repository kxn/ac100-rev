# V4 CAPWAP listener matrix

Source of truth: `serv_msg_mngr_register` call sites in
`ghidra-export/decomp/*_init.c`, sorted ascending by the second argument.
`notes/registry.tsv` is the extracted registry. Go status is from the
registrations actually reached by `cmd/acd/main.go` and `admin/server.go`.

| msg | prio | original listener | Go status |
|---:|---:|---|---|
| 1 | 200 | `acpdt_capwap_callback_discovery_reqeust_listen` | `attach.go` acpdt discovery + fixture envelopes |
| 1 | 100 | `_mesh_pkt_discover_req_listen` | 0x76 sub0x11 ack in `mesh_control.go`; full mesh DB missing |
| 1 | 100 | `_multi_link_pkt_discover_or_join_req_listen` | `mesh_control.go` AC name 0x05 |
| 1 | 255 | `_apmngr_pkt_discover_req_listen` | envelope 255 only |
| 1 | 256 | `_apdb_pkt_discover_req_listen` | `RegisterApdbHandlers(e)` wired in `main.go`; 0x51 stored on `Session` and `APStatus.apdb_info`; apdb negotiation DB missing |
| 3 | 50 | `_sensor_pkt_join_req_listen` | missing |
| 3 | 100 | `apupd_capwap_callback_join_request_listen` | missing on msg3 |
| 3 | 115 | `rdmngr_capwap_callback_join_req_listen` | `wservice.go` |
| 3 | 120 | `_mesh_pkt_join_req_policy_listen` | 0x76 sub0x1b decoded to OnMeshPolicy; AP DB write missing |
| 3 | 120 | `_apmngr_pkt_join_req_listen` | `engine.go` placeholder only |
| 3 | 121 | `_mesh_pkt_join_req_listen` | 0x76 sub0x10 gated by Engine.MeshChildJoin; mesh DB missing |
| 3 | 100 | `_multi_link_pkt_discover_or_join_req_listen` | `mesh_control.go` AC name 0x05 |
| 3 | 200 | `acpdt_capwap_callback_join_reqeust_listen` | `attach.go` join |
| 3 | 256 | `_apdb_pkt_join_req_listen` | `RegisterApdbHandlers(e)` wired in `main.go`; 0x51 stored on `Session` and `APStatus.apdb_info`; apdb negotiation DB missing |
| 5 | 50 | `balance_capwap_callback_cfg_status_request_listen` | inline bit in `attach.go`, not a listener |
| 5 | 80 | `_apmngr_pkt_config_status_req_listen` | `attach.go` |
| 5 | 90 | `rdmngr_capwap_callback_cfg_status_request_listen` | `wservice.go` |
| 5 | 100 | `_mesh_pkt_config_status_req_listen` | `mesh_control.go` (priority fixed to 100) |
| 5 | 100 | `_uac_wserv_pkt_config_status_req_listener` | not wired; 0x1e is inline in `attach.go` |
| 5 | 200 | `acpdt_capwap_callback_configuration_status_reqeust_listen` | fixture envelope at 200 |
| 8 | 100 | `apupd_capwap_callback_config_update_response_listen` | `RegisterImageActions` via admin |
| 9 | 1 | `balance_capwap_callback_wtp_event_request_listen` | `wsta.go` at 1 (0x0b) |
| 9 | 65 | `_rrm_pkt_wtp_event_listener` | `observed.go` |
| 9 | 80 | `_audit_client_pkt_wtp_event_listener` | 0x6e parsed in `capwap/elem_sniff.go`, `OnSniffingStats`; audit DB missing |
| 9 | 80 | `_stats_pkt_wtp_event_listener` | `registerWirelessStatistics` |
| 9 | 90 | `_wsta_roam_pkt_wtp_event_listener` | `wsta.go` v6_roaming |
| 9 | 90 | `rdmngr_capwap_callback_wtp_event_request_listen` | `observed.go` |
| 9 | 120 | `_mesh_pkt_wtp_event_req_listen` | `mesh_control.go` |
| 9 | 120 | `_sensor_pkt_wtp_event_req_listen` | 4-byte 0x83 dispatched via `OnSensorReport`; sensor DB missing |
| 9 | 120 | `ac_sub_device_report_pkt_wtp_event_req_listen` | 0x80/0x83 telemetry; 0xa5 parsed via `OnPassthrough` |
| 9 | 120 | `_apmngr_pkt_wtp_event_req_listen` | `observed.go` ap_log |
| 9 | 120 | `_uac_lldp_pkt_echo_req_listen` | `observed.go` |
| 9 | 100 | `_uac_wsta_pkt_wtp_event_listener` | `wsta.go` |
| 9 | 100 | `_multi_link_pkt_wtp_evt_req_listen` | 0x40/0x41 parsed via `OnMultiLink`; state-machine reply missing |
| 13 | 120 | `_apmngr_pkt_echo_req_listen` | `attach.go` |
| 13 | 120 | `ac_sub_device_report_pkt_echo_req_listen` | 0x8d drift parsed; TDCP msg7/0x83 sync sent (capability 49) |
| 15 | 1 | `apupd_capwap_callback_image_request_listen` | `RegisterUpdHandlers` via admin |
| 16 | 1 | `apupd_capwap_callback_image_response_listen` | `RegisterImageActions` via admin |

## Priority corrections already made

- `6eb2923`: station 0x33/0x9c and msg9 observer priorities.
- `b9091d1`: mesh config-status 130 -> 100, matching
  `_mesh_pkt_config_status_req_listen` registration.

## Not yet claimed

The table is an audit aid, not a claim that every row is implemented. The
missing rows above are still open; some are mesh/sensor/audit-only paths
that require their databases before a safe 1:1 implementation.
