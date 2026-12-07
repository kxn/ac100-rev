#!/usr/bin/env python3
"""Execute original V4 registration, linked lists, dispatch and unregister.

Registration comparison, insertion, traversal and dispatch are original MIPS,
including jump trampolines; allocation/free, child routing, Join result
allocation and callback bodies are synthetic. The separate original worker
branch vectors use synthetic work-list, clock, lock, wheel and ID helpers.
Main's direct initializer order is checked statically, not executed. No firmware
service or socket is started, and Python sorting never replaces list insertion.
"""
import hashlib
import itertools
import json
from pathlib import Path

from capstone import Cs, CS_ARCH_MIPS, CS_MODE_MIPS32, CS_MODE_BIG_ENDIAN
from unicorn.mips_const import UC_MIPS_REG_T9, UC_MIPS_REG_SP, UC_MIPS_REG_RA, UC_MIPS_REG_V1
from audit_four_round_paths import IMAGES, Machine
from audit_mobility_firmware import ELF32BE

ROOT = Path(__file__).resolve().parents[1]
ROUTINES = [(0x599c78, 268), (0x599eec, 296), (0x599368, 392),
            (0x598998, 188), (0x599b88, 88), (0x59a0c8, 44),
            (0x599be0, 152), (0x59a014, 180),
            (0x51ad90, 80), (0x51ade0, 116), (0x51aec8, 120),
            (0x51b02c, 116), (0x51b0a0, 120), (0x51b190, 120),
            (0x4081b0, 16), (0x408680, 16), (0x4086b0, 16),
            (0x408170, 16), (0x408500, 16)]


