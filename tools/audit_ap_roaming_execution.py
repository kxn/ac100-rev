#!/usr/bin/env python3
"""Execute bounded XAP3007 roaming callbacks in synthetic ARM memory.

The original DMS candidate listener, BTM builder, ioctl packing, retry timeout
and response listener run in Unicorn. Topology, BSS metadata, allocation,
timer registration and the terminal ioctl are explicit substitutes. This is
not an AP/driver runtime or proof that a handset received an action frame.
No device, socket or production service is started or changed.
"""
import hashlib
import json
from pathlib import Path
import struct

from unicorn import Uc, UC_ARCH_ARM, UC_MODE_ARM, UC_HOOK_CODE
from unicorn.arm_const import (UC_ARM_REG_PC, UC_ARM_REG_SP, UC_ARM_REG_LR,
                              UC_ARM_REG_R0, UC_ARM_REG_R1, UC_ARM_REG_R2,
                              UC_ARM_REG_R3)
from audit_ap_reporting import ELF32

ROOT = Path(__file__).resolve().parents[1]
IMAGE = ROOT / '.local/ac100/ap-report-review/xap3007-rootfs/bin/dms'
SHA = '18a94b5513a50f71151c6a95b8871125fa2b641000f9b14c0a95690dee75ff51'
DRIVER = ROOT / '.local/ac100/ap-report-review/xap3007-rootfs/lib/modules/4.4.60/umac.ko'
DRIVER_SHA = '48fc8df4621a0b234cdbff85cea49f01c7672c488869b02ea69ed7c09cc71ce9'
REGS = (UC_ARM_REG_R0, UC_ARM_REG_R1, UC_ARM_REG_R2, UC_ARM_REG_R3)
# Function extents stop before their ARM literal pools (not guessed size=0
# decompiler headers). Any escape from these ranges must be an explicit stub.
RANGES = [(0x19a510, 0x19a830), (0x19417c, 0x1942ac),
          (0x193520, 0x1938b8), (0x307d9c, 0x307ea0),
          (0x307908, 0x3079c4), (0x19bf18, 0x19cd40),
          (0x19ebf8, 0x19ed38), (0x19a19c, 0x19a4e4)]


