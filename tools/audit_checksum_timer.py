#!/usr/bin/env python3
"""Execute the V4 MD5 timer arm/rearm and expiry paths.

Original wrapper, DB timer-start/time-set and default getters execute. The
original uac_time_secs also selects CLOCK_MONOTONIC or the time(NULL) fallback
with explicit syscall substitutes. Lookup,
clock, allocator, OS timer add/remove, checksum packet submission and timer-stop
are explicit substitutes. Captures the queued digest snapshot, strict maximum
boundary and the DB wrapper's treatment of lower-level timer-add failure.
No worker clock, actual timer service, network or AP executes.
"""
import hashlib
import itertools
import json
from pathlib import Path

from unicorn.mips_const import UC_MIPS_REG_V1, UC_MIPS_REG_T9
from audit_four_round_paths import IMAGES
from audit_hdap_paths import SYM, vm, execute
from audit_mesh_paths import arg
from audit_mobility_firmware import ELF32BE
from audit_native_config_checksum import OBJECTS

ROOT = Path(__file__).resolve().parents[1]
START = 'apmngr_entry_timer_start'
EXPIRE = '_apmngr_ap_entry_timer_send_md5_handler'
NAMES = [START, EXPIRE, 'apmngr_db_ap_entry_timer_start', 'apmngr_db_ap_entry_timer_time_set',
         'apmngr_db_timer_md5_send_interval_default_get', 'apmngr_db_timer_md5_send_interval_gap_get', 'apmngr_db_timer_md5_send_interval_max_get']


def clock_rows(elf):
    rows = []
    for seconds, failure in itertools.product((0, 100, 0xffffffff), (False, True)):
        m = vm(elf, ['uac_time_secs'])
        trace = []
        # Reviewed PIC GOT imports: clock_gettime and time. The original
        # routine selects CLOCK_MONOTONIC(1) and its failure fallback.
        m.word(0x7598a0, 0x180000)
        m.word(0x759698, 0x180010)
        def clock():
            assert m.arg(0) == 1
            trace.append(['clock_gettime', 1])
            m.word(m.arg(1), seconds)
            m.word(m.arg(1) + 4, 123456)
            m.ret(-1 if failure else 0)
        def wall():
            assert m.arg(0) == 0
            trace.append(['time_null'])
            m.ret(1700000000)
        m.handlers[0x180000], m.handlers[0x180010] = clock, wall
        m.u.reg_write(UC_MIPS_REG_T9, SYM['uac_time_secs'][0])
        execute(m, 'uac_time_secs')
        result = m.u.reg_read(UC_MIPS_REG_V1)
        assert result == (1700000000 if failure else seconds)
        assert trace == [['clock_gettime', 1]] + ([['time_null']] if failure else [])
        rows.append(dict(monotonic_seconds=seconds, clock_error=failure, result=result, trace=trace))
    return rows