def execute(elf, priorities, entity, failure, unregister):
    m = Machine(elf, ROUTINES)
    manager, request, basic, response = 0x100000, 0x101000, 0x102000, 0x103000
    m.word((0x7c59c0 + 4) if entity else (0x7c59d8 + 8 * 4), manager)
    m.run(0x51ad90, manager + 4)
    m.word(request + 16, 9)
    allocated, freed, called = [], [], []
    def alloc():
        pointer = 0x110000 + len(allocated) * 32
        allocated.append(pointer)
        m.ret(pointer)
    m.handlers[0x408450] = alloc
    m.handlers[0x407df0] = lambda: freed.append(m.arg(0))
    register = 0x599eec if entity else 0x599c78
    dispatch = 0x598998 if entity else 0x599368
    for index, priority in enumerate(priorities):
        callback = 0x180000 + index * 16
        m.calls.add(callback)
        m.u.mem_write(callback, bytes.fromhex('03e0000800000000'))
        def invoke(index=index):
            called.append(index)
            assert m.arg(0) == (basic if entity else request)
            m.ret(0xffffffff if failure else 0)
        m.handlers[callback] = invoke
        assert m.run(register, 1 if entity else 9, priority, callback) == 0
    expected = sorted(range(len(priorities)), key=lambda i: -priorities[i])
    if unregister:
        index = expected[len(expected) // 2]
        address = 0x59a014 if entity else 0x599be0
        for _ in range(2):
            assert m.run(address, 1 if entity else 9, priorities[index], 0x180000 + index * 16) == 0
        assert freed == [allocated[index]], freed
        expected.remove(index)
    # A3 is irrelevant to message dispatch; entity callback's optional third
    # payload is left zero. The original dispatcher ignores callback returns.
    m.run(dispatch, 1 if entity else request, basic, response)
    assert called == expected, (priorities, entity, called, expected)
    return dict(priorities=list(priorities), entity=entity,
                callbacks_return_failure=failure, unregister_twice=unregister,
                callback_indices=called, observed_priorities=[priorities[i] for i in called])


def worker_lifecycle(elf, flags, action):
    address, size = 0x524780, 580
    m = Machine(elf, [(address, size)])
    cs = Cs(CS_ARCH_MIPS, CS_MODE_MIPS32 | CS_MODE_BIG_ENDIAN)
    for ins in cs.disasm(elf.read(address, size), address):
        if ins.mnemonic in ('bal', 'jal'):
            target = int(ins.op_str, 16)
            m.calls.add(target)
            m.u.mem_write(target, bytes.fromhex('03e0000800000000'))
    m.u.mem_write(0x759000, elf.read(0x759000, 0x2000))
    timer, argument, base = 0x110000, 0x120000, elf.u32(0x759468)
    m.word(base + 0x3be0, 42)
    m.word(timer + 0x58, 20)
    m.word(timer + 0x60, 0x180000)
    m.word(timer + 0x64, 0x180010)
    m.word(timer + 0x68, argument)
    m.u.mem_write(timer + 0x54, bytes([flags]))
    trace, popped = [], []
    def pop():
        if popped:
            m.u.emu_stop()
        else:
            popped.append(timer)
            m.ret(timer)
    m.handlers[0x51ade0] = pop
    m.handlers[0x5242cc] = lambda: (m.ret(0), m.u.reg_write(UC_MIPS_REG_V1, 100))
    def callback():
        assert m.arg(0) == argument
        trace.append('callback')
        if action == 'cancel':
            m.u.mem_write(timer + 0x54, bytes([flags | 8]))
        elif action == 'restart':
            m.u.mem_write(timer + 0x54, bytes([flags | 16]))
    def free():
        assert m.arg(0) == argument
        trace.append('free')
    for target, handler in [(0x180000, callback), (0x180010, free)]:
        m.calls.add(target)
        m.u.mem_write(target, bytes.fromhex('03e0000800000000'))
        m.handlers[target] = handler
    m.handlers[0x524620] = lambda: trace.append('rearm')
    m.handlers[0x519c9c] = lambda: trace.append('release_id')
    m.u.reg_write(UC_MIPS_REG_T9, address)
    m.u.reg_write(UC_MIPS_REG_SP, 0x1f0000)
    m.u.reg_write(UC_MIPS_REG_RA, 0x1ffff0)
    m.u.emu_start(address, 0x1ffff0, count=10000)
    called = flags & 8 == 0
    final_input = (flags | {'cancel': 8, 'restart': 16}.get(action, 0)) if called else flags
    rearm = final_input & 8 == 0 and final_input & 18 != 0
    expected = (['callback'] if called else []) + (['rearm'] if rearm else ['release_id', 'free'])
    assert trace == expected, (flags, action, trace, expected)
    assert m.u.mem_read(timer + 0x54, 1)[0] == ((3 if final_input & 2 else 1) if rearm else 0)
    if rearm:
        assert m.word(timer + 0x5c) == 62
    return dict(flags=flags, action=action, trace=trace, rearmed_from_current_tick=rearm)


def main():
    path, sha = IMAGES['v4']
    elf = ELF32BE(ROOT / path, sha)
    inputs = list(itertools.permutations((80, 90, 100)))
    inputs += [(120, 100, 120, 256, 1, 80), (0, 65535, 256, 65535, 1)]
    vectors = [execute(elf, p, entity, failure, unregister)
               for p in inputs for entity in (False, True)
               for failure in (False, True) for unregister in (False, True)]
    worker_vectors = [worker_lifecycle(elf, flags, action)
                      for flags in (0, 2, 8, 10, 16, 18, 24, 26)
                      for action in ('unchanged', 'cancel', 'restart')]
    cs = Cs(CS_ARCH_MIPS, CS_MODE_MIPS32 | CS_MODE_BIG_ENDIAN)
    # Initialization order is source evidence, not execution of main: main
    # starts platform/cloud services and must not run in this isolated check.
    calls = [int(i.op_str, 16) for i in cs.disasm(elf.read(0x40a2c0, 3396), 0x40a2c0) if i.mnemonic == 'jal']
    # Resolve initializer addresses from the pinned symbol list, avoiding
    # decompiler naming or a guessed table for the main-order assertion.
    symbols = {}
    for line in (ROOT / 'firmware/usr/sbin/uac_symbol_fun').read_text().splitlines():
        fields = line.split()
        if len(fields) == 4:
            symbols[fields[3]] = int(fields[0], 16)
    names = ['apmngr_init', 'multi_link_init', 'uac_rdmngr_init', 'uac_wstation_init', 'wsta_roam_init']
    init_order = [dict(name=name, address=hex(symbols[name]), call_index=calls.index(symbols[name])) for name in names]
    assert [i['call_index'] for i in init_order] == sorted(i['call_index'] for i in init_order)
    print(json.dumps(dict(scope=__doc__, firmware_sha256=sha,
                          finding='descending unsigned16 priority, stable ties, no short circuit on callback failure',
                          vector_count=len(vectors), vectors=vectors,
                          worker_vectors=worker_vectors, total_vector_count=len(vectors)+len(worker_vectors),
                          original_main_call_order=init_order, original_main_executed=False,
                          sources=[dict(address=hex(a), size=n, sha256=hashlib.sha256(elf.read(a, n)).hexdigest()) for a, n in ROUTINES + [(0x524780,580),(0x40a2c0,3396)]]), indent=2))


if __name__ == '__main__':
    main()
