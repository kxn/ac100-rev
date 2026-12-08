#!/usr/bin/env python3
"""Execute V4 RRM RF modifier with actual RRST check, region leaf and DB setter.

The actual no-op data-sync routine also executes. AP/model lookups, indexing,
model capability predicates, SQL notification, reinit/checksum, RF submissions,
callback dispatch and linked peer modification are explicit substitutes.
No complete RRM coordinator, SQL service, driver, physical AP or network runs.
"""
import hashlib
import itertools
import json
from pathlib import Path

from unicorn import UC_HOOK_CODE
from unicorn.mips_const import UC_MIPS_REG_A3
from audit_four_round_paths import IMAGES
from audit_hdap_paths import SYM
from audit_mobility_firmware import ELF32BE
from audit_region_edit import fixture, execute, trap
from audit_rf_channel_validation import CHECK, LEAF

ROOT = Path(__file__).resolve().parents[1]
MODIFY = 'uac_rdmngr_chnl_pwr_modify_by_rdid'
SET = 'rdmngr_db_rd_entry_set'
SYNC = 'rdmngr_db_datasync_rd_chnl_bw_pwr'


def scenario(elf, channel=149, channel_apply=True, bandwidth=3, mode=9,
             power_apply=True, bw_apply=True, fault='none', support_ac=True, previous_bandwidth=2):
    m = fixture(elf, [MODIFY, CHECK, LEAF, SET, SYNC])
    trace = []
    slots, record, model, rows = 0x140000, 0x141000, 0x142000, 0x143000
    before = bytearray(84)
    before[:8] = (17).to_bytes(4, 'big') * 2
    before[8:11] = bytes([1, mode, previous_bandwidth])
    before[12:14] = (36).to_bytes(2, 'big')
    before[25], before[72] = 10, 1
    m.u.mem_write(record, bytes(before))
    m.word(0x7cc650, slots)
    m.word(0x7cc65c, 1)
    m.word(slots+4, record)
    m.word(model+4, 1)
    m.word(model+0x34, rows)
    m.word(rows+4, 1)
    m.u.mem_write(rows+8, b'\1')
    m.u.mem_write(rows+9+7, b'\1')
    m.u.mem_write(rows+0x32, (36).to_bytes(2, 'big'))
    m.u.mem_write(rows+0x98, b'\1\1')

    def entry():
        out = m.arg(1)
        m.u.mem_write(out, bytes(728))
        m.word(out+0x40, 333)
        m.u.mem_write(out+16, b'\0\1')
        m.ret(0)

    sends = 0

    def sender():
        nonlocal sends
        sends += 1
        trace.append(['send', sends])
        m.ret(-1 if fault == f'send{sends}' else 0)

    def observe(u, pc, size, data):
        if pc == SYM[SET][0]:
            b = bytes(m.u.mem_read(m.arg(0), 84))
            trace.append(['db_set', int.from_bytes(b[12:14], 'big', signed=True), b[10], b[25]])
        elif pc == SYM[CHECK][0]:
            trace.append(['channel_check'])

    m.u.hook_add(UC_HOOK_CODE, observe)
    handlers = {
        'rdmngr_db_rd_entry_get': lambda: (m.u.mem_write(m.arg(1), bytes(m.u.mem_read(record, 84))), m.ret(0)),
        'rdmngr_db_generate_ap_id': lambda: m.ret(1),
        'apmngr_db_entry_get_by_id': entry,
        'apdb_get_radio_mutex_channel': lambda: m.ret(0),
        'apdb_is_support_rrst': lambda: m.ret(1),
        'apmngr_db_get_cur_using_region_code': lambda: m.ret(7),
        'apdb_hwver_exist_by_id': lambda: m.ret(1),
        'apdb_get_ap_by_id': lambda: (m.word(m.arg(2)+0x164, model), m.ret(0)),
        'rdmngr_db_generate_rd_id': lambda: m.ret((m.arg(0) << 4) | m.arg(1)),
        'apdb_is_hdap_by_id': lambda: m.ret(0),
        'apdb_support_160M_by_id': lambda: m.ret(0),
        'apdb_support_11ac_by_id': lambda: m.ret(int(support_ac)),
        'apdb_support_11ax_by_id': lambda: m.ret(0),
        'apdb_support_11be_by_id': lambda: m.ret(0),
        'rdmngr_db_generate_rd_idx_by_rd_id': lambda: m.ret(0),
        'apmngr_db_get_ap_max': lambda: m.ret(1),
        'apmngr_db_get_template_max': lambda: m.ret(1),
        'apmngr_db_get_sensor_max': lambda: m.ret(1),
        'rdmngr_db_rd_update': lambda: (trace.append(['sql_update', m.arg(1)]), m.ret(0)),
        'rdmngr_callback_proc': lambda: (trace.append(['callback', m.arg(0)]), m.ret(0)),
        'rdmngr_db_update_reinit_state': lambda: (trace.append(['reinit']), m.ret(-1 if fault == 'reinit' else 0)),
        'apmngr_checksum_update': lambda: (trace.append(['checksum', m.arg(1)]), m.ret(-1 if fault == 'checksum' else 0)),
        'rdmngr_wtp_pkt_send': sender,
    }
    for name, handler in handlers.items():
        m.handlers[SYM[name][0]] = handler
    m.handlers[0x6270b4] = lambda: (trace.append(['linked']), m.ret(0))
    trap(m)
    m.u.reg_write(UC_MIPS_REG_A3, bandwidth)
    for at, value in ((16, int(bw_apply)), (20, 6), (24, int(power_apply))):
        m.word(0x1f0000+at, value)
    result = execute(m, MODIFY, 17, channel, int(channel_apply))
    after = bytes(m.u.mem_read(record, 84))
    assert result == 0, (channel, trace, result)
    expected_channel = channel if channel_apply and channel in (-1, 0, 36) else 36
    assert int.from_bytes(after[12:14], 'big', signed=True) == expected_channel, trace
    assert after[25] == (6 if power_apply else 10), trace
    assert ('channel_check' in [t[0] for t in trace]) == channel_apply
    return dict(channel=channel, channel_apply=channel_apply, bandwidth=bandwidth,
                bw_apply=bw_apply, power_apply=power_apply, mode=mode, support_ac=support_ac,
                previous_bandwidth=previous_bandwidth, fault=fault, before=before.hex(), after=after.hex(), result=result, trace=trace)


