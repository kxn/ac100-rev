# V4 stateful gaps

These are the remaining places where a CAPWAP reply or side effect depends on
state that uacgo does not model yet.  They are listed separately from parsed
elements: parsing a private element is not evidence that its command was
reproduced.

## Mesh enable 0x76/0x15

`_mesh_pkt_wtp_event_req_listen@0x4c2520` treats subtype 0x15 as the
desired mesh switch: zero is illegal, a changed value flips the AP mesh
switch and sends the vendor enable request.  uacgo stores the value on the
session, exposes it as `mesh_enabled`, calls `Engine.OnMeshEnable`, and sends
msg 7 with 0x25/0x76/0x15=1 when enabling (gated on capability bit 44).

## Multi-link

`_multi_link_pkt_wtp_evt_req_listen@0x664354` reads private 0x40 (switch
link) and 0x41 (config checksum), then answers a `0x25` envelope with field
0x40 and a four-byte status (2/3/4 depending on the multi-link state).  Go
answers from the stored link: unchanged -> 2, switch to master -> 3, switch to
standby -> 2, changed checksum on the same link -> 4.  A checksum-only report
(no 0x40 element) gets the original's `0x85` one-byte reply: 1 when the
checksum changed, 0 when it matches.  Go now keeps a per-AP `multiChanged` flag in the Engine: a checksum mismatch
sets it, a match clears it, switching to master while it is set returns 4,
and a returned 4 consumes the flag. The Engine map is keyed by AP MAC, so the
flag survives CAPWAP disconnect/reconnect like the original AP-indexed array.  The
handler is also gated on the same AP-entry bits the original checks at
`0x250` bit 4 and `0x254` bit 19: without either bit it updates the checksum
state but sends no `0x40`/`0x85` reply.  The original's array is indexed by AP id; the Engine map is the equivalent
per-AP state.

## Mesh

`_mesh_pkt_join_req_listen@0x4c1838`:

- private 0x76 subelement 0x10 is `u8 flag + child MAC[6]`;
- a rejected child gets result reply 1 (not 0x15);
- acceptance depends on parent/child AP DB entries, their running state and
  mesh configuration.

`_mesh_pkt_join_req_policy_listen@0x4c0a78` reads 0x76 subelement 0x1b as two
BE32 values and writes them into the AP DB entry.  Go parses it, dispatches `OnMeshPolicy`, and stores mask/policy on the AP
session (exposed as `mesh_policy_mask`/`mesh_policy` in `/api/aps`); it does
not write a separate mesh DB.

Accepted child joins are recorded on the Engine, keyed by parent MAC, so the
parent/child relation survives a CAPWAP reconnect and is merged into
`/api/aps` `mesh_children`.  This is only the relation; the vendor 0x40-byte
mesh rows, mesh configuration and re-operation state are still missing.

`_mesh_pkt_wtp_event_req_listen@0x4c2520` handles 0x76 subtypes 1/4/6/7/0x15/
0x16 by reading a 0x40-byte mesh row (child MAC, parent MAC, IP, state) and
updating the mesh DB.  These cannot be answered without the DB.

## TDCP time sync

`_apmngr_pkt_echo_req_listen@0x55afe4` reads 0x38 LED; the sub-device echo
listener reads 0x8d (`BE32 AP time + BE32 threshold`) and, when the threshold
is exceeded, sends CAPWAP msg 7 with a vendor 0x25/0x83 TDCP JSON
`{"method":"do","system":{"set_time":{"date":"YYYY/MM/DD","time":"<epoch+1>"}}}`.
Go implements the packet, capability-49 gate, `OnAPTimeDrift`, and the
3s/backoff/`Session.RetransMax` CAPWAP retransmit timer for this msg 7
(capability word0 bit `0x800`, stopped by the matching response).  The generic
command queue now shares the same `Session.RetransMax`/`RetransInterval`
(3s doubling, 60s cap) but blocks its worker while waiting; exhaustion raises
the FSM timeout event and tears the session down.  The 0x83 transaction
id is allocated globally like `g_send_tdcp_request_id`.

## Capability advertisements

Join 0x32 now uses the live AC100 V4 bitmap when the AP sends 0x32.  It is a
vendor snapshot, not a per-module registry; several live bits have no matching
`apmngr_support_capacity_register` call.  Msg 3's conditional 0x8f
sub-capability response is also not synthesized.

## Admin persistence

LLDP, AP log, LED and sensor callbacks exist, but the admin layer does not
persist them.  This is outside the CAPWAP wire, but it means the state is lost
on restart.

## 0x76/0x16 mesh re-operation

`_mesh_pkt_wtp_event_req_listen@0x4c2520` treats `0x76/0x16` as a list of
0x51-byte mesh DB rows (child MAC at +0, parent MAC at +8) and, for each row,
looks up the AP/pap entries and issues `mesh_pkt_re_operation_request_send`
for rows whose stored state differs.  It is not a query: it can start mesh
re-operation.  uacgo does not implement it because the mesh DB row layout and
the re-operation request are still missing; replying with a fixed value would
change AP state.

## Join 0x8f and 0x32

`_apmngr_pkt_join_req_listen@0x555d80` adds public `0x32` unconditionally
after `apmngr_support_capacity_get`.  The 3007 fixture has no `0x32` in its
Join response, so the implementation gates `0x32` on the AP sending it; the
live 7AP capture does send it.  Making the add unconditional was tried and
rejected by `cw_join_rsp_0074efe8.bin`, which is an original capture; the
unconditional `cw_service_msg_add` in the decompiled snippet is therefore
inside a condition not visible in that excerpt.  The gate stays.

The private `0x8f` envelope is added only when AP capability bit 26
(`0x04000000`) is set.  Its value comes from
`apmngr_support_sub_capacity_get`, which fills a 0xc0-byte table; uacgo has no
equivalent sub-capability registry, so it does not send `0x8f`.
