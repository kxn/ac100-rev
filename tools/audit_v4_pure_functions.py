#!/usr/bin/env python3
"""Execute isolated V4 MIPS routines in memory, without firmware services/network.

Requires Unicorn. Every instruction comes from the pinned original ELF;
only input structs and the return sentinel are synthetic. These vectors
cover pure leaves, not the full controller or its asynchronous runtime.
"""
import hashlib
import json
from pathlib import Path
import struct
from unicorn import Uc, UC_ARCH_MIPS, UC_MODE_MIPS32, UC_MODE_BIG_ENDIAN
from unicorn.mips_const import (UC_MIPS_REG_A0, UC_MIPS_REG_A1, UC_MIPS_REG_A2,
                               UC_MIPS_REG_V0, UC_MIPS_REG_RA, UC_MIPS_REG_SP)
from audit_mobility_firmware import ELF32BE
ROOT = Path(__file__).resolve().parents[1]
SHA = 'ddc30fd8aa14e206eaa119e403a4ada64584bef84020c825b8c579bfa4153c68'


def execute(elf, address, size, args, data=b''):
    u = Uc(UC_ARCH_MIPS, UC_MODE_MIPS32 | UC_MODE_BIG_ENDIAN)
    base = address & ~0xffff
    u.mem_map(base, 0x20000)
    u.mem_map(0x700000, 0x100000)  # zeroed debug globals; no host services
    u.mem_write(address, elf.read(address, size))
    u.mem_map(0x100000, 0x10000)
    u.mem_write(0x100000, data)
    for reg, value in zip((UC_MIPS_REG_A0, UC_MIPS_REG_A1, UC_MIPS_REG_A2), args):
        u.reg_write(reg, value)
    stop = base + 0x1fff0
    u.reg_write(UC_MIPS_REG_RA, stop)
    u.reg_write(UC_MIPS_REG_SP, 0x10f000)
    u.emu_start(address, stop, count=10000)
    assert u.reg_read(UC_MIPS_REG_RA) == stop
    return u.reg_read(UC_MIPS_REG_V0), u


def verify():
    elf = ELF32BE(ROOT / 'firmware/usr/sbin/uac', SHA)
    vectors = [(b'', 0, 0), (b'a', 0, 0x62), (b'abc', 0, 0x636264),
               (b'abcd', 0, 0xb8142fa3), (b'abcde', 0, 0xbbda7196),
               (b'TL-XAP3007GC-PoE/DC', 0x12345678, 0x4175779e),
               (b'\0\1\0\0', 12345, 0x83aa66b4)]
    for data, seed, expected in vectors:
        actual, _ = execute(elf, 0x5194d4, 220, (0x100000, len(data), seed), data)
        assert actual == expected, (data, seed, actual, expected)
    count = len(vectors)
    for capability in (False, True):
        for mode in range(6):
            data = bytearray(0x500)
            struct.pack_into('>I', data, 0xdc, (1 << 11) if capability else 0)
            struct.pack_into('>I', data, 0x400, mode)
            actual, _ = execute(elf, 0x590590, 180, (0x100000, 0x100400), bytes(data))
            expected = mode in (2, 4) or capability and mode in (1, 3)
            assert actual == int(expected), (capability, mode, actual)
            response, _ = execute(elf, 0x590548, 72, (0x100400,), bytes(data))
            assert response == int(mode != 0)
            count += 2
    for fixed in (0, 1):
        for mode in range(5):
            data = bytearray(0x500)
            struct.pack_into('>H', data, 0xf0, 3)
            data[0xf2] = fixed
            struct.pack_into('>I', data, 0x400, mode)
            actual, u = execute(elf, 0x592480, 188, (0x100400, 0x100000), bytes(data))
            expected = (mode + 2 if mode in (1, 2) else mode) if fixed else (mode - 2 if mode in (3, 4) else mode)
            assert actual == 0 and struct.unpack('>II', bytes(u.mem_read(0x100400, 8))) == (expected, 3)
            count += 1
    for state in range(15):
        data = bytearray(0x200)
        struct.pack_into('>I', data, 0xc, 0x100100)
        struct.pack_into('>I', data, 0xb4, state)
        struct.pack_into('>II', data, 0x15c, 10, 5)
        _, vm = execute(elf, 0x59cd98, 112, (0x100000,), bytes(data))
        counters = struct.unpack('>II', bytes(vm.mem_read(0x10015c, 8)))
        assert counters == (10 - int(7 <= state <= 13), 5 - int(state == 13)), (state, counters)
        count += 1
    return dict(firmware_sha256=SHA, original_routines_executed=5,
                vectors=count, sockets_opened=0,
                instruction_sha256={hex(a): hashlib.sha256(elf.read(a, n)).hexdigest()
                                    for a, n in ((0x5194d4, 220), (0x590590, 180), (0x590548, 72), (0x592480, 188), (0x59cd98, 112))})


def fsm_vectors():
    elf = ELF32BE(ROOT / 'firmware/usr/sbin/uac', SHA)
    symbols = {}
    for line in (ROOT / 'firmware/usr/sbin/uac_symbol_fun').read_text().splitlines():
        address, size, _, name = line.split()
        symbols[name] = (int(address, 16), int(size, 16))
    cases = []
    for state, prefix in ((6, 'join_wait'), (7, 'join_finish'), (8, 'image_data'),
                          (9, 'configure'), (10, 'reset'), (11, 'data_check'), (13, 'run')):
        for event, direction in ((1, 'recv'), (11, 'send')):
            name = f'cw_fsm_ac_{prefix}_{direction}_pkt_check'
            if name not in symbols:
                continue
            address, size = symbols[name]
            for image in (False, True):
                for kind in list(range(28)) + [0x33dd01, 0x33dd02, 0xffffffff]:
                    data = bytearray(0x500)
                    struct.pack_into('>II', data, 0xb4, state, 2 if image else 0)
                    struct.pack_into('>II', data, 0x400, event, kind)
                    value, _ = execute(elf, address, size, (0x100000, 0x100400), bytes(data))
                    cases.append(dict(state=state, event=event, image_transfer=image,
                                      message_type=kind, accepted=value == 0,
                                      routine=name, address=hex(address)))
    return dict(firmware_sha256=SHA, debug_switch=0, cases=cases)


if __name__ == '__main__':
    import argparse
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--write-fsm-vectors', action='store_true')
    args = parser.parse_args()
    fsm = fsm_vectors()
    path = ROOT / 'uacgo/testdata/v4-fsm-gates.json'
    if args.write_fsm_vectors:
        path.write_text(json.dumps(fsm, indent=2) + '\n')
    else:
        assert json.loads(path.read_text()) == fsm, 'Original FSM vectors changed'
    report = verify()
    report.update(fsm_routines_executed=len({c['routine'] for c in fsm['cases']}),
                  fsm_gate_vectors=len(fsm['cases']))
    print(json.dumps(report))
