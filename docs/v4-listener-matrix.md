# V4 CAPWAP listener matrix（2026-12-07）

Source of truth: `serv_msg_mngr_register` call sites in
`ghidra-export/decomp/*_init.c`. Execution sorts the second argument as unsigned
16-bit **descending**, with ties preserving original initialization order.
Earlier ascending-order claims were incorrect: the original registration,
linked-list insertion and dispatch chain is executed by
`tools/audit_callback_dispatch.py`. The table below lists registration values,
not execution order. Go restores original subsystem order for built-in ties.
`notes/registry.tsv` is the extracted registry. Go status is from the
registrations actually reached by `cmd/acd/main.go` and `admin/server.go`.

| msg | prio | original listener | Go status |
|---:|---:|---|---|
| 1 | 200 | `acpdt_capwap_callback_discovery_reqeust_listen` | `attach.go` production ACPDT fields |
| 1 | 100 | `_mesh_pkt_discover_req_listen` | `mesh_control.go` discovery; forwarded response uses CAP transport |
| 1 | 100 | `_multi_link_pkt_discover_or_join_req_listen` | `mesh_control.go` AC name 0x05 |
| 1 | 255 | `_apmngr_pkt_discover_req_listen` | `attach.go` role control + authorized-role inventory callback |
| 1 | 256 | `_apdb_pkt_discover_req_listen` | `RegisterApdbHandlers` + persistent `apdb_learning.go` hardware/firmware/RRST cache |
| 3 | 50 | `_sensor_pkt_join_req_listen` | excluded WIPS sensor product scope |
| 3 | 100 | `apupd_capwap_callback_join_request_listen` | `RegisterImageActions` Join software-version confirmation |
| 3 | 115 | `rdmngr_capwap_callback_join_req_listen` | learns b2 defaults via AP capability materialization; no RF configuration in response |
| 3 | 120 | `_mesh_pkt_join_req_policy_listen` | `mesh_database.go` policy retained across connections |
| 3 | 120 | `_apmngr_pkt_join_req_listen` | `attach.go` production capability/role response + `apstore.go` registration |
| 3 | 121 | `_mesh_pkt_join_req_listen` | `mesh_control.go` parent MAC, known parent/role/liveness checks |
| 3 | 100 | `_multi_link_pkt_discover_or_join_req_listen` | `mesh_control.go` AC name 0x05 |
| 3 | 200 | `acpdt_capwap_callback_join_reqeust_listen` | `attach.go` join |
| 3 | 256 | `_apdb_pkt_join_req_listen` | `RegisterApdbHandlers` + persistent `apdb_learning.go` hardware/firmware/RRST cache |
| 5 | 50 | `balance_capwap_callback_cfg_status_request_listen` | inline bit in `attach.go`, not a listener |
| 5 | 80 | `_apmngr_pkt_config_status_req_listen` | `attach.go` |
| 5 | 90 | `rdmngr_capwap_callback_cfg_status_request_listen` | original is no-op; no RF configuration in response |
| 5 | 100 | `_mesh_pkt_config_status_req_listen` | `mesh_control.go` (priority fixed to 100) |
| 5 | 100 | `_uac_wserv_pkt_config_status_req_listener` | `wservice.go` AP inventory/op1 → legacy delete/op2; cap4/51 keep reported WLANs |
| 5 | 200 | `acpdt_capwap_callback_configuration_status_reqeust_listen` | `attach.go` separate production ACPDT 10/28/2 |
| 8 | 100 | `apupd_capwap_callback_config_update_response_listen` | `RegisterImageActions` via admin |
| 9 | 1 | `balance_capwap_callback_wtp_event_request_listen` | `wsta.go` at 1 (0x0b) |
| 9 | 65 | `_rrm_pkt_wtp_event_listener` | `observed.go` |
| 9 | 80 | `_audit_client_pkt_wtp_event_listener` | excluded remote audit scope; read-only observer available |
| 9 | 80 | `_stats_pkt_wtp_event_listener` | `registerWirelessStatistics` |
| 9 | 90 | `_wsta_roam_pkt_wtp_event_listener` | `wsta.go` capability-directed V4/V6 decision path |
| 9 | 90 | `rdmngr_capwap_callback_wtp_event_request_listen` | `observed.go` |
| 9 | 120 | `_mesh_pkt_wtp_event_req_listen` | `mesh_control.go` |
| 9 | 120 | `_sensor_pkt_wtp_event_req_listen` | excluded WIPS scope; read-only observer available |
| 9 | 120 | `ac_sub_device_report_pkt_wtp_event_req_listen` | 0x80/0x83 telemetry; 0xa5 parsed via `OnPassthrough` |
| 9 | 120 | `_apmngr_pkt_wtp_event_req_listen` | `observed.go` ap_log |
| 9 | 120 | `_uac_lldp_pkt_echo_req_listen` | `observed.go` |
| 9 | 100 | `_uac_wsta_pkt_wtp_event_listener` | `wsta.go` |
| 9 | 100 | `_multi_link_pkt_wtp_evt_req_listen` | `multi_link.go` expected checksum, cap4/51 reply and master callbacks |
| 13 | 120 | `_apmngr_pkt_echo_req_listen` | `attach.go` |
| 13 | 120 | `ac_sub_device_report_pkt_echo_req_listen` | 0x8d drift parsed; TDCP msg7/0x83 sync sent (capability 49) |
| 15 | 1 | `apupd_capwap_callback_image_request_listen` | `RegisterUpdHandlers` via admin |
| 16 | 1 | `apupd_capwap_callback_image_response_listen` | `RegisterImageActions` via admin |

## Priority corrections already made

- `6eb2923`: station 0x33/0x9c and msg9 observer priorities.
- `b9091d1`: mesh config-status 130 -> 100, matching
  `_mesh_pkt_config_status_req_listen` registration.

## 验证含义

表格列注册入口，不代替完整状态语义；具体分支与测试见[本次报告](ac-dynamic-path-review-20261207.md)。未复刻原AC Linux主机服务以及已排除的认证/传感器/远程审计。32、8f、Mesh16等旧推断已纠正，不能继续使用旧示例包反证生产listener。
