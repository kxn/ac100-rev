#!/usr/bin/env python3
"""Execute original V4 RF channel check with its actual RRST region leaf.

Original instructions select the RRST branch, run the leaf and compare its
returned channel; they never normalize the input common block. AP/model/RF
lookups, region selection, non-RRST mutex lookup, locks and libc are explicit
substitutes. No complete JCS/Lua handler, driver, controller or AP is run.
"""
import hashlib
import itertools
import json
from pathlib import Path

from unicorn.mips_const import UC_MIPS_REG_A3
from audit_four_round_paths import IMAGES
from audit_hdap_paths import SYM
from audit_mobility_firmware import ELF32BE
from audit_region_edit import fixture, execute, trap

ROOT = Path(__file__).resolve().parents[1]
CHECK = '_uac_rdmngr_check_rd_chnl'
LEAF = 'apmngr_get_linkage_chnl_bwMode'


def check(elf, region, channel, bandwidth, rows_present=True, rrst=True):
    m = fixture(elf, [CHECK, LEAF])
    common, model, rows = 0x142000, 0x140000, 0x141000
    b = bytearray(32)
    b[:4] = (17).to_bytes(4, 'big')
    b[4:7] = bytes([1, 9, bandwidth])
    b[8:10] = (channel & 0xffff).to_bytes(2, 'big')
    m.u.mem_write(common, bytes(b))
    m.word(model+4, int(rows_present))
    m.word(model+0x34, rows)
    m.word(rows+4, 1)
    m.u.mem_write(rows+8, b'\1')
    m.u.mem_write(rows+9+7, b'\1')
    m.u.mem_write(rows+0x32, (36).to_bytes(2, 'big'))
    m.u.mem_write(rows+0x98, b'\1\1')  # radio1, BW mask bit0

    def entry():
        m.u.mem_write(m.arg(1), bytes(728))
        m.word(m.arg(1)+0x40, 333)
        m.ret(0)

    handlers = {
        'rdmngr_db_generate_ap_id': lambda: m.ret(1),
        'apdb_get_radio_mutex_channel': lambda: m.ret(0),
        'apdb_is_support_rrst': lambda: m.ret(int(rrst)),
        'apmngr_db_get_cur_using_region_code': lambda: m.ret(region),
        'apmngr_db_entry_get_by_id': entry,
        'apdb_hwver_exist_by_id': lambda: m.ret(1),
        'apdb_get_ap_by_id': lambda: (m.word(m.arg(2)+0x164, model), m.ret(0)),
        'rdmngr_db_generate_rd_id': lambda: m.ret((m.arg(0) << 4) | m.arg(1)),
    }
    for name, handler in handlers.items():
        m.handlers[SYM[name][0]] = handler
    trap(m)
    m.u.reg_write(UC_MIPS_REG_A3, common)
    result = execute(m, CHECK, 333, 0x144000, 1)
    after = bytes(m.u.mem_read(common, len(b)))
    assert after == bytes(b), ('validator modified input', region, channel, bandwidth)
    if rrst and rows_present:
        assert result == (1 if channel == -1 or region in (7, 255) and channel in (0, 36) else 0xffffffff), (region, channel, bandwidth, result)
    return dict(region=region, channel=channel, bandwidth=bandwidth, rows_present=rows_present,
                rrst=rrst, result=result, before=b.hex(), after=after.hex())


def main():
    path, digest = IMAGES['v4']
    elf = ELF32BE(ROOT/path, digest)
    cases = [check(elf, region, channel, bw) for region, channel, bw in itertools.product((7, 8, 255), (-1, 0, 36, 149), (0, 2, 3, 5))]
    cases += [check(elf, 7, channel, 3, rows_present=False) for channel in (-1, 36, 149)]
    cases += [check(elf, 7, channel, 3, rrst=False) for channel in (-1, 36, 52, 64, 149)]
    anchors = [dict(name=name, address=hex(SYM[name][0]), size=SYM[name][1],
                    sha256=hashlib.sha256(elf.read(*SYM[name])).hexdigest()) for name in (CHECK, LEAF)]
    print(json.dumps(dict(scope=__doc__, binary_sha256=digest, anchors=anchors, rows=cases), indent=2))


if __name__ == '__main__':
    main()
