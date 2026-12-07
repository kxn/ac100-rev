#!/usr/bin/env python3
"""Verify multicast evidence and execute isolated AP/driver routines.

No firmware service, device or socket is started. The ARM capability builder
uses the original always-supported leaf; only memset and logging are stubbed.
The original vendor initializer runs without stubs against its ELF GOT/BSS.
The native VAP default stops before netlink; driver table insertion and
classification use synthetic RAM contexts and never initialize a driver.
"""
import hashlib
import json
from pathlib import Path
import struct
import ipaddress
import xml.etree.ElementTree as ET

from capstone import Cs, CS_ARCH_ARM, CS_MODE_ARM
from unicorn import Uc, UC_ARCH_ARM, UC_MODE_ARM, UC_HOOK_CODE
from unicorn.arm_const import (UC_ARM_REG_PC, UC_ARM_REG_SP, UC_ARM_REG_LR,
                              UC_ARM_REG_R0, UC_ARM_REG_R1, UC_ARM_REG_R2, UC_ARM_REG_R3)
from audit_ap_reporting import ELF32
from audit_mobility_firmware import ELF32BE

ROOT = Path(__file__).resolve().parents[1]


def execute_ap(elf, address, size):
    u = Uc(UC_ARCH_ARM, UC_MODE_ARM)
    u.mem_map(0, 0x1000000)
    for va, offset, length in elf.loads:
        u.mem_write(va, elf.data[offset:offset + length])
    u.reg_write(UC_ARM_REG_SP, 0xf00000)
    u.reg_write(UC_ARM_REG_LR, 0xeffffc)
    u.reg_write(UC_ARM_REG_R0, 0xf10000)
    calls = {i.address: int(i.op_str.lstrip('#'), 16)
             for i in Cs(CS_ARCH_ARM, CS_MODE_ARM).disasm(elf.read(address, size), address)
             if i.mnemonic == 'bl'}

    def intrinsic(vm, at, _size, _data):
        if at in calls and calls[at] != 0xa5754:
            target = calls[at]
            assert target in (0x52ccc, 0x52678), hex(target)
            if target == 0x52ccc:
                assert vm.reg_read(UC_ARM_REG_R1) == 0
                assert vm.reg_read(UC_ARM_REG_R2) == 16
                vm.mem_write(vm.reg_read(UC_ARM_REG_R0), bytes(16))
            vm.reg_write(UC_ARM_REG_PC, at + 4)

    u.hook_add(UC_HOOK_CODE, intrinsic)
    u.emu_start(address, 0xeffffc, count=10000)
    assert u.reg_read(UC_ARM_REG_PC) == 0xeffffc
    return u


