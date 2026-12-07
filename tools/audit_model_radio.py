#!/usr/bin/env python3
"""Execute isolated V4 model RF reset selection and common-parameter writes.

Original instructions select old-CAP enable bits and default-frequency
ordinals, stop at missing RD records, and write common RF defaults. Model/RD
lookup, allocation/locks and init callees are explicit substitutes as noted.
No controller, AP, driver, SQLite or radio transmission runs.
"""
import hashlib
import itertools
import json
from pathlib import Path
from unicorn.mips_const import UC_MIPS_REG_A3
from audit_four_round_paths import IMAGES
from audit_hdap_paths import SYM, execute, vm
from audit_mesh_paths import arg
from audit_mobility_firmware import ELF32BE

ROOT = Path(__file__).resolve().parents[1]


def reset_selection(elf):
    rows = []
    for role in (0, 4, 5, 6, 8):
        for parent in ([], [0], [1], [0, 1], [0, 0, 1], [0, 1, 1]):
            for bands in ([0, 1], [1, 0, 1], [0, 0, 1, 1], [2, 1, 0]):
                for missing in (0, 2):
                    m = vm(elf, ['rdmngr_db_ap_model_update'])
                    entry, table = 0x100000, 0x110000
                    m.u.mem_write(entry + 0x10, b'\0\3')
                    m.word(entry + 0x14, role)
                    m.u.mem_write(entry + 0x18, b'\0\2')
                    m.word(0x7cc650, table)
                    for n in range(1, len(bands) + 1):
                        m.word(table + n * 8 + 4, 0 if n == missing else 0x120000 + n * 0x100)
                    enabled = [(n % 2) for n in range(len(parent))]
                    for n, value in enumerate(enabled):
                        at = 0x130000 + n * 0x100
                        m.word(table + (16 + n) * 8 + 4, at)
                        m.u.mem_write(at + 0x48, bytes([value]))
                    def parent_list():
                        two = [n for n, b in enumerate(parent) if b == 0]
                        five = [n for n, b in enumerate(parent) if b == 1]
                        for k, indexes in ((1, two), (4, five)):
                            for n, index in enumerate(indexes):
                                m.word(arg(m, k) + n * 4, 0x20 + index)
                        m.word(arg(m, 3), len(two)); m.word(arg(m, 6), len(five)); m.ret(0)
                    m.handlers[SYM['rdmngr_db_get_radio_list_by_ap_id'][0]] = parent_list
                    m.handlers[SYM['rdmngr_db_generate_rd_idx'][0]] = lambda: m.ret(m.arg(1))
                    m.handlers[SYM['rdmngr_db_generate_rd_idx_by_rd_id'][0]] = lambda: m.ret(16 + m.arg(0) - 0x20)
                    m.handlers[SYM['apdb_get_dft_radio_freq_by_id'][0]] = lambda: m.ret(bands[m.arg(2) - 1])
                    calls = []
                    def init():
                        calls.append([m.arg(0), (m.arg(1) - 0x120004) // 0x100, m.arg(2), arg(m, 3)])
                        m.ret(0)
                    m.handlers[SYM['rdmngr_db_init_comPara'][0]] = init
                    result = execute(m, 'rdmngr_db_ap_model_update', entry, len(bands), 333)
                    expected = []
                    two_count, five_count = 0, 0
                    for n, band in enumerate(bands, 1):
                        if n == missing:
                            break
                        if band == 0:
                            two_count += 1
                            ordinal = two_count
                        else:
                            five_count += 1
                            ordinal = five_count
                        choices = [i for i, b in enumerate(parent) if b == band]
                        on = enabled[choices[min(ordinal, len(choices)) - 1]] if role in (4, 5, 6, 8) and band in (0, 1) and choices else 1
                        expected.append([333, n, band, on])
                    assert calls == expected and result == (0xffffffff if missing else 0), (role, parent, bands, missing, calls, result)
                    rows.append(dict(role=role, parent_bands=parent, parent_enabled=enabled, target_bands=bands, missing=missing, calls=calls, result=result))
    return rows


def common_defaults(elf):
    rows = []
    for band, features, enabled, width, hdap in itertools.product((0, 1, 2), ((0, 0, 0), (1, 0, 0), (1, 1, 0), (1, 1, 1)), (0, 1), (-1, 0, 2), (0, 1)):
        ac, ax, be = features
        m = vm(elf, ['rdmngr_db_init_comPara'])
        row = 0x100000
        m.u.mem_write(row, bytes([0x55]) * 0x54)
        m.word(row, 0x31)
        m.handlers[SYM['apmngr_db_entry_get_by_id'][0]] = lambda: m.ret(0)
        def model():
            at = arg(m, 3)
            m.u.mem_write(at, bytes(0x114))
            m.word(at + 4, ac); m.word(at + 8, ax); m.word(at + 0x14, be)
            m.u.mem_write(at + 0x1e, (64).to_bytes(2, 'big'))
            m.word(at + 0x30, width & 0xffffffff)
            m.ret(0)
        m.handlers[SYM['apdb_get_radio_by_id'][0]] = model
        m.handlers[SYM['apdb_is_hdap_by_id'][0]] = lambda: m.ret(hdap)
        # Default power0 takes the original integer branch and
        # cannot call the floating-point helpers in these vectors.
        for name, at in [('__floatsidf', 0x407810), ('__muldf3', 0x407690), ('__divdf3', 0x407350), ('round', 0x407a20), ('__adddf3', 0x407ba0), ('__fixdfsi', 0x407c30)]:
            def unexpected(name=name):
                raise AssertionError(f'Unexpected floating point {name}')
            m.handlers[at] = unexpected
        m.u.reg_write(UC_MIPS_REG_A3, enabled)
        result = execute(m, 'rdmngr_db_init_comPara', 333, row, band)
        b = bytes(m.u.mem_read(row, 0x54))
        assert result == 0
        assert b[4] == band and b[0x44] == enabled
        mode = (12 if be else 10 if ax else 6) if band == 0 else (13 if be else 11 if ax else 9 if ac else 7) if band == 1 else 7
        effective_width = width if width >= 0 else 0 if hdap and band == 0 else 2
        assert b[5] == mode and b[6] == effective_width
        rows.append(dict(band=band, ac=ac, ax=ax, be=be, enabled=enabled, bandwidth=width, hdap=hdap, raw=b.hex()))
    return rows


def model_callbacks(elf):
    rows = []
    for hardware, count, reset_failure in itertools.product((0, 0x10000, 0x20003), (-1, 0, 2), (False, True)):
        m = vm(elf, ['rdmngr_api_for_ap_model_update'])
        entry = 0x100000
        m.word(entry + 0x40, 333); m.word(entry + 0x44, hardware)
        trace = []
        def lookup():
            assert m.arg(1) == entry + 0x218
            trace.append(['lookup', m.arg(0), m.word(m.arg(2))])
            m.ret(count)
        def reset():
            assert m.arg(0) == entry
            trace.append(['reset', m.arg(1), m.arg(2)])
            m.ret(-1 if reset_failure else 0)
        m.handlers[SYM['rdmngr_db_get_ap_radio_cnt'][0]] = lookup
        m.handlers[SYM['rdmngr_db_ap_model_update'][0]] = reset
        result = execute(m, 'rdmngr_api_for_ap_model_update', entry)
        assert trace == [['lookup', 333, hardware]] + ([['reset', count, 333]] if count >= 0 else [])
        assert result == (0xffffffff if count < 0 else 0)
        rows.append(dict(hardware=hardware, count=count, reset_failure=reset_failure, trace=trace, result=result))
    m = vm(elf, ['rdmngr_api_for_ap_model_update'])
    def unexpected():
        raise AssertionError('NULL model event called a DB callee')
    m.handlers[SYM['rdmngr_db_get_ap_radio_cnt'][0]] = unexpected
    m.handlers[SYM['rdmngr_db_ap_model_update'][0]] = unexpected
    result = execute(m, 'rdmngr_api_for_ap_model_update', 0)
    assert result == 0xffffffff
    rows.append(dict(null_entry=True, result=result))
    return rows


def main():
    path, digest = IMAGES['v4']
    elf = ELF32BE(ROOT / path, digest)
    names = ['rdmngr_api_for_ap_model_update', 'rdmngr_db_ap_model_update', 'rdmngr_db_init_comPara', 'rdmngr_init', 'apmngr_callback_register', 'main', 'uac_wservice_init', 'apmngr_callback_proc', 'rdmngr_packet_create']
    anchors = [dict(name=n, address=hex(SYM[n][0]), size=SYM[n][1], sha256=hashlib.sha256(elf.read(*SYM[n])).hexdigest()) for n in names]
    print(json.dumps(dict(scope=__doc__, binary_sha256=digest, anchors=anchors, reset_selection=reset_selection(elf), common_defaults=common_defaults(elf), model_callbacks=model_callbacks(elf)), indent=2))


if __name__ == '__main__':
    main()