class Native:
    def __init__(self, elf, count=1, phase=8, capable=True, enabled=True,
                 rssi=-75, kick=True):
        self.u = Uc(UC_ARCH_ARM, UC_MODE_ARM)
        self.u.mem_map(0, 0x1000000)
        for va, offset, length in elf.loads:
            self.u.mem_write(va, elf.data[offset:offset + length])
        self.event, self.payload, self.sta = 0xc00000, 0xc00100, 0xc01000
        self.state, self.ctx, self.cfg, self.bss = 0xc02000, 0xc03000, 0xc04000, 0xc05000
        self.alloc = 0xc10000
        self.ioctls, self.timers, self.calls = [], [], []
        self.removed, self.aborted, self.forced = [], 0, 0
        self.rssi = rssi
        self.word(self.event + 0x14, self.payload)
        self.mac = bytes.fromhex('020000000001')
        self.u.mem_write(self.payload + 4, self.mac)
        self.byte(self.payload + 0xb, count)
        self.candidates = []
        for i in range(count):
            bssid = bytes.fromhex('0200000000') + bytes([0xa0 + i])
            channel = 6 if i % 2 == 0 else 40
            self.u.mem_write(self.payload + 0xc + i * 7, bssid + bytes([channel]))
            self.candidates.append((bssid.hex(':'), channel))
        self.u.mem_write(self.sta + 0x10, self.mac)
        self.byte(self.sta + 0x2c, 2 if capable else 0)
        self.word(self.sta + 0x1c, self.bss)
        self.u.mem_write(self.bss + 0x4f, b'ath1\0')
        self.u.mem_write(self.state + 1, self.mac)
        self.word(self.state + 0xc, phase)
        self.word(self.state + 0x60, self.ctx)
        self.word(self.state + 0x90, self.sta)
        self.word(self.ctx + 0x70, self.ctx + 0x6c)
        self.byte(self.cfg + 1, int(enabled))
        self.byte(self.cfg + 0xc, int(kick))
        self.byte(self.cfg + 0xd, -85)
        # Explicit synthetic retry interval, NOT a claimed device default.
        self.runtime_cfg = 0xc06000
        self.word(elf.u32(0x1942cc) + 0x19428c, self.runtime_cfg)
        self.word(self.runtime_cfg + 0x4c, 7)
        # Enable the response handler's initialized-module gate.
        self.word(elf.u32(0x19ed44) + 0x19ec88, 1)
        self.handlers = {
            0x1a4788: lambda: self.cfg,
            0x1b4554: lambda: self.sta,
            0x1b4784: lambda: self.state,
            0x2f7744: self.allocate,
            0x52ccc: self.memset,
            0x52b10: self.memcpy,
            0x52678: lambda: 0,  # logging only
            0x1bb0fc: self.remove,
            0x1bb2e8: self.timer,
            0x1b3ed0: lambda: self.bss,
            0x1a4d38: lambda: 81 if self.arg(0) <= 14 else 115,
            0x191bbc: lambda: 0,
            0x1aade4: lambda: 0,
            0x191b74: lambda: 0,
            0x191b98: lambda: 1,  # synthetic serving BSS is 5 GHz
            0x305d94: self.ioctl,
            0x2e28e8: lambda: 10000,  # synthetic tickGet
            0x191c44: lambda: 1,
            0x191c64: lambda: 0,
            0x18f96c: lambda: 1,
            0x21c828: lambda: 1,
            0x19b1e0: self.abort,
            0x196310: self.force,
            0x19a124: self.get_rssi,
            0x308230: self.get_rates,
        }
        self.u.hook_add(UC_HOOK_CODE, self.hook)

    def arg(self, i):
        return self.u.reg_read(REGS[i]) if i < 4 else self.getword(self.u.reg_read(UC_ARM_REG_SP) + (i - 4) * 4)

    def word(self, at, value):
        self.u.mem_write(at, struct.pack('<I', value))

    def getword(self, at):
        return struct.unpack('<I', self.u.mem_read(at, 4))[0]

    def byte(self, at, value):
        self.u.mem_write(at, bytes([value & 255]))

    def allocate(self):
        assert (self.arg(0), self.arg(1)) == (0x24, 0x28)
        at = self.alloc
        self.alloc += 0x100
        return at

    def memset(self):
        self.u.mem_write(self.arg(0), bytes([self.arg(1) & 255]) * self.arg(2))
        return self.arg(0)

    def memcpy(self):
        self.u.mem_write(self.arg(0), bytes(self.u.mem_read(self.arg(1), self.arg(2))))
        return self.arg(0)

    def remove(self):
        self.removed.append(self.arg(0))
        return 0

    def timer(self):
        self.timers.append([self.arg(i) for i in range(4)])
        return 0

    def ioctl(self):
        assert (self.arg(1), self.arg(2), self.arg(3), self.arg(5)) == (0xe9, 0x2805, 0, 0xf4)
        packed = bytes(self.u.mem_read(self.arg(4), 0xf4))
        assert int.from_bytes(packed[:4], 'little') == 0x2805
        assert packed[4:10] == self.mac
        self.ioctls.append(packed[12:12 + 0x5c])
        return 0

    def abort(self):
        self.aborted += 1
        return 0

    def force(self):
        self.forced += 1
        return 0

    def get_rssi(self):
        self.byte(self.arg(2), self.rssi + 95)
        return 0

    def get_rates(self):
        self.byte(self.arg(1) + 8, 100)
        self.byte(self.arg(1) + 9, 100)
        return 0

    def hook(self, vm, at, size, data):
        if at in self.handlers:
            self.calls.append(hex(at))
            result = self.handlers[at]()
            vm.reg_write(UC_ARM_REG_R0, result)
            vm.reg_write(UC_ARM_REG_PC, vm.reg_read(UC_ARM_REG_LR))
        elif not any(start <= at < end for start, end in RANGES):
            raise AssertionError(f'unreviewed native execution {at:#x}')

    def run(self, address, arg):
        self.u.reg_write(UC_ARM_REG_R0, arg)
        self.u.reg_write(UC_ARM_REG_SP, 0xf00000)
        self.u.reg_write(UC_ARM_REG_LR, 0xeffffc)
        self.u.emu_start(address, 0xeffffc, count=30000)
        assert self.u.reg_read(UC_ARM_REG_PC) == 0xeffffc


