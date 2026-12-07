#!/usr/bin/env python3
"""Execute original V4 CAP/model WLAN listeners with explicit callee substitutes.

Original instructions own role/CAP gates, callback arguments, error handling
and checksum bitmap. Allocation, WLAN copying, checksum generation and debug
are stubs. Model event emission and the full Join/driver chain are not run.
"""
import hashlib
import json
from pathlib import Path

from audit_hdap_paths import SYM, execute, vm
from audit_four_round_paths import IMAGES
from audit_mesh_paths import arg
from audit_mobility_firmware import ELF32BE

ROOT = Path(__file__).resolve().parents[1]


def callbacks(elf):
    rows = []
    for name in ('_uac_wserv_ap_cap_change_cb', '_uac_wserv_ap_model_update_cb'):
        for role in range(9):
            for cap in (-1, 0, 2):
                for fault in ('none', 'allocation', 'sync'):
                    m = vm(elf, [name])
                    entry, bitmap = 0x100000, 0x110000
                    m.u.mem_write(entry + 0x10, (17).to_bytes(2, 'big'))
                    m.word(entry + 0x14, role)
                    m.u.mem_write(entry + 0x18, (cap & 65535).to_bytes(2, 'big'))
                    trace = []
                    m.handlers[SYM['apmngr_db_get_ap_max'][0]] = lambda: m.ret(64)
                    m.handlers[0x4082a0] = lambda: (trace.append(['allocate', m.arg(0), m.arg(1)]), m.ret(0 if fault == 'allocation' else bitmap))
                    def sync():
                        trace.append(['sync', *[arg(m, i) for i in range(6)]])
                        m.ret(-1 if fault == 'sync' else 0)
                    m.handlers[SYM['wserv_db_ap_sync_bind_list'][0]] = sync
                    m.handlers[SYM['_uac_wserv_update_aps_md5'][0]] = lambda: (trace.append(['checksum', m.word(m.arg(0)), m.arg(1)]), m.ret(0))
                    m.handlers[0x407df0] = lambda: (trace.append(['free', m.arg(0)]), m.ret(0))
                    result = execute(m, name, 1, entry) if name.endswith('cap_change_cb') else execute(m, name, entry)
                    eligible = role in (4, 5, 6, 8) and cap != -1
                    expected = []
                    if eligible:
                        expected.append(['allocate', 2, 4])
                        if fault != 'allocation':
                            expected.extend([
                                ['sync', cap, 17, SYM['_uac_wserv_add_cb'][0], SYM['_uac_wserv_del_cb'][0], 0, 0],
                                ['checksum', 1 << 17, 1], ['free', bitmap]])
                    assert trace == expected, (name, role, cap, fault, trace)
                    assert result == (0xffffffff if eligible and fault == 'allocation' else 0)
                    rows.append(dict(listener=name, role=role, cap=cap, fault=fault, copy=eligible and fault != 'allocation', result=result, trace=trace))
        m = vm(elf, [name])
        for target in (0x4082a0, 0x407df0, SYM['wserv_db_ap_sync_bind_list'][0], SYM['apmngr_db_get_ap_max'][0], SYM['_uac_wserv_update_aps_md5'][0]):
            def unexpected(target=target):
                raise AssertionError(f'NULL entry called {target:#x}')
            m.handlers[target] = unexpected
        result = execute(m, name, 1, 0) if name.endswith('cap_change_cb') else execute(m, name, 0)
        assert result == 0xffffffff
        rows.append(dict(listener=name, null_entry=True, result=result))
    return rows


def cap_updates(elf):
    rows = []
    for old in (-1, 0, 2):
        for new in (-1, 0, 2):
            for fault in ('none', 'lookup', 'write'):
                m = vm(elf, ['apmngr_ap_capid_update'])
                trace = []
                for name, value in [('apmngr_db_get_ap_max', 64), ('apmngr_db_get_template_max', 4), ('apmngr_db_get_sensor_max', 2)]:
                    m.handlers[SYM[name][0]] = lambda value=value: m.ret(value)
                def lookup():
                    trace.append(['lookup', m.arg(0)])
                    m.u.mem_write(m.arg(1) + 0x18, (old & 65535).to_bytes(2, 'big'))
                    m.ret(-1 if fault == 'lookup' else 0)
                m.handlers[SYM['apmngr_db_entry_get_by_id'][0]] = lookup
                def write():
                    trace.append(['write', m.arg(0), m.arg(1) & 65535])
                    m.ret(-1 if fault == 'write' else 0)
                m.handlers[SYM['apmngr_db_ap_capid_update'][0]] = write
                for name, tag in [('apmngr_db_sync_ap_capid', 'sync'), ('apmngr_db_datasync_ap_capid', 'datasync')]:
                    m.handlers[SYM[name][0]] = lambda tag=tag: (trace.append([tag, m.arg(0), m.arg(1) & 65535]), m.ret(0))
                def notify():
                    at = m.arg(1)
                    trace.append(['event', m.arg(0), int.from_bytes(m.u.mem_read(at, 2), 'big'), int.from_bytes(m.u.mem_read(at + 0x20, 2), 'big')])
                    m.ret(0)
                m.handlers[SYM['apmngr_evt_notify'][0]] = notify
                result = execute(m, 'apmngr_ap_capid_update', 17, new & 65535)
                expected = [['lookup', 17]]
                emitted = fault == 'none' and old != new
                if fault != 'lookup' and old != new:
                    expected.append(['write', 17, new & 65535])
                    if fault != 'write':
                        expected.extend([['sync', 17, new & 65535], ['datasync', 17, new & 65535], ['event', 9, old & 65535, new & 65535]])
                assert trace == expected, (old, new, fault, trace, expected)
                failed = fault == 'lookup' or fault == 'write' and old != new
                assert result == (0xffffffff if failed else 0)
                rows.append(dict(old=old, new=new, fault=fault, event=emitted, result=result, trace=trace))
    return rows


def main():
    path, digest = IMAGES['v4']
    elf = ELF32BE(ROOT / path, digest)
    names = ['_uac_wserv_ap_cap_change_cb', '_uac_wserv_ap_model_update_cb', 'apmngr_ap_capid_update', '_apmngr_pkt_join_req_listen', 'uac_wservice_init']
    anchors = [dict(name=n, address=hex(SYM[n][0]), size=SYM[n][1], sha256=hashlib.sha256(elf.read(*SYM[n])).hexdigest()) for n in names]
    print(json.dumps(dict(scope=__doc__, binary_sha256=digest, anchors=anchors, callbacks=callbacks(elf), cap_updates=cap_updates(elf)), indent=2))


if __name__ == '__main__':
    main()
