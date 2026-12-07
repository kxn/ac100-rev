#!/usr/bin/env python3
"""Execute original PMK association, RSSI validation and station idle callbacks.

Reviewed branches are original MIPS code. DB/service, clock, allocation and
list callees use local synthetic facts; this does not execute the underlying
container implementations. No firmware service, socket, AP or real keys are used.
"""
import hashlib
import json
from pathlib import Path
import struct

from capstone import Cs, CS_ARCH_MIPS, CS_MODE_MIPS32, CS_MODE_BIG_ENDIAN
from unicorn import Uc, UC_ARCH_MIPS, UC_MODE_MIPS32, UC_MODE_BIG_ENDIAN, UC_HOOK_CODE
from unicorn.mips_const import (UC_MIPS_REG_A0, UC_MIPS_REG_A1, UC_MIPS_REG_A2,
                               UC_MIPS_REG_V0, UC_MIPS_REG_V1, UC_MIPS_REG_PC, UC_MIPS_REG_RA, UC_MIPS_REG_SP)
from audit_mobility_firmware import ELF32BE

ROOT = Path(__file__).resolve().parents[1]
VERSIONS = [
    ('v4', 'firmware/usr/sbin/uac',
     'ddc30fd8aa14e206eaa119e403a4ada64584bef84020c825b8c579bfa4153c68', 0x47f130, 224),
    ('v6', '.local/ac100/rootfs/usr/sbin/uac',
     'b12d1584fcafda2a71aa9038b41b7e1c5b893b350f3e6edf5105e445d024a912', 0x4d746c, 212),
]


def pmk_association(elf, address, size, found, cached_service, requested_service, ap, radio):
    code = elf.read(address, size)
    calls = [int(i.op_str, 16) for i in Cs(CS_ARCH_MIPS, CS_MODE_MIPS32 | CS_MODE_BIG_ENDIAN).disasm(code, address)
             if i.mnemonic == 'jal']
    # These static functions are not all exported in DT_SYMTAB. Addresses
    # come from each reviewed image's symbols and must be actual JAL targets.
    lookup, service, expiry = ((0x481f2c, 0x5dd06c, 0x4822a0) if address == 0x47f130
                                else (0x4def74, 0x6dab40, 0x4df2fc))
    memset = calls[0]
    assert {lookup, service, expiry, memset} <= set(calls)
    vm = Uc(UC_ARCH_MIPS, UC_MODE_MIPS32 | UC_MODE_BIG_ENDIAN)
    vm.mem_map(0x400000, 0x600000)  # synthetic, zero debug/global memory
    vm.mem_map(0x100000, 0x100000)
    vm.mem_write(address, code)
    for target in (lookup, service, expiry, memset):
        vm.mem_write(target, bytes.fromhex('03e0000800000000'))  # jr ra; nop
    station, end = 0x100000, 0x1ffff0
    vm.mem_write(station + 0x20, struct.pack('>I', ap))
    vm.mem_write(station + 0x24, bytes([radio, 3]))
    vm.mem_write(station + 0x68, bytes.fromhex('020102030405'))
    vm.reg_write(UC_MIPS_REG_A0, station)
    vm.reg_write(UC_MIPS_REG_SP, 0x1f0000)
    vm.reg_write(UC_MIPS_REG_RA, end)
    cancelled = []
    consulted = []

    def intrinsic(u, pc, _size, _data):
        a0, a1, a2 = (u.reg_read(r) for r in (UC_MIPS_REG_A0, UC_MIPS_REG_A1, UC_MIPS_REG_A2))
        if pc == memset:
            assert a1 == 0 and a2 == 76
            u.mem_write(a0, bytes(a2))
            u.reg_write(UC_MIPS_REG_V0, a0)
        elif pc == lookup:
            assert a0 == station + 0x68
            u.mem_write(a1 + 8, struct.pack('>I', cached_service & 0xffffffff))
            u.reg_write(UC_MIPS_REG_V0, 0 if found else 0xffffffff)
        elif pc == service:
            assert (a0, a1, a2) == (ap, radio, 3)
            consulted.append((ap, radio))
            u.reg_write(UC_MIPS_REG_V0, requested_service & 0xffffffff)
        elif pc == expiry:
            assert a0 == station + 0x68 and a1 == 0
            cancelled.append(a1)
            u.reg_write(UC_MIPS_REG_V0, 0)
        elif not (address <= pc < address + size or any(t <= pc < t + 8 for t in (lookup, service, expiry, memset))):
            raise AssertionError(f'Unexpected original-code path {pc:#x}')

    vm.hook_add(UC_HOOK_CODE, intrinsic)
    vm.emu_start(address, end, count=1000)
    assert vm.reg_read(UC_MIPS_REG_PC) == end
    return bool(cancelled), consulted