def vector(elf, previous, now, fault, expiry=False):
    m = vm(elf, NAMES)
    table, at, payload = 0x110000, 0x110000 + 3 * 728, 0x120000
    trace = []
    digest = bytes.fromhex('00112233445566778899aabbccddeeff')
    for name, value in [('apmngr_ap_num_max', 16), ('apmngr_template_num_max', 4), ('apmngr_sensor_num_max', 2), ('g_apmngr_entry_array', table)]:
        m.word(OBJECTS[name], value)
    m.word(at + 0x1c, 1)
    m.word(at + 0x38, previous)
    m.word(at + 0x30, 99)
    m.u.mem_write(at + 0x29a, digest)
    for name in ['g_apmngr_timer_md5_send_interval_default', 'g_apmngr_timer_md5_send_interval_gap', 'g_apmngr_timer_md5_send_interval_max']:
        m.u.mem_write(OBJECTS[name], elf.read(OBJECTS[name], 2))
    m.u.mem_write(payload, b'\0\3' + digest)
    m.handlers[0x407e70] = lambda: (m.ret(0), m.u.reg_write(UC_MIPS_REG_V1, now))

    def lookup():
        m.u.mem_write(m.arg(1), bytes(m.u.mem_read(at, 728)))
        m.ret(-1 if fault == 'lookup' else 0)

    m.handlers[SYM['apmngr_db_entry_get_by_id'][0]] = lookup
    m.handlers[0x408450] = lambda: m.ret(0 if fault == 'allocate' else payload)
    m.handlers[0x407df0] = lambda: (trace.append(['free_payload']), m.ret(0))
    m.handlers[0x407f20] = lambda: (trace.append(['remove_os_timer', m.arg(0)]), m.ret(0))

    def add():
        ptr = arg(m, 3)
        assert m.arg(1) == 0 and m.arg(2) == SYM[EXPIRE][0]
        assert bytes(m.u.mem_read(ptr, 18)) == b'\0\3' + digest
        trace.append(['add_os_timer', m.arg(0), bytes(m.u.mem_read(ptr + 2, 16)).hex()])
        m.ret(-1 if fault == 'timer_add' else 101)

    m.handlers[0x407ff0] = add

    def send():
        assert m.arg(0) == 3
        trace.append(['send', bytes(m.u.mem_read(m.arg(1), 16)).hex()])
        m.ret(-1 if fault == 'send' else 0)

    m.handlers[SYM['apmngr_pkt_checksum_pkt_send_by_id'][0]] = send
    m.handlers[SYM['apmngr_db_ap_entry_timer_stop'][0]] = lambda: (trace.append(['stop_db_timer', m.arg(0), m.arg(1)]), m.word(at + 0x30, 0xffffffff), m.ret(0))
    result = execute(m, EXPIRE, payload) if expiry else execute(m, START, 3, 1, 10)
    force = previous != 0 and ((now - previous) & 0xffffffff) > 60
    if expiry or force and fault != 'lookup':
        assert trace == [['send', digest.hex()], ['stop_db_timer', 3, 1]], trace
        assert m.word(at + 0x38) == 0
    elif fault != 'lookup':
        assert m.word(at + 0x38) == (previous or now)
        if fault == 'allocate':
            assert trace == [] and result == 0xffffffff
        else:
            assert trace == [['remove_os_timer', 99], ['add_os_timer', 10 if previous == 0 else 13, digest.hex()]], trace
            # The DB timer-start API reports success even if OS add returns -1.
            assert result == 0 and m.word(at + 0x30) == (0xffffffff if fault == 'timer_add' else 101)
    else:
        assert result == 0xffffffff and trace == []
    return dict(previous=previous, now=now, fault=fault, expiry=expiry, result=result,
                trace=trace, first_update=m.word(at + 0x38), timer_id=m.word(at + 0x30))


def main():
    path, digest = IMAGES['v4']
    elf = ELF32BE(ROOT / path, digest)
    defaults = [int.from_bytes(elf.read(OBJECTS[n], 2), 'big') for n in ['g_apmngr_timer_md5_send_interval_default', 'g_apmngr_timer_md5_send_interval_gap', 'g_apmngr_timer_md5_send_interval_max']]
    assert defaults == [10, 3, 60]
    rows = [vector(elf, first, now, fault) for (first, now), fault in itertools.product([(0, 100), (100, 105), (100, 160), (100, 161), (0xfffffff0, 32), (0xfffffff0, 80)], ['none', 'lookup', 'allocate', 'timer_add', 'send'])]
    rows += [vector(elf, 100, 113, fault, True) for fault in ('none', 'send')]
    anchors = [dict(name=n, address=hex(SYM[n][0]), size=SYM[n][1], sha256=hashlib.sha256(elf.read(*SYM[n])).hexdigest()) for n in NAMES + ['uac_time_secs']]
    print(json.dumps(dict(scope=__doc__, binary_sha256=digest, defaults=defaults, anchors=anchors, rows=rows, clock_rows=clock_rows(elf)), indent=2))


if __name__ == '__main__':
    main()
