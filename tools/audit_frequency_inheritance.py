#!/usr/bin/env python3
"""Execute V4 RF inherit/copy listeners and real common-row/DB update callees.

The original MIPS routines own source-enable gates, byte copying, target-ID
rewrite, runtime-tail preservation and copy-only DB update ordering. Index,
model/count, locks, allocator, memcpy and message queue are explicit substitutes.
No full AP creation/event dispatch, SQLite worker, driver or network executes.
"""
import hashlib
import itertools
import json
from pathlib import Path
from audit_four_round_paths import IMAGES
from audit_hdap_paths import SYM, vm, execute
from audit_mobility_firmware import ELF32BE

ROOT = Path(__file__).resolve().parents[1]


def rows(elf):
    result = []
    for copy, enabled, source_bands, target_bands in itertools.product((False, True), range(4), itertools.product((0, 1), repeat=2), itertools.product((0, 1), repeat=2)):
        name = 'rdmngr_api_for_apmngr_copy' if copy else 'rdmngr_api_for_apmngr_inherit'
        m = vm(elf, [name, 'rdmngr_db_get_rd_status', 'rdmngr_db_rd_inherit', 'rdmngr_db_rd_update'])
        table, target, source = 0x100000, 0x110000, 0x111000
        m.word(0x7cc65c, 4); m.word(0x7cc650, table)
        for at, aid in ((target, 1), (source, 4)):
            m.u.mem_write(at+0x10, aid.to_bytes(2, 'big'))
            m.word(at+0x40, 123)
        records = {}
        for aid, bands in ((1, target_bands), (4, source_bands)):
            for i, band in enumerate(bands):
                rid = aid*16+i+1
                idx = aid*4+i
                at = 0x120000+idx*0x100
                records[rid] = (idx, at)
                m.word(table+idx*8+4, at)
                m.word(at, rid)
                data = bytearray([aid+1]*72)
                data[0:4] = rid.to_bytes(4, 'big')
                data[4] = band
                data[0x44] = int(bool(enabled & (1 << i))) if aid == 4 else 1
                m.u.mem_write(at+4, bytes(data))
                m.u.mem_write(at+76, bytes([aid+0xa0])*8)
        before = {rid: bytes(m.u.mem_read(at, 84)) for rid, (_, at) in records.items()}
        m.handlers[SYM['rdmngr_db_generate_rd_idx_by_rd_id'][0]] = lambda: m.ret(records.get(m.arg(0), (0xffffffff, 0))[0])
        m.handlers[SYM['rdmngr_db_get_ap_radio_cnt'][0]] = lambda: m.ret(2)
        m.handlers[SYM['rdmngr_db_generate_rd_id'][0]] = lambda: m.ret(m.arg(0)*16+m.arg(1))
        for callee, value in (('apmngr_db_get_ap_max', 16), ('apmngr_db_get_template_max', 4), ('apmngr_db_get_sensor_max', 2), ('apdb_is_hdap_by_id', 0)):
            m.handlers[SYM[callee][0]] = lambda value=value: m.ret(value)
        def unrelated_peer():
            raise AssertionError('ordinary AP unexpectedly entered HDAP relativity')
        m.handlers[SYM['rdmngr_db_generate_rd_idx'][0]] = unrelated_peer
        m.handlers[SYM['rdmngr_db_do_relativity'][0]] = unrelated_peer
        m.handlers[0x407df0] = lambda: m.ret(0)
        allocation = 0x180000
        m.handlers[0x408450] = lambda: m.ret(allocation)
        trace = []
        def send():
            data = bytes(m.u.mem_read(m.arg(1), 84))
            trace.append(dict(kind=m.arg(0), record_id=int.from_bytes(data[0:4], 'big'), band=data[8], raw=data.hex()))
            m.ret(0)
        m.handlers[SYM['rdmngr_db_msg_send'][0]] = send
        assert execute(m, name, target, source) == 0
        output = []
        for i in range(2):
            rid, parent = 0x11+i, 0x41+i
            at = records[rid][1]
            data = bytes(m.u.mem_read(at, 84))
            expected = bytearray(before[rid])
            if enabled & (1 << i):
                expected[4:76] = before[parent][4:76]
                expected[4:8] = rid.to_bytes(4, 'big')
            assert data == bytes(expected), (copy, enabled, source_bands, target_bands, i)
            output.append(dict(radio=i+1, band=data[8], enabled=data[0x48], raw=data.hex()))
        expected_updates = [0x11+i for i in range(2) if copy and enabled & (1 << i)]
        assert [r['record_id'] for r in trace] == expected_updates
        assert all(r['kind'] == 2 for r in trace)
        result.append(dict(copy=copy, enabled_mask=enabled, source_bands=source_bands, target_bands=target_bands, output=output, updates=trace, frequency_callback=False))
    return result


def main():
    path, digest = IMAGES['v4']; elf = ELF32BE(ROOT/path, digest)
    names = ['rdmngr_api_for_apmngr_inherit', 'rdmngr_api_for_apmngr_copy', 'rdmngr_db_get_rd_status', 'rdmngr_db_rd_inherit', 'rdmngr_db_rd_update', 'rdmngr_db_ap_model_update', '_uac_wserv_ap_copy']
    anchors = [dict(name=n, address=hex(SYM[n][0]), size=SYM[n][1], sha256=hashlib.sha256(elf.read(*SYM[n])).hexdigest()) for n in names]
    print(json.dumps(dict(scope=__doc__, binary_sha256=digest, anchors=anchors, rows=rows(elf)), indent=2))


if __name__ == '__main__':
    main()