def main():
    path, digest = IMAGES['v4']
    elf = ELF32BE(ROOT/path, digest)
    cases = [scenario(elf, channel=ch, channel_apply=apply, bandwidth=bw, mode=mode)
             for ch, apply, bw, mode in itertools.product((-1, 0, 36, 149), (False, True), (0, 2, 3, 5), (0, 7, 9))]
    cases += [scenario(elf, fault=fault) for fault in ('reinit', 'checksum', 'send1', 'send2')]
    cases += [scenario(elf, bandwidth=bw, bw_apply=False) for bw in (0, 3)]
    cases += [scenario(elf, bandwidth=bw, support_ac=False) for bw in (3, 5)]
    cases += [scenario(elf, bandwidth=3, previous_bandwidth=3, support_ac=support)
              for support in (False, True)]
    cases += [scenario(elf, channel_apply=False, bw_apply=False, bandwidth=3, mode=mode)
              for mode in (0, 7, 9)]
    names = [MODIFY, CHECK, LEAF, SET, SYNC]
    anchors = [dict(name=n, address=hex(SYM[n][0]), size=SYM[n][1],
                    sha256=hashlib.sha256(elf.read(*SYM[n])).hexdigest()) for n in names]
    print(json.dumps(dict(scope=__doc__, binary_sha256=digest, anchors=anchors, rows=cases), indent=2))


if __name__ == '__main__':
    main()
