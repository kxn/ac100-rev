#!/usr/bin/env python3
"""Execute V4 CAP RF enable listener, closest-radio lookup and Leave writes.

Original code owns CAP=-1 gating, source lookup/clamping, changed-only setter
calls and the Leave record writes. Model/AP/RD lookups, setter side effects,
clock, locks and cloud reset are explicit substitutes. No transport or AP runs.
"""
import hashlib
import itertools
import json
from pathlib import Path
from audit_four_round_paths import IMAGES
from audit_hdap_paths import SYM, execute, vm
from audit_mobility_firmware import ELF32BE

ROOT = Path(__file__).resolve().parents[1]


def cap_changes(elf):
    rows = []
    for role, parent, target, cap, fail_at in itertools.product(range(9), ([], [0], [1], [0, 1], [0, 1, 1]), ([0, 1], [2, 1, 0], [1, 1, 1]), (-1, 2), (0, 2)):
        m = vm(elf, ['rdmngr_api_for_apmngr_cap_change', 'rdmngr_db_get_closet_freq_band_rd_id'])
        entry = 0x100000
        m.u.mem_write(entry + 0x10, b'\0\3')
        m.word(entry + 0x14, role)
        m.u.mem_write(entry + 0x18, (cap & 65535).to_bytes(2, 'big'))
        original = [int(i % 2 == 0) for i in range(len(target))]
        source = [int(i % 2 != 0) for i in range(len(parent))]
        setters = []
        m.handlers[SYM['rdmngr_db_get_ap_radio_cnt'][0]] = lambda: m.ret(len(target))
        m.handlers[SYM['rdmngr_db_generate_rd_id'][0]] = lambda: m.ret(m.arg(0) * 16 + m.arg(1))
        def frequency():
            n = m.arg(0) & 15
            band = target[n - 1]
            ordinal = sum(b == (0 if band == 0 else 1) for b in target[:n])
            m.word(m.arg(1), band); m.word(m.arg(2), ordinal)
            m.ret(-1 if n == fail_at else 0)
        m.handlers[SYM['rdmngr_db_get_freq_band_idx'][0]] = frequency
        m.handlers[SYM['rdmngr_db_get_rd_status'][0]] = lambda: m.ret((original if m.arg(0) >> 4 == 3 else source)[(m.arg(0) & 15) - 1])
        def lookup():
            m.u.mem_write(m.arg(1) + 0x10, b'\0\2'); m.word(m.arg(1) + 0x40, 222); m.ret(0)
        m.handlers[SYM['apmngr_db_entry_get_by_id'][0]] = lookup
        m.handlers[SYM['apdb_radio_count_by_id'][0]] = lambda: m.ret(len(parent))
        m.handlers[SYM['rdmngr_db_get_rd_freq_band'][0]] = lambda: m.ret(parent[(m.arg(0) & 15) - 1])
        m.handlers[SYM['rdmngr_rf_state_set'][0]] = lambda: (setters.append([m.arg(0), m.arg(1), m.arg(2)]), m.ret(0))
        def unexpected():
            raise AssertionError('cloud configuration is outside these vectors')
        m.handlers[SYM['reset_ap_cloud_config_id_in_mem_db'][0]] = unexpected
        result = execute(m, 'rdmngr_api_for_apmngr_cap_change', 1, entry)
        expected = []
        if cap != -1:
            for n, band in enumerate(target, 1):
                if n == fail_at:
                    break
                ordinal = sum(b == (0 if band == 0 else 1) for b in target[:n])
                matches = [i for i, b in enumerate(parent) if b == band]
                # Original checks ordinal<1 after its first loop iteration,
                # even when that first radio has another frequency.
                selected = 0 if parent and ordinal < 1 else matches[min(ordinal, len(matches))-1] if matches else None
                value = source[selected] if selected is not None else 1
                if value != original[n - 1]:
                    expected.append([0x30 + n, value, 0])
        assert setters == expected, (role, parent, target, cap, fail_at, setters, expected)
        assert result == (0xffffffff if cap != -1 and fail_at else 0)
        rows.append(dict(role=role, parent_bands=parent, parent_enabled=source, target_bands=target, target_enabled=original, cap=cap, fail_at=fail_at, setters=setters, result=result))
    return rows


def leave(elf):
    rows = []
    for enabled, info in itertools.product((0, 1, 2), (0, 1, 3, 4)):
        m = vm(elf, ['rdmngr_db_ap_leave'])
        table, row = 0x110000, 0x120000
        m.word(0x7cc650, table); m.word(table + 8 + 4, row)
        m.u.mem_write(row, bytes([0x55]) * 0x54); m.word(row, 0x31)
        m.u.mem_write(row + 0x48, bytes([enabled])); m.u.mem_write(row + 0x4e, bytes([info]))
        before = bytes(m.u.mem_read(row, 0x54))
        m.handlers[SYM['rdmngr_db_generate_rd_idx'][0]] = lambda: m.ret(1)
        assert execute(m, 'rdmngr_db_ap_leave', 3, 1) == 0
        after = bytes(m.u.mem_read(row, 0x54))
        expected = bytearray(before); expected[0x4e] = 3 if enabled == 1 else 4 if enabled == 0 else info
        assert after == expected
        rows.append(dict(enabled=enabled, previous_info=info, current_info=after[0x4e], common_unchanged=after[4:0x48] == before[4:0x48]))
    return rows


def main():
    path, digest = IMAGES['v4']; elf = ELF32BE(ROOT / path, digest)
    names = ['rdmngr_api_for_apmngr_cap_change', 'rdmngr_db_get_closet_freq_band_rd_id', 'rdmngr_rf_state_set', 'rdmngr_db_ap_leave', '_mesh_cb_child_capid_clear', 'rdmngr_api_for_ap_leave']
    anchors = [dict(name=n, address=hex(SYM[n][0]), size=SYM[n][1], sha256=hashlib.sha256(elf.read(*SYM[n])).hexdigest()) for n in names]
    print(json.dumps(dict(scope=__doc__, binary_sha256=digest, anchors=anchors, cap_changes=cap_changes(elf), leave=leave(elf)), indent=2))


if __name__ == '__main__':
    main()
