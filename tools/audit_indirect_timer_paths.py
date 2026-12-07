#!/usr/bin/env python3
"""Execute original timer factory -> worker -> wrappers -> hash -> visitors.

The factory, one work-thread iteration, wrappers, hash and visitors execute
original MIPS. Timer-wheel insertion, allocation/ID, one-row lists, libc
copy, clock and locks use synthetic callees. The tick thread is not run.
In particular
the foreach argument is NOT repaired or dereferenced by the test harness.
No firmware daemon, real heap layout or network endpoint is used.
"""
import hashlib
import json
from pathlib import Path

from capstone import Cs, CS_ARCH_MIPS, CS_MODE_MIPS32, CS_MODE_BIG_ENDIAN
from unicorn.mips_const import (UC_MIPS_REG_V1, UC_MIPS_REG_SP, UC_MIPS_REG_A3,
                               UC_MIPS_REG_T9, UC_MIPS_REG_RA)
from audit_four_round_paths import IMAGES, Machine
from audit_mobility_firmware import ELF32BE

ROOT = Path(__file__).resolve().parents[1]
CHAINS = [('ap', 0x66837c, 0x66894c, 120),
          ('radio', 0x66832c, 0x6688c4, 136),
          ('wlan', 0x6682dc, 0x66883c, 136)]


def execute(elf, scope, wrapper, visitor, size, heap_address, row_location):
    routines = [(0x5251d4, 1128), (0x524780, 580), (0x668af0, 24),
                (wrapper, 80), (0x408570, 16), (0x519244, 276), (visitor, size)]
    m = Machine(elf, routines)
    # Timer infrastructure is PIC and uses BAL as well as JAL. Keep its
    # factory and work thread original, with explicit external stubs.
    cs = Cs(CS_ARCH_MIPS, CS_MODE_MIPS32 | CS_MODE_BIG_ENDIAN)
    for address, length in routines:
        for ins in cs.disasm(elf.read(address, length), address):
            if ins.mnemonic in ('bal', 'jal'):
                target = int(ins.op_str, 16)
                if not any(a <= target < a + n for a, n in routines):
                    m.calls.add(target)
                    m.u.mem_write(target, bytes.fromhex('03e0000800000000'))
    m.u.mem_write(0x759000, elf.read(0x759000, 0x2000))  # PIC GOT, not service state
    # The on-disk GOT's unresolved libc strncpy slot is filled by ld.so on
    # the device. Supply only this explicit intrinsic in the isolated VM.
    m.word(0x761100 - 31348, 0x109000)
    m.calls.add(0x109000)
    m.u.mem_write(0x109000, bytes.fromhex('03e0000800000000'))
    def strncpy():
        raw = bytes(m.u.mem_read(m.arg(1), m.arg(2)))
        prefix = raw.split(b'\0', 1)[0]
        m.u.mem_write(m.arg(0), prefix + bytes(m.arg(2) - len(prefix)))
        m.ret(m.arg(0))
    m.handlers[0x109000] = strncpy
    table, node, row = 0x100000, 0x101000, 0x102000
    m.word(0x7cc8e0, table)
    m.word(table + 0x10, 1)
    m.word(table + 0x14, 1)
    m.word(table + 0x1c, 0x103000)
    m.word(node + 12, row)
    m.word(0x758ce4, 900)
    # The hash body calls these through JALR with a constant T9; the
    # generic harness only discovers direct JAL stubs automatically.
    for target in (0x51ade0, 0x51aec8, 0x407df0):
        m.calls.add(target)
        m.u.mem_write(target, bytes.fromhex('03e0000800000000'))
    timer, base = 0x110000, elf.u32(0x759468)
    work_pops, frees = [], []
    def first():
        if m.arg(0) == base + 0x53f4:
            if work_pops:
                m.u.emu_stop()  # one original work-thread iteration completed
            else:
                work_pops.append(timer)
                m.ret(timer)
        else:
            m.ret(node)
    m.handlers[0x51ade0] = first
    m.handlers[0x51aec8] = lambda: m.ret(0)
    m.handlers[0x407e70] = lambda: m.u.reg_write(UC_MIPS_REG_V1, 1000)
    m.handlers[0x519c20] = lambda: m.ret(0)
    m.handlers[0x524abc] = lambda: m.ret(timer)
    m.handlers[0x5242cc] = lambda: (m.ret(0), m.u.reg_write(UC_MIPS_REG_V1, 1000))
    m.handlers[0x407df0] = lambda: frees.append(m.arg(0))
    # The real timer arg is a heap pointer to AP1/radio2/WLAN1.
    m.u.mem_write(heap_address, bytes.fromhex('00010201'))
    m.u.mem_write(row + 8, bytes(row_location))
    m.u.mem_write(row + 12, bytes([3]))
    m.word(row + 0x40, 50)
    # _uac_timer_add(0,10000,wrapper,heap,free_cb,name,line): real factory
    # stores the callback and raw pointer. The real worker then dispatches it.
    m.word(0x1f0000 + 16, 0x668af0)
    m.word(0x1f0000 + 20, 0x104000)
    m.word(0x1f0000 + 24, 1)
    m.u.mem_write(0x104000, b'synthetic reset\0')
    m.u.reg_write(UC_MIPS_REG_T9, 0x5251d4)
    m.u.reg_write(UC_MIPS_REG_A3, heap_address)
    m.run(0x5251d4, 0, 10000, wrapper)
    assert m.word(timer + 0x60) == wrapper and m.word(timer + 0x68) == heap_address
    m.u.reg_write(UC_MIPS_REG_T9, 0x524780)
    m.u.reg_write(UC_MIPS_REG_SP, 0x1f0000)
    m.u.reg_write(UC_MIPS_REG_RA, 0x1ffff0)
    m.u.emu_start(0x524780, 0x1ffff0, count=10000)
    assert work_pops == [timer] and frees == [heap_address]
    assert m.u.mem_read(timer + 0x54, 1)[0] == 0
    return m.word(row + 0x40), m.u.mem_read(row + 12, 1)[0]