def execute_driver_prefixes(elf):
    """Execute the original HMMC insertion and packet classifier, in RAM.

    Only the context getter and qdf_mem_set are replaced by local intrinsics;
    masks, list bounds, duplicate updates and matching use original ARM code.
    No kernel, driver ioctl, networking service or device is started.
    """
    u = Uc(UC_ARCH_ARM, UC_MODE_ARM)
    u.mem_map(0, 0x1000000)
    text = elf.sections['.text']
    u.mem_write(0x10008, elf.section_read('.text', 0, text[5]))
    soc, handle, ops, context = 0x400000, 0x400100, 0x400200, 0x410000
    getter, stack, end = 0x700000, 0xf00000, 0xeffffc

    def put32(at, value):
        u.mem_write(at, struct.pack('<I', value))

    def get32(at):
        return struct.unpack('<I', u.mem_read(at, 4))[0]

    put32(soc, handle)
    put32(handle, ops)
    put32(ops + 0x118, getter)
    # The indirect get_pdev_context callback returns a synthetic context.
    u.mem_write(getter, bytes.fromhex('00009fe51eff2fe1') + struct.pack('<I', context))
    external_calls = []

    def intrinsic(vm, at, _size, _data):
        if at == 0x1a25e4:  # .text+1925dc, R_ARM_CALL qdf_mem_set
            external_calls.append('qdf_mem_set')
            assert vm.reg_read(UC_ARM_REG_R1) == 20
            assert vm.reg_read(UC_ARM_REG_R2) == 0
            vm.mem_write(vm.reg_read(UC_ARM_REG_R0), bytes(20))
            vm.reg_write(UC_ARM_REG_PC, at + 4)

    u.hook_add(UC_HOOK_CODE, intrinsic)

    def call(address, args, tail=()):
        u.reg_write(UC_ARM_REG_SP, stack)
        u.reg_write(UC_ARM_REG_LR, end)
        for register, value in zip((UC_ARM_REG_R0, UC_ARM_REG_R1, UC_ARM_REG_R2, UC_ARM_REG_R3), args):
            u.reg_write(register, value)
        for index, value in enumerate(tail):
            put32(stack + 4 * index, value)
        u.emu_start(address, end, count=10000)
        assert u.reg_read(UC_ARM_REG_PC) == end
        return u.reg_read(UC_ARM_REG_R0)

    def wire32(address):
        return int.from_bytes(ipaddress.IPv4Address(address).packed, 'little')

    # Original dp_add_hmmc keeps eight address/mask pairs, with duplicate
    # addresses replacing masks and the ninth distinct address rejected.
    assert call(0x1a3b44, (soc, 0, wire32('239.1.0.0'), wire32('255.255.0.0'))) == 0
    assert call(0x1a3b44, (soc, 0, wire32('239.1.0.0'), wire32('255.255.255.0'))) == 0
    assert get32(context + 0xe4) == 1
    assert get32(context + 0xec) == wire32('255.255.255.0')
    for number in range(2, 9):
        assert call(0x1a3b44, (soc, 0, wire32(f'239.{number}.0.0'), wire32('255.255.0.0'))) == 0
    assert get32(context + 0xe4) == 8
    assert call(0x1a3b44, (soc, 0, wire32('239.9.0.0'), wire32('255.255.0.0'))) == 0xffffffff
    assert get32(context + 0xe4) == 8
    # The packet classifier distinguishes HMMC from deny-list. An HMMC
    # match leads the caller to all associated destinations, not IGMP-only
    # subscribers. Matching a deny-list entry takes precedence over HMMC.
    skb, packet, group, hmmc, deny, protocol = 0x420000, 0x421000, 0x422000, 0x422100, 0x422110, 0x422120
    put32(skb + 0xb4, packet)
    cases = [('239.1.0.20', 1, 0), ('239.1.1.20', 0, 0), ('239.2.20.30', 1, 0), ('238.2.20.30', 0, 0)]
    for destination, expected_hmmc, expected_deny in cases:
        frame = bytearray(64)
        frame[:6] = bytes.fromhex('01005e010014')
        frame[12:14] = bytes.fromhex('0800')
        frame[14] = 0x45
        frame[23] = 17  # ordinary UDP, not an IGMP control packet
        frame[30:34] = ipaddress.IPv4Address(destination).packed
        u.mem_write(packet, bytes(frame))
        u.mem_write(hmmc, b'\x99')
        u.mem_write(deny, b'\x99')
        assert call(0x1a2520, (soc, 0, skb, protocol), (group, hmmc, deny)) == 0
        assert u.mem_read(hmmc, 1)[0] == expected_hmmc
        assert u.mem_read(deny, 1)[0] == expected_deny
    put32(context + 0x128, 1)
    put32(context + 0x12c, wire32('239.1.0.0'))
    put32(context + 0x130, wire32('255.255.255.0'))
    frame[30:34] = ipaddress.IPv4Address('239.1.0.20').packed
    u.mem_write(packet, bytes(frame))
    u.mem_write(hmmc, b'\x99')
    assert call(0x1a2520, (soc, 0, skb, protocol), (group, hmmc, deny)) == 0
    assert u.mem_read(deny, 1)[0] == 1 and u.mem_read(hmmc, 1)[0] == 0x99
    assert external_calls == ['qdf_mem_set'] * 5
    return dict(hmmc_slots=8, address_masks_supported=True, classifier_cases=5,
                deny_list_precedes_hmmc=True, sockets_opened=0)


def execute_native_default(elf):
    """Reach DMS's real default setter, stopping before its netlink bridge.

    Assume normal operation (qca_checkCalibration returns zero); do not run
    calibration detection or create any VAP. Only those two calls are stubbed.
    """
    u = Uc(UC_ARCH_ARM, UC_MODE_ARM)
    u.mem_map(0, 0x1000000)
    for va, offset, length in elf.loads:
        u.mem_write(va, elf.data[offset:offset + length])
    u.reg_write(UC_ARM_REG_SP, 0xf00000)
    u.reg_write(UC_ARM_REG_LR, 0xeffffc)
    u.reg_write(UC_ARM_REG_R0, 0xf10000)
    u.mem_write(0xf10000, b'ath0\0')
    calls = []

    def intrinsic(vm, at, _size, _data):
        if at in (0x30ad18, 0x30ad34):
            calls.append(at)
            vm.reg_write(UC_ARM_REG_R0, 0)
            vm.reg_write(UC_ARM_REG_PC, at + 4)
        if at == 0x30ad50:
            assert calls == [0x30ad18, 0x30ad34]
            assert vm.reg_read(UC_ARM_REG_R0) == 0xf10000
            assert vm.reg_read(UC_ARM_REG_R1) == 94
            value = vm.mem_read(vm.reg_read(UC_ARM_REG_R2), 4)
            assert struct.unpack('<I', value)[0] == 5
            calls.append(at)
            vm.emu_stop()

    u.hook_add(UC_HOOK_CODE, intrinsic)
    u.emu_start(0x30ad0c, 0xeffffc, count=100)
    assert u.reg_read(UC_ARM_REG_PC) == 0x30ad50 and len(calls) == 3
    return dict(parameter=94, value=5, stopped_before_driver_call=True,
                assumptions=['normal operation, no calibration'], vap_created=False)


