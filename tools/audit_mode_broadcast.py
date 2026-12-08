#!/usr/bin/env python3
"""Execute native global mode change with real group/member traversal.

Global coordinator, both foreach routines, list initialization/insertion/
traversal/removal, AP group movement, both per-AP wrappers, anonymous57
helper and roam DB access execute original V4 instructions. Allocation/free,
locks/libc, final9d/57 sender bodies, CAP/capability lookup, UCI/system and ACS
reset/start are explicit substitutes. No ACK, firmware threads, AC or AP run.
Unknown reached external callees trap. Group/AP input order is explicit;
no Python sorting replaces a native list or callback traversal.
"""
import csv
import hashlib
import json
from capstone import Cs, CS_ARCH_MIPS, CS_MODE_MIPS32, CS_MODE_BIG_ENDIAN
from unicorn import UC_HOOK_CODE
from unicorn.mips_const import UC_MIPS_REG_T9, UC_MIPS_REG_V0
from audit_four_round_paths import IMAGES
from audit_hdap_paths import SYM, execute, vm
from audit_mesh_paths import arg
from audit_mobility_firmware import ELF32BE
from audit_rate_projection import ROOT, OBJECTS

NAMES = ['wireless_network_mode_change_handle', 'check_cur_wireless_network_mode',
         'apmngr_db_foreach_proc', 'apmngr_db_foreach_proc_by_group',
         'apmngr_db_entry_group_join', '_apmngr_db_entry_group_insert',
         '_wstat_roam_update_wireless_network_mode_to_ap',
         'local_wsta_intelligent_roam_set_params_cb',
         'wsta_roam_db_cfg_get', 'wsta_roam_db_cfg_set']
LISTS = [(0x51ad88, 8), (0x51ad90, 80), (0x51ade0, 116),
         (0x51aec8, 120), (0x51b02c, 116), (0x51b0a0, 120),
         (0x51b190, 120), (0x4081b0, 12), (0x408680, 12),
         (0x4086b0, 12), (0x408170, 12), (0x408500, 12),
         (0x4897a4, 396)]
PLT = {row[2]: int(row[0], 16) for row in
       csv.reader((ROOT / 'ghidra-export/index.csv').open())
       if int(row[0], 16) < 0x410000 and int(row[1]) == 16}


