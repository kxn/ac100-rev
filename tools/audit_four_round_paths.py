#!/usr/bin/env python3
"""Execute pinned original MIPS readiness, sweep and failed-retry branches.

Only the named routines and sweep visitors execute original instructions.
Clock, allocation/container, lock, timer and network callees are synthetic.
No service, real key, controller socket or AP is used.
"""
import hashlib
import json
from pathlib import Path
import struct

from capstone import Cs, CS_ARCH_MIPS, CS_MODE_MIPS32, CS_MODE_BIG_ENDIAN
from unicorn import Uc, UC_ARCH_MIPS, UC_MODE_MIPS32, UC_MODE_BIG_ENDIAN, UC_HOOK_CODE
from unicorn.mips_const import (UC_MIPS_REG_A0, UC_MIPS_REG_A1, UC_MIPS_REG_A2,
                               UC_MIPS_REG_V0, UC_MIPS_REG_V1, UC_MIPS_REG_PC,
                               UC_MIPS_REG_RA, UC_MIPS_REG_SP)
from audit_mobility_firmware import ELF32BE

ROOT = Path(__file__).resolve().parents[1]
IMAGES = {
    "v4": ("firmware/usr/sbin/uac", "ddc30fd8aa14e206eaa119e403a4ada64584bef84020c825b8c579bfa4153c68"),
    "v6": (".local/ac100/rootfs/usr/sbin/uac", "b12d1584fcafda2a71aa9038b41b7e1c5b893b350f3e6edf5105e445d024a912"),
}
ROUTINES = {
    "v4": [(0x66cb40, 220), (0x66d4d0, 164), (0x480eec, 252), (0x480d9c, 84),
           (0x6689c4, 252), (0x668cb8, 48), (0x591828, 700)],
    "v6": [(0x7adca8, 228), (0x7ae6b8, 172)],
}


class Machine:
    def __init__(self, elf, routines):
        self.u = Uc(UC_ARCH_MIPS, UC_MODE_MIPS32 | UC_MODE_BIG_ENDIAN)
        self.u.mem_map(0x400000, 0x600000)
        self.u.mem_map(0x100000, 0x100000)
        self.ranges = routines
        self.calls = set()
        cs = Cs(CS_ARCH_MIPS, CS_MODE_MIPS32 | CS_MODE_BIG_ENDIAN)
        for address, size in routines:
            code = elf.read(address, size)
            self.u.mem_write(address, code)
            self.calls.update(int(i.op_str, 16) for i in cs.disasm(code, address) if i.mnemonic == 'jal')
        for target in self.calls:
            if not any(a <= target < a + n for a, n in routines):
                self.u.mem_write(target, bytes.fromhex('03e0000800000000'))
        self.handlers = {}
        self.u.hook_add(UC_HOOK_CODE, self.hook)

    def hook(self, u, pc, size, data):
        if any(a <= pc < a + n for a, n in self.ranges):
            return
        if pc in self.handlers:
            self.handlers[pc]()
        elif pc in self.calls:
            self.ret(0)
        elif not any(t <= pc < t + 8 for t in self.calls):
            raise AssertionError(f"Unreviewed original path {pc:#x}")

    def arg(self, n):
        return self.u.reg_read([UC_MIPS_REG_A0, UC_MIPS_REG_A1, UC_MIPS_REG_A2][n])

    def ret(self, v):
        self.u.reg_write(UC_MIPS_REG_V0, v & 0xffffffff)

    def word(self, a, v=None):
        if v is not None:
            self.u.mem_write(a, struct.pack('>I', v))
        return struct.unpack('>I', self.u.mem_read(a, 4))[0]

    def run(self, address, *args):
        for reg, value in zip((UC_MIPS_REG_A0, UC_MIPS_REG_A1, UC_MIPS_REG_A2), args):
            self.u.reg_write(reg, value)
        self.u.reg_write(UC_MIPS_REG_RA, 0x1ffff0)
        self.u.reg_write(UC_MIPS_REG_SP, 0x1f0000)
        self.u.emu_start(address, 0x1ffff0, count=10000)
        assert self.u.reg_read(UC_MIPS_REG_PC) == 0x1ffff0
        return self.u.reg_read(UC_MIPS_REG_V0)


def readiness(elf, version):
    get, leave = ROUTINES[version][:2]
    flag_offset, lookup, copy, clock, period = ((12, 0x407fa0, 0x407230, 0x407e70, 0x758ce4)
        if version == 'v4' else (13, 0x40cf00, 0x8b92e0, 0x40d060, 0x8f5630))
    m = Machine(elf, [get, leave])
    row, mac, out = 0x100000, 0x101000, 0x102000
    m.handlers[lookup] = lambda: m.ret(row)
    def memcpy():
        m.u.mem_write(m.arg(0), bytes(m.u.mem_read(m.arg(1), m.arg(2))))
        m.ret(m.arg(0))
    m.handlers[copy] = memcpy
    m.handlers[clock] = lambda: m.u.reg_write(UC_MIPS_REG_V1, 100)
    m.word(period, 900)
    count = 0
    for flags in range(256):
        m.u.mem_write(row + flag_offset, bytes([flags]))
        for raw in (0, 1):
            result = m.run(get[0], mac, out, raw)
            assert result == (0 if raw == 1 or flags & 2 else 1), (version, flags, raw, result)
            count += 1
        assert m.run(leave[0], mac) == 0
        assert m.word(row + 0x40) == 1005
        assert m.u.mem_read(row + flag_offset, 1)[0] == (flags & 0xfc | 8)
        count += 1
    return count


