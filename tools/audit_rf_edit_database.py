#!/usr/bin/env python3
"""Execute V4 ordinary RF JCS writes on retained RAM radio records.

Original JSON field selection/sentinel construction, full84-byte RF DB setter
and callback ordering execute. JSON nodes, AP/model/DB lookup, index/locks,
channel validation, enable-only writes, checksum, transport, peer linkage and
callback dispatch are substitutes. Sparse raw inputs illustrate native unset
bytes; the Go HTTP API has its own input expansion, not this raw JSON schema.
This does not execute Lua/SQLite, a driver, service or physical AP.
"""
import hashlib
import json
from pathlib import Path
from unicorn import UC_HOOK_CODE
from audit_four_round_paths import IMAGES
from audit_hdap_paths import SYM
from audit_mobility_firmware import ELF32BE
from audit_region_edit import fixture, execute, trap

ROOT = Path(__file__).resolve().parents[1]
NAME = '_uac_rdmngr_jcs_modify'


def scenario(elf, change):
    dbset = 'rdmngr_db_rd_entry_set'
    m = fixture(elf, [NAME, dbset])
    values = dict(rf_id=17, **change)
    nodes = {0x110000+i*16: value for i, value in enumerate(values.values())}
    pointers = {key: 0x110000+i*16 for i, key in enumerate(values)}
    trace, written = [], []
    before = bytearray(84)
    before[:4] = before[4:8] = (17).to_bytes(4, 'big')
    before[8:11] = bytes([1, 9, 2])
    before[12:14] = (36).to_bytes(2, 'big')
    before[25] = 10
    before[26:28] = (64).to_bytes(2, 'big')
    before[30:32] = before[34:36] = (2346).to_bytes(2, 'big')
    before[32:34] = (100).to_bytes(2, 'big')
    before[36:40] = b'\1\1\1\1'
    before[72] = 1

    slots, record = 0x140000, 0x141000
    m.word(0x7cc650, slots)
    m.word(0x7cc65c, 1)
    m.word(slots+4, record)
    m.u.mem_write(record, bytes(before))

    def text(at):
        return bytes(m.u.mem_read(at, 256)).split(b'\0', 1)[0].decode()

    for node, value in nodes.items():
        if isinstance(value, str):
            m.u.mem_write(node+0x10000, value.encode()+b'\0')
    m.handlers[0x407ab0] = lambda: m.ret(pointers.get(text(m.arg(1)), 0))
    m.handlers[0x406ff0] = lambda: m.ret(6 if isinstance(nodes[m.arg(0)], str) else 3)
    m.handlers[0x407190] = lambda: m.ret(m.arg(0)+0x10000)
    m.handlers[0x407440] = lambda: m.ret(nodes[m.arg(0)])
    m.handlers[0x407d10] = lambda: m.ret((text(m.arg(0)) > text(m.arg(1)))-(text(m.arg(0)) < text(m.arg(1))))
    m.handlers[0x4074d0] = lambda: m.ret(0x180000)
    m.handlers[0x4075e0] = lambda: m.ret(0)

    def old():
        m.u.mem_write(m.arg(1), bytes(m.u.mem_read(record, 84)))
        m.ret(0)

    def observe_write(u, pc, size, data):
        if pc == SYM[dbset][0]:
            written.append(bytes(m.u.mem_read(m.arg(0), 84)).hex())
            trace.append(['db_set'])

    m.u.hook_add(UC_HOOK_CODE, observe_write)

    handlers = {
        'rdmngr_db_rd_entry_get': old,
        'rdmngr_db_generate_ap_id': lambda: m.ret(1),
        'apmngr_db_entry_get_by_id': lambda: (m.word(m.arg(1)+0x40, 333), m.ret(0)),
        'apdb_is_hdap_by_id': lambda: m.ret(0),
        'rdmngr_profile_support_rssi_kick': lambda: m.ret(1),
        '_uac_rdmngr_check_rd_chnl': lambda: m.ret(1),
        'rdmngr_db_generate_rd_idx_by_rd_id': lambda: m.ret(0),
        'apmngr_db_get_ap_max': lambda: m.ret(1),
        'apmngr_db_get_template_max': lambda: m.ret(1),
        'apmngr_db_get_sensor_max': lambda: m.ret(1),
        'rdmngr_db_rd_entry_channel_reselect_reset': lambda: (trace.append(['reselect_reset']), m.ret(0)),
        'rdmngr_db_rd_entry_enable': lambda: (m.u.mem_write(record+72, b'\1'), trace.append(['enable']), m.ret(0)),
        'rdmngr_db_rd_entry_disable': lambda: (m.u.mem_write(record+72, b'\0'), trace.append(['disable']), m.ret(0)),
        'rdmngr_trigger_radio_onoff_nms_event': lambda: (trace.append(['onoff_nms']), m.ret(0)),
        'rdmngr_callback_proc': lambda: (trace.append(['callback', m.arg(0)]), m.ret(0)),
        'rdmngr_db_update_reinit_state': lambda: (trace.append(['reinit']), m.ret(0)),
        'apmngr_checksum_update': lambda: (trace.append(['checksum', m.arg(1)]), m.ret(0)),
        'rdmngr_wtp_pkt_send': lambda: (trace.append(['send']), m.ret(0)),
    }
    for name, handler in handlers.items():
        m.handlers[SYM[name][0]] = handler
    m.handlers[0x6270b4] = lambda: (trace.append(['linked']), m.ret(0))
    trap(m)
    execute(m, NAME, 0x100000, 0x101000)
    return dict(change=change, before=before.hex(), after=bytes(m.u.mem_read(record,84)).hex(), writes=written, trace=trace)


def main():
    path, digest = IMAGES['v4']
    elf = ELF32BE(ROOT/path, digest)
    cases = [dict(power_level=6), dict(channel=149), dict(bandwidth=0), dict(wmm='off'),
             dict(rf_state='off', channel=149, bandwidth=0), dict(rf_state='on')]
    full = dict(freq_band=1, mode=9, bandwidth=3, channel=36, power_level=10, max_usr=64,
                antenna=0, frag_thr=2346, bcn_intvl=100, manage_frame_rate=1,
                rts_thr=2346, dtim_prd=1, rf_chnl_reselect=0, wmm='on')
    cases += [dict(full, bcn_intvl=201), dict(full, rf_state='off', bcn_intvl=201)]
    rows = [scenario(elf, case) for case in cases]
    assert bytes.fromhex(rows[6]['after'])[10] == 3
    assert bytes.fromhex(rows[6]['after'])[32:34] == (201).to_bytes(2,'big')
    assert rows[7]['writes'] == []
    assert bytes.fromhex(rows[7]['after'])[10] == 2
    names = [NAME, 'rdmngr_db_rd_entry_set', '_uac_rdmngr_check_rd_chnl']
    anchors = [dict(name=n, address=hex(SYM[n][0]), size=SYM[n][1],
                    sha256=hashlib.sha256(elf.read(*SYM[n])).hexdigest()) for n in names]
    print(json.dumps(dict(scope=__doc__, binary_sha256=digest, anchors=anchors, rows=rows), indent=2))


if __name__ == '__main__':
    main()