def run(elf, groups, aps, moves, mode, failed):
    m = vm(elf, NAMES)
    entry_run = m.run
    def pic_run(address, *args):
        m.u.reg_write(UC_MIPS_REG_T9, address) # Native MIPS PIC entry ABI.
        return entry_run(address, *args)
    m.run = pic_run
    for kind, _, va, _, size, _, _, _ in elf.segments:
        if kind == 1:
            m.u.mem_write(va, elf.read(va, size))
    for at, size in LISTS:
        m.ranges.append((at, size))
        m.u.mem_write(at, elf.read(at, size))
    group_table, ap_table = 0x110000, 0x120000
    m.word(OBJECTS['g_apmngr_group_array'], group_table)
    m.word(OBJECTS['g_apmngr_entry_array'], ap_table)
    for name, value in [('apmngr_group_num_max', 16), ('apmngr_ap_num_max', 32),
                        ('apmngr_template_num_max', 8), ('apmngr_sensor_num_max', 2)]:
        m.word(OBJECTS[name], value)
    allocations = []
    trace, callbacks, events, phase_results = [], [], [], []
    cs = Cs(CS_ARCH_MIPS, CS_MODE_MIPS32 | CS_MODE_BIG_ENDIAN)
    producer, size = SYM['wireless_network_mode_change_handle']
    returns = [ins.address + 8 for ins in cs.disasm(elf.read(producer, size), producer)
               if ins.mnemonic == 'jal' and int(ins.op_str, 16) == SYM['apmngr_db_foreach_proc'][0]]
    assert len(returns) == 2

    def alloc():
        at = 0x130000 + len(allocations) * 0x2000
        assert at + m.arg(0) < 0x1d0000
        allocations.append(at)
        m.ret(at)

    m.handlers[0x408450] = alloc
    m.handlers[0x407df0] = lambda: m.ret(0)
    m.handlers[PLT['snprintf']] = lambda: m.ret(0)
    m.handlers[PLT['system']] = lambda: m.ret(0)
    m.handlers[SYM['reset_acs_container'][0]] = lambda: (trace.append(['reset_acs']), m.ret(0))
    m.handlers[SYM['_wsta_intelligent_roam_do_acs'][0]] = lambda: (trace.append(['start_acs']), m.ret(0))
    m.handlers[SYM['apmngr_evt_notify'][0]] = lambda: (events.append([m.arg(0), int.from_bytes(m.u.mem_read(m.arg(1) + 8 + 16, 2), 'big')]), m.ret(0))

    def lookup():
        at = ap_table + m.arg(0) * 728
        m.u.mem_write(m.arg(1), bytes(m.u.mem_read(at, 728)))
        m.ret(0)

    m.handlers[SYM['apmngr_db_entry_get_by_id'][0]] = lookup
    m.handlers[SYM['serv_wtp_address_arg_init'][0]] = lambda: (m.u.mem_write(m.arg(0), bytes(16)), m.ret(0))
    selected = []

    def address():
        apid, out = m.arg(0), m.arg(1)
        assert [arg(m, i) for i in range(2, 6)] == [1, 1, 0x15f0000, 1]
        cap = arg(m, 6)
        assert cap in (25, 72)
        ap = next(row for row in aps if row['id'] == apid)
        recipient = ap.get('active', True) and cap in ap.get('capabilities', [25, 72]) and ap.get('role', 0) in (0, 1, 2, 3, 4, 6, 8)
        m.word(out + 8, int(recipient))
        selected[:] = [apid, cap]
        m.ret(0)

    m.handlers[SYM['apmngr_db_get_addr_by_capacity'][0]] = address
    m.handlers[SYM['serv_wtp_address_arg_destroy'][0]] = lambda: m.ret(0)

    def send(kind):
        apid, cap = selected
        assert cap == (72 if kind == '9d' else 25)
        result = -1 if [kind, apid] in failed else 0
        trace.append([kind, apid, result])
        m.ret(result)

    m.handlers[SYM['_wsta_intelligent_roam_set_wireless_network_mode_send'][0]] = lambda: send('9d')
    m.handlers[SYM['_wsta_intelligent_roam_ctl_packet_send'][0]] = lambda: send('57')

    def callback(u, pc, size, data):
        if pc in (SYM['_wstat_roam_update_wireless_network_mode_to_ap'][0], SYM['local_wsta_intelligent_roam_set_params_cb'][0]):
            callbacks.append(['9d' if pc == SYM['_wstat_roam_update_wireless_network_mode_to_ap'][0] else '57', int.from_bytes(u.mem_read(m.arg(0) + 16, 2), 'big'), int.from_bytes(u.mem_read(m.arg(0) + 18, 2), 'big')])
        if pc in returns:
            phase_results.append(u.reg_read(UC_MIPS_REG_V0))

    m.u.hook_add(UC_HOOK_CODE, callback)
    for at in m.calls - m.handlers.keys():
        if not any(a <= at < a + n for a, n in m.ranges):
            def trap(at=at):
                raise AssertionError(('unreviewed global mode callee', hex(at)))
            m.handlers[at] = trap
    # Build actual native linked lists. AP insertion and group movement own
    # their member ordering; helper invocations below are original code.
    m.run(0x51ad90, OBJECTS['g_apmngr_group_list'])
    assert m.word(OBJECTS['g_apmngr_group_list']) == OBJECTS['g_apmngr_group_list']
    assert m.word(OBJECTS['g_apmngr_group_list'] + 4) == OBJECTS['g_apmngr_group_list']
    for group in groups:
        at = group_table + group * 132
        m.u.mem_write(at + 12, group.to_bytes(2, 'big'))
        m.word(at + 16, 1)
        m.run(0x51ad90, at + 120)
        m.run(0x51b02c, OBJECTS['g_apmngr_group_list'], at)
    for ap in aps:
        at = ap_table + ap['id'] * 728
        m.word(at + 12, 1)
        m.u.mem_write(at + 16, ap['id'].to_bytes(2, 'big') + ap['group'].to_bytes(2, 'big'))
        m.word(at + 20, ap.get('role', 0))
        m.word(at + 28, 1)
        execute(m, '_apmngr_db_entry_group_insert', at)
    for apids, group in moves:
        m.u.mem_write(0x1d0000, b''.join(x.to_bytes(2, 'big') for x in apids))
        execute(m, 'apmngr_db_entry_group_join', 0x1d0000, len(apids), group)
    # check_cur_wireless_network_mode calls the global producer and starts
    # ACS immediately on a successful transition to1, even after AP failures.
    configured = bytearray(34)
    configured[0], configured[1] = mode, 3 - mode
    m.u.mem_write(OBJECTS['l_wsta_roam_cfg'], bytes(configured))
    result = execute(m, 'check_cur_wireless_network_mode', 1)
    assert result == 0
    assert trace[0] == ['reset_acs']
    assert (trace[-1] == ['start_acs']) == (mode == 1)
    kinds = [row[0] for row in trace if row[0] in ('9d', '57')]
    assert kinds == sorted(kinds, key=lambda value: value == '57')
    return dict(groups=groups, aps=aps, moves=moves, mode=mode, failed=failed,
                callbacks=callbacks, trace=trace, group_events=events,
                phase_results=phase_results, result=result)


def main():
    path, digest = IMAGES['v4']
    elf = ELF32BE(ROOT / path, digest)
    aps = [dict(id=7, group=0), dict(id=2, group=2), dict(id=5, group=2),
           dict(id=1, group=1), dict(id=8, group=1, role=7),
           dict(id=4, group=1, active=False), dict(id=6, group=2, capabilities=[25])]
    rows = [run(elf, [0, 2, 1], aps, moves, mode, failed)
            for mode in (1, 2)
            for moves in ([], [([2], 1)], [([2], 1), ([2], 2)])
            for failed in ([], [['9d', 7]], [['9d', 1]], [['57', 2]], [['9d', 1], ['57', 2]])]
    for mode in (1, 2):
        all_failed = [[kind, ap['id']] for kind in ('9d', '57') for ap in aps
                      if ap.get('active', True) and ap.get('role', 0) != 7
                      and (72 if kind == '9d' else 25) in ap.get('capabilities', [25, 72])]
        row = run(elf, [0, 2, 1], aps, [([2], 1)], mode, all_failed)
        assert row['phase_results'] == [1, 1] and row['result'] == 0
        row['all_senders_failed'] = True
        rows.append(row)
    anchors = [dict(name=n, address=hex(SYM[n][0]), size=SYM[n][1],
                    sha256=hashlib.sha256(elf.read(*SYM[n])).hexdigest()) for n in NAMES]
    list_anchors = [dict(address=hex(at), size=size, sha256=hashlib.sha256(elf.read(at, size)).hexdigest()) for at, size in LISTS]
    print(json.dumps(dict(scope=__doc__, binary_sha256=digest, anchors=anchors,
                          list_anchors=list_anchors, rows=rows), indent=2))


if __name__ == '__main__':
    main()
