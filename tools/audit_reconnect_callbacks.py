#!/usr/bin/env python3
"""Execute pinned V4 destruction branches with synthetic session/DB memory.

Original cw_fsm_stat_dec executes too. Memory/listener/container/destructor
callees are local stubs recording order; no firmware service or socket runs.
"""
import hashlib
import json
from pathlib import Path
import struct
from capstone import Cs, CS_ARCH_MIPS, CS_MODE_MIPS32, CS_MODE_BIG_ENDIAN
from unicorn import Uc, UC_ARCH_MIPS, UC_MODE_MIPS32, UC_MODE_BIG_ENDIAN, UC_HOOK_CODE
from unicorn.mips_const import UC_MIPS_REG_A0, UC_MIPS_REG_A1, UC_MIPS_REG_A2, UC_MIPS_REG_V0, UC_MIPS_REG_RA, UC_MIPS_REG_SP, UC_MIPS_REG_PC
from audit_mobility_firmware import ELF32BE

ROOT = Path(__file__).resolve().parents[1]
SHA = 'ddc30fd8aa14e206eaa119e403a4ada64584bef84020c825b8c579bfa4153c68'
ROUTINES = [('cw_fsm_ac_teardown', 0x59d0b0, 416), ('cw_fsm_ac_session_delete', 0x59d250, 296)]


def destruction(elf, address, size, child):
    symbols = {line.split()[3]: int(line.split()[0], 16)
               for line in (ROOT / 'firmware/usr/sbin/uac_symbol_fun').read_text().splitlines()}
    names = {symbols[name]: name for name in ['cw_fsm_ac_timer_clear', 'cw_ac_session_remove',
             'serv_ent_handle', 'cw_fsm_stat_dec', 'capwap_ac_session_free']}
    code = elf.read(address, size)
    calls = {int(i.op_str, 16) for i in Cs(CS_ARCH_MIPS, CS_MODE_MIPS32 | CS_MODE_BIG_ENDIAN).disasm(code, address) if i.mnemonic == 'jal'}
    vm = Uc(UC_ARCH_MIPS, UC_MODE_MIPS32 | UC_MODE_BIG_ENDIAN)
    vm.mem_map(0x400000, 0x600000)
    vm.mem_map(0x100000, 0x100000)
    vm.mem_write(address, code)
    for target in calls:
        vm.mem_write(target, bytes.fromhex('03e0000800000000'))
    vm.mem_write(0x59cd98, elf.read(0x59cd98, 112))
    session, data, stop = 0x100000, 0x101000, 0x1ffff0
    vm.mem_write(session + 0xc, struct.pack('>II', data, int(child)))
    vm.mem_write(session + 0xb4, struct.pack('>I', 13 if address == 0x59d0b0 else 10))
    vm.mem_write(data + 0x5c, struct.pack('>II', 10, 5))
    vm.reg_write(UC_MIPS_REG_A0, session)
    vm.reg_write(UC_MIPS_REG_SP, 0x1f0000)
    vm.reg_write(UC_MIPS_REG_RA, stop)
    order = []
    def intrinsic(u, pc, _size, _data):
        a0,a1,a2 = (u.reg_read(r) for r in (UC_MIPS_REG_A0, UC_MIPS_REG_A1, UC_MIPS_REG_A2))
        if pc == 0x4073c0:
            u.mem_write(a0, bytes(a2))
        elif pc == 0x407230:
            u.mem_write(a0, bytes(u.mem_read(a1,a2)))
        elif pc in names:
            name = names[pc]
            if name == 'serv_ent_handle':
                assert a0 == 0
                order.append('ent0')
            else:
                order.append(name)
        elif pc in calls:
            u.reg_write(UC_MIPS_REG_V0,0)
        elif not (address <= pc < address+size or 0x59cd98 <= pc < 0x59cd98+112 or any(t <= pc < t+8 for t in calls)):
            raise AssertionError(f'Unexpected original destruction path {pc:#x}')
    vm.hook_add(UC_HOOK_CODE,intrinsic)
    vm.emu_start(address,stop,count=1500)
    assert vm.reg_read(UC_MIPS_REG_PC) == stop
    return order, struct.unpack('>II', bytes(vm.mem_read(data+0x5c,8)))


def verify():
    elf = ELF32BE(ROOT/'firmware/usr/sbin/uac',SHA)
    vectors = []
    for name,address,size in ROUTINES:
        for child in (False, True):
            order,counters = destruction(elf,address,size,child)
            expected = ['cw_fsm_ac_timer_clear','cw_ac_session_remove']
            if name == 'cw_fsm_ac_teardown': expected.append('ent0')
            expected += ['cw_fsm_stat_dec','capwap_ac_session_free']
            assert order == expected, (name,order)
            assert counters == (9,4 if name=='cw_fsm_ac_teardown' else 5)
            vectors.append(dict(routine=name,encapsulated=child,order=order,counters=counters))
    return dict(firmware_sha256=SHA,vectors=vectors,sockets_opened=0,
                instruction_sha256={hex(a):hashlib.sha256(elf.read(a,n)).hexdigest() for _,a,n in ROUTINES},
                meaning='Original destruction/control branches and stat_dec; synthetic memory/callee stubs, not the full runtime.')


if __name__ == '__main__':
    print(json.dumps(verify()))