def original_station_rssi(elf, signal):
    address, size = 0x638934, 348
    vm = Uc(UC_ARCH_MIPS, UC_MODE_MIPS32 | UC_MODE_BIG_ENDIAN)
    vm.mem_map(0x400000, 0x600000)
    vm.mem_map(0x100000, 0x100000)
    code = elf.read(address, size)
    vm.mem_write(address, code)
    calls = {int(i.op_str, 16) for i in Cs(CS_ARCH_MIPS, CS_MODE_MIPS32 | CS_MODE_BIG_ENDIAN).disasm(code, address) if i.mnemonic == 'jal'}
    for target in calls:
        vm.mem_write(target, bytes.fromhex('03e0000800000000'))
    mac, entry, end = 0x100000, 0x101000, 0x1ffff0
    vm.mem_write(mac, bytes.fromhex('020102030405'))
    vm.mem_write(entry + 0x35, bytes([(-50) & 255]))
    vm.mem_write(entry + 0x38, struct.pack('>I', 123))
    vm.reg_write(UC_MIPS_REG_A0, mac)
    vm.reg_write(UC_MIPS_REG_A1, signal & 0xffffffff)
    vm.reg_write(UC_MIPS_REG_SP, 0x1f0000)
    vm.reg_write(UC_MIPS_REG_RA, end)
    def intrinsic(u, pc, _size, _data):
        if pc == 0x407e70:
            u.reg_write(UC_MIPS_REG_V1, 9876)
        elif pc == 0x407fa0:
            u.reg_write(UC_MIPS_REG_V0, entry)
        elif pc in calls:
            u.reg_write(UC_MIPS_REG_V0, 0)
        elif not address <= pc < address + size and not any(t <= pc < t + 8 for t in calls):
            raise AssertionError(f'Unexpected RSSI path {pc:#x}')
    vm.hook_add(UC_HOOK_CODE, intrinsic)
    vm.emu_start(address, end, count=1000)
    assert vm.reg_read(UC_MIPS_REG_PC) == end
    actual_signal = struct.unpack('b', bytes(vm.mem_read(entry + 0x35, 1)))[0]
    idle_at = struct.unpack('>I', bytes(vm.mem_read(entry + 0x38, 4)))[0]
    return vm.reg_read(UC_MIPS_REG_V0), actual_signal, idle_at


