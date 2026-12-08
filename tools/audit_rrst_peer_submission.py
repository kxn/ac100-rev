#!/usr/bin/env python3
"""Execute V4 linked RF coordinator and its actual peer mutator/DB setter.

Same-frequency peer lookup supplies synthetic records. Direct-unit cases use
a strategy substitute; RRST cases also execute strategy construction, related
radio count, ordered row selection, pre-match and unit construction on a raw
matrix from a model-query substitute. Actual instructions mutate records,
write RF DB and order SQL/callback/checksum/send calls. Locks/libc, AP lookup,
SQL notification, callbacks, reinit, checksum and transport are substitutes.
No complete firmware, driver, AP or non-RRST strategy runs.
"""
import hashlib
import json
from pathlib import Path

from unicorn import UC_HOOK_CODE
from unicorn.mips_const import UC_MIPS_REG_A3
from audit_four_round_paths import IMAGES
from audit_hdap_paths import SYM
from audit_mobility_firmware import ELF32BE
from audit_region_edit import arg, fixture, execute, trap

ROOT = Path(__file__).resolve().parents[1]
LINK = '_bounded_v4_linked_modify'
SYM[LINK] = (0x6270b4, 0x798)
MUTATE = 'rdmngr_db_check_and_do_peer_radio_linked_modify'
CHANNEL = 'rdmngr_db_get_chnl_from_compliance_chnls'
SET = 'rdmngr_db_rd_entry_set'
STRATEGY = ['rdmngr_db_get_radio_cfg_linked_strategy', 'rdmngr_db_get_related_radio_num',
            'rdmngr_db_rrst_matched_row_search_strategy', 'rdmngr_db_rrst_matched_row_find',
            'rdmngr_db_rrst_matched_row_pre_match', 'rdmngr_db_check_fit_row_rrst_bandwidth',
            'rdmngr_db_check_fit_row_rrst_channel', 'rdmngr_db_check_fit_row_rrst_feature_involved',
            'rdmngr_db_check_fit_row_rrst_radio_abstract_status',
            'rdmngr_db_get_radio_attribute_relation_unit_by_rrst']