def verify():
    evidence = json.loads((ROOT / 'docs/ap-multicast-evidence.json').read_text())
    ap = driver = wifi = None
    for b in evidence['binaries']:
        path = ROOT / b['path']
        assert hashlib.sha256(path.read_bytes()).hexdigest() == b['sha256'], b['id']
        elf = ELF32BE(path, b['sha256']) if b['format'] == 'mips-be' else ELF32(path)
        for f in b['anchors']:
            raw = (elf.section_read(f['section'], int(f['offset'], 16), f['size'])
                   if 'section' in f else elf.read(int(f['address'], 16), f['size']))
            assert hashlib.sha256(raw).hexdigest() == f['sha256'], f['name']
        if b['id'] == 'xap3007-dms':
            ap = elf
        if b['id'] == 'xap3007-umac':
            driver = elf
        if b['id'] == 'xap3007-wifi3':
            wifi = elf
    for src in evidence['ui_sources']:
        assert hashlib.sha256((ROOT / src['path']).read_bytes()).hexdigest() == src['sha256']
    for src in evidence.get('native_sources', []):
        assert hashlib.sha256((ROOT / src['path']).read_bytes()).hexdigest() == src['sha256']
    assert ap is not None and driver is not None and wifi is not None
    # Resolve the actual relocatable callback table, not a guessed function
    # signature: common_ops +118/+120/+188 are context/peer-list getters.
    symbols = wifi.section_read('.symtab', 0, wifi.sections['.symtab'][5])
    names = wifi.section_read('.strtab', 0, wifi.sections['.strtab'][5])
    callbacks = {}
    rel = wifi.section_read('.rel.data', 0, wifi.sections['.rel.data'][5])
    for offset in range(0, len(rel), 8):
        target, info = struct.unpack_from('<II', rel, offset)
        if target in (0x2810, 0x2818, 0x2880):
            assert info & 0xff == 2  # R_ARM_ABS32
            name = struct.unpack_from('<I', symbols, (info >> 8) * 16)[0]
            callbacks[target] = names[name:].split(b'\0', 1)[0].decode()
    assert callbacks == {0x2810: 'dp_pdev_get_dp_txrx_handle',
                         0x2818: 'dp_vdev_get_dp_ext_handle',
                         0x2880: 'dp_get_peer_mac_list'}
    vm = execute_ap(ap, 0x81040, 0x398)
    words = struct.unpack('<4I', vm.mem_read(0xf10000, 16))
    assert list(words) == evidence['ap_capability_words']
    assert words[1] & (1 << 11) == 0  # general43
    vm = execute_ap(ap, 0x7d540, 0x4bc)
    table = struct.unpack('<165I', vm.mem_read(0x421a2c, 165 * 4))
    assert {hex(i): hex(p) for i, p in enumerate(table) if p} == evidence['registered_vendor_payloads']
    assert all(table[i] == 0 for i in (0x70, 0x71, 0x72, 0x73, 0x74))
    assert table[0x46] == 0x3cf80c and table[0x66] == 0x3d0784
    native = execute_driver_prefixes(driver)
    default = execute_native_default(ap)
    rootfs = ROOT / '.local/ac100/ap-report-review/xap3007-rootfs'
    # The vendor's whole model lacks whitespace between attributes in
    # other modules. Parse only the well-formed wireless module reviewed.
    model = (rootfs / 'conf/model.xml').read_text()
    start = model.index('<moduler name="wireless">')
    end = model.index('</moduler>', start) + len('</moduler>')
    wireless = ET.fromstring(model[start:end])
    tables = {table.attrib['name'] for table in wireless.findall('table')}
    assert not tables & {'mcast_white_list', 'mcast_global_config', 'mcast_query'}
    return dict(controller_slots=32, address_prefix_supported=False,
                relay={'0': 'multicast forwarding', '1': 'unicast forwarding'},
                xap3007_capability43=False, xap3007_vendor74=False,
                xap3007_capwap_igmp_handler_registered=False,
                ap_routines_executed=2, sockets_opened=0,
                driver_prefix_execution=native,
                native_default_execution=default,
                native_standard_multicast_model_present=False,
                meaning='AC has32 slots; generic AP web limit is not evidence that this AP implements the interface.')


if __name__ == '__main__':
    print(json.dumps(verify(), ensure_ascii=False))