def sweeps(elf, pmk):
    handler, visitor = ROUTINES['v4'][2:4] if pmk else ROUTINES['v4'][4:6]
    m = Machine(elf, [handler, visitor])
    row = 0x100000
    removed, times, rearmed = [], [], []
    free = 0x480cfc if pmk else 0x668d88
    # Resolve the visitor's free target directly from the original call/jump.
    cs = Cs(CS_ARCH_MIPS, CS_MODE_MIPS32 | CS_MODE_BIG_ENDIAN)
    free_targets = [int(i.op_str, 16) for i in cs.disasm(elf.read(*visitor), visitor[0])
                    if i.mnemonic in ('j', 'jal') and int(i.op_str, 16) != visitor[0]]
    assert len(free_targets) == 1, free_targets
    free = free_targets[0]
    m.calls.add(free)
    m.u.mem_write(free, bytes.fromhex('03e0000800000000'))
    m.handlers[free] = lambda: removed.append(m.arg(0))
    def foreach():
        target, clock_ptr = m.arg(1), m.arg(2)
        assert target == visitor[0]
        times.append(m.word(clock_ptr))
        m.u.reg_write(UC_MIPS_REG_A0, row)
        m.u.reg_write(UC_MIPS_REG_A1, clock_ptr)
        m.u.reg_write(UC_MIPS_REG_PC, target)
    m.handlers[0x408570] = foreach
    m.handlers[0x408340] = lambda: (rearmed.append(m.arg(0)), m.ret(1))
    if pmk:
        m.word(0x767548, 0x103000)
        m.word(0x103000, 1)
    count = 0
    for now in (59, 60, 75, 905, 910, 1001):
        m.handlers[0x407e70] = lambda: m.u.reg_write(UC_MIPS_REG_V1, now)
        for expiry in (0, now - 1, now, now + 1):
            removed.clear()
            m.word(row + (0x48 if pmk else 0x40), expiry)
            m.run(handler[0])
            assert bool(removed) == (expiry != 0 and expiry <= now), (pmk, now, expiry)
            assert times[-1] == now and rearmed[-1] == 60
            count += 1
    return count


def failed_retry(elf):
    m = Machine(elf, [ROUTINES['v4'][6]])
    session, node, pkt, acdata = 0x100000, 0x101000, 0x102000, 0x103000
    m.word(session + 12, acdata)
    m.word(node + 16, pkt)
    m.word(session + 0xd0, 30)
    m.handlers[0x4081b0] = lambda: m.ret(node)
    m.handlers[0x590590] = lambda: m.ret(1)
    rearmed, events, sends = [], [], []
    def timer():
        rearmed.append(m.arg(1))
        m.ret(123)
    def event():
        events.append((m.word(m.arg(1)), m.word(m.arg(1) + 4)))
        m.ret(0)
    m.handlers[0x59bff0] = timer
    m.handlers[0x59d3e8] = event
    count = 0
    for mode in (1, 2, 3, 4):
        m.word(pkt, mode)
        for retry in (0, 1, 2):
            for failure in (False, True):
                rearmed.clear(); events.clear(); sends.clear()
                m.u.mem_write(session + 0xf4, struct.pack('>HBB', 3, retry, 2))
                def send():
                    sends.append(True)
                    m.ret(-1 if failure else 0)
                m.handlers[0x59157c] = send
                m.run(0x591828, session)
                if retry < 2:
                    assert sends == [True] and not events
                    assert rearmed == [6 if mode < 3 else 3], (mode, failure, rearmed)
                else:
                    assert not sends and not rearmed and events == [(5, 10)]
                count += 1
    return count


if __name__ == '__main__':
    images = {v: ELF32BE(ROOT / p, sha) for v, (p, sha) in IMAGES.items()}
    counts = {f"{v}_ready_and_leave": readiness(e, v) for v, e in images.items()}
    counts.update(pmk_actual_clock=sweeps(images['v4'], True),
                  statistics_actual_clock=sweeps(images['v4'], False),
                  retry_write_failure=failed_retry(images['v4']))
    print(json.dumps({"scope": __doc__, "counts": counts, "vectors": sum(counts.values()),
        "sources": [{"version": v, "binary_sha256": IMAGES[v][1], "address": hex(a), "size": n,
                     "sha256": hashlib.sha256(images[v].read(a, n)).hexdigest()}
                    for v, routines in ROUTINES.items() for a, n in routines]}, indent=2))
