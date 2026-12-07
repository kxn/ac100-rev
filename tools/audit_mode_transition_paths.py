#!/usr/bin/env python3
"""Execute V4 global mode-transition producer instructions, offline.

Only wireless_network_mode_change_handle executes native MIPS. DB, UCI/system,
ACS reset and foreach callees are synthetic. Foreach callbacks are recorded,
not executed; this proves producer order/branches, not multi-AP ACK timing,
packet contents, address eligibility or complete transition equivalence.
"""
import hashlib
import json

from audit_four_round_paths import IMAGES, Machine, ROOT
from audit_master_send_order import symbols
from audit_mobility_firmware import ELF32BE


def execute(elf, sym, mode, failure):
    routine = sym['wireless_network_mode_change_handle']
    machine = Machine(elf, [routine])
    trace = []
    configuration = bytearray(0x22)
    configuration[0:2] = bytes([0, 1])

    def get_config():
        trace.append('read_config')
        machine.u.mem_write(machine.arg(0), bytes(configuration))
        machine.ret(-1 if failure == 'read' else 0)

    def set_config():
        configuration[:] = machine.u.mem_read(machine.arg(0), len(configuration))
        trace.append('write_mode_' + str(configuration[1]))
        machine.ret(-1 if failure == 'write' else 0)

    def foreach():
        assert machine.arg(0) == 0x15f0000
        callback = machine.arg(1)
        if callback == sym['_wstat_roam_update_wireless_network_mode_to_ap'][0]:
            phase = 'foreach_mode'
        else:
            assert callback == sym['local_wsta_intelligent_roam_set_params_cb'][0]
            phase = 'foreach_roaming'
        trace.append(phase)
        machine.ret(-1 if failure == phase else 0)

    def reset():
        trace.append('reset_acs')
        machine.ret(0)

    machine.handlers[sym['wsta_roam_db_cfg_get'][0]] = get_config
    machine.handlers[sym['wsta_roam_db_cfg_set'][0]] = set_config
    machine.handlers[sym['apmngr_db_foreach_proc'][0]] = foreach
    machine.handlers[sym['reset_acs_container'][0]] = reset
    result = machine.run(routine[0], mode)
    if mode not in (1, 2):
        expected = []
    elif failure == 'read':
        expected = ['read_config']
    else:
        expected = ['read_config', 'write_mode_' + str(mode), 'reset_acs', 'foreach_mode']
        if failure != 'foreach_mode':
            expected.append('foreach_roaming')
    assert trace == expected, (mode, failure, trace)
    success = mode in (1, 2) and failure not in ('read', 'foreach_mode', 'foreach_roaming')
    assert result == (0 if success else 0xffffffff), (mode, failure, hex(result))
    if mode in (1, 2) and failure != 'read':
        assert configuration[1] == mode
    return dict(mode=mode, failure=failure, trace=trace, result=result)


if __name__ == '__main__':
    path, digest = IMAGES['v4']
    elf = ELF32BE(ROOT / path, digest)
    sym = symbols()
    vectors = [execute(elf, sym, mode, failure) for mode in (1, 2)
               for failure in ('none', 'read', 'write', 'foreach_mode', 'foreach_roaming')]
    vectors += [execute(elf, sym, mode, 'none') for mode in (0, 3)]
    address, size = sym['wireless_network_mode_change_handle']
    print(json.dumps(dict(scope=__doc__, firmware_sha256=digest,
                         vectors=vectors, vector_count=len(vectors), sockets_opened=0,
                         source=dict(address=hex(address), size=size,
                                     sha256=hashlib.sha256(elf.read(address, size)).hexdigest())), indent=2))