def signed_tdcp_ids(elf):
    address, size = 0x50b3a8, 1560
    m = Machine(elf, [(address, size)])
    captured = []
    m.u.mem_write(0x100000, b'{}\0')
    m.handlers[0x407b90] = lambda: m.ret(2)
    m.handlers[0x587ec4] = lambda: m.ret(0x104000)
    m.handlers[0x588488] = lambda: m.ret(0x105000)
    m.handlers[0x408450] = lambda: m.ret(0x106000)
    m.handlers[0x4073c0] = lambda: m.u.mem_write(m.arg(0), bytes(m.arg(2)))
    m.handlers[0x407230] = lambda: m.u.mem_write(m.arg(0), bytes(m.u.mem_read(m.arg(1), m.arg(2))))
    def add():
        sp = m.u.reg_read(UC_MIPS_REG_SP)
        assert m.word(sp + 16) == 0x83
        captured.append(m.word(m.word(sp + 20)))
        m.ret(0)
    m.handlers[0x5886f8] = add
    vectors = []
    for previous, expected in ((0, 1), (1, 2), (0x7ffffffe, 0x7fffffff),
                               (0x7fffffff, 1), (0x80000000, 1),
                               (0xfffffffe, 1), (0xffffffff, 1)):
        m.word(0x76898c, previous)
        m.u.reg_write(UC_MIPS_REG_A3, 0)  # optional request-id output pointer
        result = m.run(address, 0, 0x101000, 0x100000)
        assert m.word(0x76898c) == captured[-1] == result == expected
        vectors.append(dict(previous=hex(previous), next_id=result))
    return dict(address=hex(address), size=size, vectors=vectors,
                sha256=hashlib.sha256(elf.read(address, size)).hexdigest())


if __name__ == '__main__':
    path, sha = IMAGES['v4']
    elf = ELF32BE(ROOT / path, sha)
    vectors = []
    for scope, wrapper, visitor, size in CHAINS:
        for heap in (0x120104, 0x130208, 0x14030c):
            pointer_bytes = heap.to_bytes(4, 'big')
            for location, expected, label in [(bytes.fromhex('00010201'), (50, 3), 'intended_target_not_reset'),
                                               (pointer_bytes, (1905, 8), 'pointer_bits_target_reset')]:
                got = execute(elf, scope, wrapper, visitor, size, heap, location)
                assert got == expected, (scope, hex(heap), label, got)
                vectors.append(dict(scope=scope, heap=hex(heap), row_location=location.hex(),
                                    expiry=got[0], flags=got[1], result=label))
    sources = [(0x5251d4, 1128), (0x524780, 580), (0x668af0, 24), (0x408570, 16), (0x519244, 276)]
    for _, wrapper, visitor, size in CHAINS:
        sources.extend([(wrapper, 80), (visitor, size)])
    ids = signed_tdcp_ids(elf)
    print(json.dumps(dict(scope=__doc__, firmware_sha256=sha, vectors=vectors,
                         vector_count=len(vectors),
                         total_vector_count=len(vectors) + len(ids['vectors']),
                         timer_factory_and_worker_executed=True,
                         signed_tdcp_ids=ids,
                         finding='async wrapper passes &heap_pointer, visitor reads pointer bytes as AP/radio/WLAN; isolated visitor tests do not establish full-path equivalence',
                         sources=[dict(address=hex(a), size=n, sha256=hashlib.sha256(elf.read(a, n)).hexdigest()) for a, n in sources]), indent=2))