def verify():
    elf = ELF32(IMAGE)
    assert hashlib.sha256(elf.data).hexdigest() == SHA
    cases = []
    for count in (0, 1, 3, 6):
        for phase in (7, 8):
            n = Native(elf, count=count, phase=phase)
            n.run(0x19a510, n.event)
            expected = int(count > 0 and phase == 8)
            assert len(n.ioctls) == len(n.timers) == expected
            if expected:
                b = n.ioctls[0]
                assert b[6] == 1 and b[7] == min(count, 3)
                actual = [(b[8 + i * 28:14 + i * 28].hex(':'), b[14 + i * 28]) for i in range(b[7])]
                assert actual == n.candidates[:3]
                assert n.timers[0] == [n.state + 0x30, 0x19bf18, n.sta, 7000]
                assert bytes(n.u.mem_read(n.ctx, 2)) == bytes([3, 1])
                # Execute the original timeout: two additional BTM requests,
                # then RSSI/rate gates decide whether forced kick is eligible.
                for unused in range(3):
                    n.run(0x19bf18, n.sta)
                assert len(n.ioctls) == 3 and n.aborted == 1 and n.forced == 0
            cases.append(dict(count=count, phase=phase, ioctls=len(n.ioctls)))
    for enabled, capable in ((False, True), (True, False)):
        for rssi in (-75, -86):
            n = Native(elf, enabled=enabled, capable=capable, rssi=rssi)
            n.run(0x19a510, n.event)
            assert not n.ioctls and n.forced == int(rssi < -85)
            cases.append(dict(enabled=enabled, capable=capable, rssi=rssi,
                              forced=bool(n.forced)))
    for rssi, expected in ((-84, 0), (-85, 0), (-86, 1)):
        n = Native(elf, rssi=rssi)
        n.run(0x19a510, n.event)
        for unused in range(3):
            n.run(0x19bf18, n.sta)
        assert n.forced == expected
        cases.append(dict(rssi=rssi, forced=bool(n.forced)))
    n = Native(elf, rssi=-86, kick=False)
    n.run(0x19a510, n.event)
    for unused in range(3):
        n.run(0x19bf18, n.sta)
    assert n.forced == 0 and n.aborted == 1
    cases.append(dict(rssi=-86, kick_enabled=False, forced=False))
    for status in (0, 1, 7):
        n = Native(elf)
        n.word(n.payload + 4, n.sta)
        n.word(n.payload + 8, n.bss)
        n.byte(n.payload + 0x68, status)
        n.run(0x19ebf8, n.event)
        result = n.u.mem_read(n.ctx + 2, 1)[0]
        assert result == (1 if status == 0 else 2)
        assert not n.timers and not n.ioctls and not n.aborted
        cases.append(dict(btm_response=status, context_result=result))
    driver = ELF32(DRIVER)
    assert hashlib.sha256(driver.data).hexdigest() == DRIVER_SHA
    driver_anchors = [
        ('SteerImple_IoctlSetHandle', 0x1d8968, 888),
        ('SteerSend11vBtmRequest', 0x1d5c1c, 380),
        ('SteerImple_11vBTMRequestSend', 0x1d7704, 472),
        ('Steer11vBtmResponseHandle', 0x1d3094, 232),
        ('SteerImple_BtmResponseParse', 0x1d78dc, 132),
        ('nmsv2_station_roam_guide', 0x1e59f8, 372),
    ]
    return dict(binary_sha256=SHA, cases=cases, native_ranges=[
        dict(address=hex(a), size=b-a, sha256=hashlib.sha256(elf.read(a,b-a)).hexdigest())
        for a,b in RANGES], driver_static_review=dict(
            sha256=DRIVER_SHA, executed=False, functions=[
                dict(name=name, section='.text', offset=hex(at), size=size,
                     ghidra_address=hex(at + 0x10008),
                     sha256=hashlib.sha256(driver.section_read('.text', at, size)).hexdigest())
                for name, at, size in driver_anchors]), scope=__doc__)


if __name__ == '__main__':
    print(json.dumps(verify(), ensure_ascii=False, indent=2))