def original_station_idle(elf, reporting, age):
    address, size = 0x63e1dc, 1192
    vm = Uc(UC_ARCH_MIPS, UC_MODE_MIPS32 | UC_MODE_BIG_ENDIAN)
    vm.mem_map(0x400000, 0x600000)
    vm.mem_map(0x100000, 0x100000)
    code = elf.read(address, size)
    vm.mem_write(address, code)
    calls = {int(i.op_str, 16) for i in Cs(CS_ARCH_MIPS, CS_MODE_MIPS32 | CS_MODE_BIG_ENDIAN).disasm(code, address) if i.mnemonic == 'jal'}
    for target in calls:
        vm.mem_write(target, bytes.fromhex('03e0000800000000'))
    entry, copied, end = 0x100000, 0x101000, 0x1ffff0
    vm.mem_write(entry + 0x64, struct.pack('>I', int(reporting)))
    vm.mem_write(entry + 0x38, struct.pack('>I', 20000))
    vm.mem_write(entry + 0x68, bytes.fromhex('020102030405'))
    vm.reg_write(UC_MIPS_REG_SP, 0x1f0000)
    vm.reg_write(UC_MIPS_REG_RA, end)
    queued, removed, callbacks, timers = [], [], [], []
    def intrinsic(u, pc, _size, _data):
        a0, a1, a2 = (u.reg_read(r) for r in (UC_MIPS_REG_A0, UC_MIPS_REG_A1, UC_MIPS_REG_A2))
        if pc == 0x4073c0:
            u.mem_write(a0, bytes(a2))
        elif pc == 0x408340:
            timers.append(a0)
        elif pc == 0x407e70:
            u.reg_write(UC_MIPS_REG_V1, 20000 + age)
        elif pc == 0x4081b0:
            if a0 == 0x7cc6d8:
                u.reg_write(UC_MIPS_REG_V0, 0 if removed else entry + 12)
            else:
                u.reg_write(UC_MIPS_REG_V0, queued[0] if queued else 0)
        elif pc == 0x408680:
            u.reg_write(UC_MIPS_REG_V0, 0)
        elif pc == 0x636a70:
            assert (a0, a1) == (1, 128)
            u.reg_write(UC_MIPS_REG_V0, copied)
        elif pc == 0x407230:
            u.mem_write(a0, bytes(u.mem_read(a1, a2)))
        elif pc == 0x4086b0:
            queued.append(a1)
        elif pc in (0x63a540, 0x63af84):
            u.reg_write(UC_MIPS_REG_V0, 0xffffffff) # ordinary, non-MLO station
        elif pc == 0x636d4c:
            assert a0 == entry
            removed.append(a0)
        elif pc == 0x636b58:
            assert (a0, a1) == (1, copied)
            callbacks.append((a0, a1))
        elif pc == 0x408500:
            queued.remove(a0)
        elif pc in calls:
            u.reg_write(UC_MIPS_REG_V0, 0)
        elif not address <= pc < address + size and not any(t <= pc < t + 8 for t in calls):
            raise AssertionError(f'Unexpected idle path {pc:#x}')
    vm.hook_add(UC_HOOK_CODE, intrinsic)
    vm.emu_start(address, end, count=3000)
    assert vm.reg_read(UC_MIPS_REG_PC) == end
    assert timers == [300]
    assert bool(removed) == bool(callbacks)
    return bool(removed)


def verify():
    report = []
    for version, path, sha, address, size in VERSIONS:
        elf = ELF32BE(ROOT / path, sha)
        count = 0
        for found, old, new in [(False, 7, 7), (True, -1, 7), (True, 7, -1), (True, 7, 7), (True, 7, 8)]:
            for ap, radio in [(1, 1), (29, 2), (511, 3)]:
                actual, consulted = pmk_association(elf, address, size, found, old, new, ap, radio)
                assert actual == (found and old >= 0 and new == old)
                assert bool(consulted) == (found and old >= 0)
                count += 1
        report.append(dict(version=version, sha256=sha, address=hex(address), size=size,
                           instruction_sha256=hashlib.sha256(elf.read(address, size)).hexdigest(),
                           vectors=count, same_service_cancels_deletion_across_aps=True))
    elf = ELF32BE(ROOT / VERSIONS[0][1], VERSIONS[0][2])
    for signal in range(-128, 128):
        rc, actual, idle_at = original_station_rssi(elf, signal)
        valid = -95 <= signal < 0
        assert rc == (0 if valid else 0xffffffff)
        assert actual == (signal if valid else -50)
        assert idle_at == (9876 if valid else 123)
    for reporting in (False, True):
        for age in (299, 900, 904, 905, 1200):
            assert original_station_idle(elf, reporting, age) == (reporting and age > 904)
    return dict(original_callbacks=report, original_rssi_vectors=256, original_idle_vectors=10,
                original_station_routines=[dict(name=name, address=hex(a), size=n,
                    instruction_sha256=hashlib.sha256(elf.read(a,n)).hexdigest())
                    for name,a,n in [('wsta_db_sta_update_rssi',0x638934,348),
                                     ('_wsta_idle_timer_handle',0x63e1dc,1192)]],
                sockets_opened=0, real_keys_used=False,
                meaning='Original branches with synthetic DB/service/clock/list/allocation callees; not a full firmware runtime.')


if __name__ == '__main__':
    print(json.dumps(verify()))