def scenario(elf, kind, fault='none', enabled=True, peer_channel=44, peer_bandwidth=0, rrst=False, source_mode=9):
    m = fixture(elf, [LINK, MUTATE, CHANNEL, SET] + (STRATEGY if rrst else []))
    slots, record, peers, units = 0x140000, 0x141000, 0x142000, 0x143000
    before = bytearray(84)
    before[:8] = (19).to_bytes(4, 'big') * 2
    before[8:11] = bytes([1, 7, peer_bandwidth])
    before[12:14] = peer_channel.to_bytes(2, 'big')
    before[25], before[72] = 10, int(enabled)
    m.u.mem_write(record, bytes(before))
    m.u.mem_write(peers, bytes(before))
    m.word(0x7cc650, slots)
    m.word(0x7cc65c, 1)
    m.word(slots+4, record)
    source = bytearray(80)
    source[:4] = (17).to_bytes(4, 'big')
    source[4:7] = bytes([1, source_mode, 0])
    source[8:10] = (36).to_bytes(2, 'big')
    source[21] = 6
    source[22:24] = (64).to_bytes(2, 'big')
    # rrst relation unit: radio, channel relation, mode relation, BW
    # compliance mode, then the member BW mask and default-first domain.
    unit = bytearray(218)
    unit[:4] = bytes([3, 1 if kind == 'equal' else 2, 1, 2])
    unit[12] = 1 << (2 if kind == 'bandwidth' else 0)
    domain = [36] if kind == 'exhausted' else [40, 44]
    for i, ch in enumerate(domain):
        unit[14+i*2:16+i*2] = ch.to_bytes(2, 'big')
    m.u.mem_write(units, bytes(unit))
    matrix = bytearray(508)
    matrix[:4], matrix[4:8], matrix[8] = (3).to_bytes(4, 'big'), (2).to_bytes(4, 'big'), 2
    for i, (rid, chs, mask) in enumerate(((1, [36], 2), (3, domain, unit[12]))):
        at = 0x2c+i*116
        matrix[at:at+4] = (3).to_bytes(4, 'big')
        for j, ch in enumerate(chs):
            matrix[at+6+j*2:at+8+j*2] = ch.to_bytes(2, 'big')
        matrix[at+108:at+110] = bytes([rid, mask])
        matrix[at+112:at+116] = int(kind == 'equal').to_bytes(4, 'big')
    trace, writes = [], []

    def entry():
        m.u.mem_write(m.arg(1), bytes(728))
        m.word(m.arg(1)+0x40, 333)
        m.u.mem_write(m.arg(1)+16, b'\0\1')
        m.ret(0)

    def peer_lookup():
        m.u.mem_write(arg(m, 22), bytes(before))
        m.word(arg(m, 23), 1)
        m.ret(0)

    def strategy():
        assert bytes(m.u.mem_read(arg(m, 22), 84)) == bytes(before) and arg(m, 23) == 1
        m.u.mem_write(arg(m, 25), b'\1')
        m.ret(units)

    def observe(u, pc, size, data):
        if pc == SYM[SET][0]:
            b = bytes(m.u.mem_read(m.arg(0), 84))
            writes.append(b.hex())
            trace.append(['db_set', b[9], b[10], int.from_bytes(b[12:14], 'big', signed=True)])

    m.u.hook_add(UC_HOOK_CODE, observe)
    sends = 0

    def send():
        nonlocal sends
        sends += 1
        trace.append(['send', sends])
        m.ret(-1 if fault == f'send{sends}' else 0)

    handlers = {
        'rdmngr_db_generate_ap_id': lambda: m.ret(1),
        'rdmngr_db_generate_rd_id': lambda: m.ret((m.arg(0) << 4) | m.arg(1)),
        'apmngr_db_entry_get_by_id': entry,
        'rdmngr_db_get_same_freq_type_peer_radio': peer_lookup,
        'rdmngr_db_get_radio_cfg_linked_strategy': strategy,
        'rdmngr_db_free_radio_cfg_linked_strategy': lambda: m.ret(0),
        'rdmngr_db_generate_rd_idx_by_rd_id': lambda: m.ret(0),
        'apmngr_db_get_ap_max': lambda: m.ret(1),
        'apmngr_db_get_template_max': lambda: m.ret(1),
        'apmngr_db_get_sensor_max': lambda: m.ret(1),
        'rdmngr_db_rd_update': lambda: (trace.append(['sql_update', m.arg(1)]), m.ret(0)),
        'rdmngr_callback_proc': lambda: (trace.append(['callback', m.arg(0)]), m.ret(0)),
        'rdmngr_db_update_reinit_state': lambda: (trace.append(['reinit']), m.ret(-1 if fault == 'reinit' else 0)),
        'apmngr_checksum_update': lambda: (trace.append(['checksum', m.arg(1)]), m.ret(-1 if fault == 'checksum' else 0)),
        'rdmngr_wtp_pkt_send': send,
    }
    for name, handler in handlers.items():
        if not rrst or name != STRATEGY[0]:
            m.handlers[SYM[name][0]] = handler
    if rrst:
        def rrst_query():
            m.u.mem_write(arg(m, 3), bytes(matrix))
            m.word(arg(m, 5), 1)
            m.ret(0)
        m.handlers[SYM['apdb_get_specified_rrst'][0]] = rrst_query
        m.handlers[SYM['apmngr_db_get_cur_using_rrst_idx'][0]] = lambda: m.ret(1)
        m.handlers[0x408450] = lambda: m.ret(0x151000)
        m.handlers[0x407df0] = lambda: m.ret(0)
    trap(m)
    m.u.reg_write(UC_MIPS_REG_A3, int.from_bytes(source[8:12], 'big'))
    for i in range(12, 80, 4):
        m.word(0x1f0000+i+4, int.from_bytes(source[i:i+4], 'big'))
    result = execute(m, LINK, 17, 17, int.from_bytes(source[4:8], 'big'))
    after = bytes(m.u.mem_read(record, 84))
    assert result == 0, (kind, fault, trace, result)
    # Mode relation1 detects mismatch but never copies source mode9.
    assert after[9] == 7, (kind, trace, after.hex())
    if kind == 'equal':
        assert after[12:14] == before[12:14], trace
    return dict(kind=kind, fault=fault, enabled=enabled, peer_channel=peer_channel, rrst=rrst, source_mode=source_mode,
                peer_bandwidth=peer_bandwidth, source=source.hex(), unit=unit.hex(),
                before=before.hex(), after=after.hex(), writes=writes, trace=trace, result=result)


def main():
    path, digest = IMAGES['v4']
    elf = ELF32BE(ROOT/path, digest)
    rows = [scenario(elf, kind, fault=fault) for kind in ('equal', 'mutual', 'bandwidth', 'exhausted')
            for fault in ('none', 'reinit', 'checksum', 'send1', 'send2')]
    rows += [scenario(elf, kind, enabled=False) for kind in ('equal', 'mutual', 'bandwidth', 'exhausted')]
    rows += [scenario(elf, kind, peer_channel=36, peer_bandwidth=3) for kind in ('mutual', 'bandwidth', 'exhausted')]
    rows += [scenario(elf, kind, rrst=True, peer_channel=channel, peer_bandwidth=bw)
             for kind in ('equal', 'mutual', 'bandwidth', 'exhausted')
             for channel, bw in ((36, 3), (44, 0), (161, 0), (44, 2))]
    rows += [scenario(elf, kind, rrst=True, enabled=False) for kind in ('equal', 'mutual', 'bandwidth', 'exhausted')]
    rows += [scenario(elf, kind, rrst=True, peer_channel=44, peer_bandwidth=2, source_mode=7) for kind in ('equal', 'mutual')]
    names = [LINK, MUTATE, CHANNEL, SET] + STRATEGY
    anchors = [dict(name=n, address=hex(SYM[n][0]), size=SYM[n][1],
                    sha256=hashlib.sha256(elf.read(*SYM[n])).hexdigest()) for n in names]
    print(json.dumps(dict(scope=__doc__, binary_sha256=digest, anchors=anchors, rows=rows), indent=2))


if __name__ == '__main__':
    main()
