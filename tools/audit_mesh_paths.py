#!/usr/bin/env python3
"""Bounded original Mesh callback execution, with explicit synthetic services.

Execute AC master ordering, Config role gates, WAN TLV/ACK selection, WAN
timer registration, pair-query eligibility and child RF copy flags; execute the AP's wired-uplink
gate in ARM. DBs, addresses, packet allocation/assembly, timers and sends are
substituted. No firmware service, kernel driver, device or socket is used.
"""
import hashlib
import json
from pathlib import Path
import struct

from unicorn import Uc, UC_ARCH_ARM, UC_MODE_ARM, UC_HOOK_CODE
from unicorn.arm_const import (UC_ARM_REG_PC, UC_ARM_REG_SP, UC_ARM_REG_LR,
                              UC_ARM_REG_R0, UC_ARM_REG_R1, UC_ARM_REG_R2)
from unicorn.mips_const import UC_MIPS_REG_A3, UC_MIPS_REG_SP
from audit_ap_reporting import ELF32
from audit_four_round_paths import Machine, IMAGES
from audit_master_send_order import symbols
from audit_mobility_firmware import ELF32BE

ROOT = Path(__file__).resolve().parents[1]
SYM = symbols()


def machine(elf, name):
    m = Machine(elf, [SYM[name]])
    m.handlers[0x406dd0] = lambda: m.ret(0)  # logging
    m.handlers[0x4073c0] = lambda: m.u.mem_write(m.arg(0), bytes(m.arg(2)))
    m.handlers[0x407230] = lambda: m.u.mem_write(m.arg(0), bytes(m.u.mem_read(m.arg(1), m.arg(2))))
    return m


def install(m, name, handler):
    m.handlers[SYM[name][0]] = handler


def run(m, name, *args):
    missing = m.calls - m.handlers.keys()
    assert not missing, (name, [hex(a) for a in missing])
    return m.run(SYM[name][0], *args)


def arg(m, n):
    if n < 3:
        return m.arg(n)
    if n == 3:
        return m.u.reg_read(UC_MIPS_REG_A3)
    return m.word(m.u.reg_read(UC_MIPS_REG_SP) + n * 4)


def master_vectors(elf):
    vectors = []
    for role in range(9):
        for recovery in (False, True):
            m = machine(elf, 'mesh_wtp_packet_send')
            trace, forced_switches = [], []
            def entry():
                out = m.arg(1)
                m.word(out + 0x14, role)
                m.u.mem_write(out + 0x10, bytes.fromhex('0001'))
                m.u.mem_write(out + 0x18, bytes.fromhex('0002'))
                m.u.mem_write(out + 0x48, bytes.fromhex('020000000001'))
                m.ret(0)
            install(m, 'apmngr_db_entry_get_by_id', entry)
            def collect():
                m.word(arg(m, 3), 1)
                m.u.mem_write(arg(m, 3) + 4, bytes.fromhex('0003'))
                m.ret(0)
            install(m, 'mesh_db_ap_entry_child_foreach_proc', collect)
            for name, value in [('mesh_db_mesh_enable_get', 1),
                                ('mesh_db_re_auto_add_state_get', int(recovery)),
                                ('mesh_db_re_auto_switch_get', 0),
                                ('mesh_db_bh_work_mode_get', 1)]:
                def get(value=value):
                    m.word(m.arg(0), value)
                    m.ret(0)
                install(m, name, get)
            install(m, 'mesh_db_mesh_wan_status_get', lambda: (m.u.mem_write(m.arg(0), b'\x02'), m.ret(0)))
            install(m, 'mesh_db_ap_entry_get', lambda: (m.u.mem_write(m.arg(1) + 0x34, b'\x01'), m.ret(0)))
            install(m, 'ap_mesh_switch_is_enable', lambda: m.ret(1))
            install(m, 'apmngr_db_ap_mesh_switch_update', lambda: (forced_switches.append([m.arg(0), m.arg(1)]), m.ret(0)))
            install(m, 'mesh_pkt_re_operation_request_send', lambda: (trace.append([11, m.arg(1)]), m.ret(0)))
            install(m, 'mesh_pkt_enable_request_send', lambda: (trace.append([21, m.arg(1)]), m.ret(0)))
            install(m, 'mesh_pkt_auto_switch_request_send', lambda: (trace.append([14, m.arg(1)]), m.ret(0)))
            install(m, 'mesh_pkt_bh_work_mode_send', lambda: (trace.append([23, m.arg(1)]), m.ret(0)))
            install(m, 'mesh_pkt_wan_status_request_send', lambda: (trace.append([24, m.arg(1)]), m.ret(0)))
            assert run(m, 'mesh_wtp_packet_send', 1) == 0
            expected = []
            if role in (1, 2, 3):
                expected += [[11, 0 if recovery else 1], [21, 1]]
            if role in (1, 2, 3, 4, 6, 8):
                expected += [[14, 1]]
            # Sender entries themselves apply their independent capability
            # and role filters. This trace records calls, not network sends.
            expected += [[23, 1], [24, 2]]
            assert trace == expected, (role, trace, expected)
            assert forced_switches == ([[1, 1]] if role in (2, 3) else [])
            vectors.append(dict(role=role, recovery=recovery, sender_calls=trace,
                                forced_switches=forced_switches))
    return vectors


def wan_vectors(elf):
    vectors = []
    for value in (0, 1, 2, 3, 4, 255):
        for eligible in (False, True):
            m = machine(elf, 'mesh_pkt_wan_status_request_send')
            filters, records, sends = [], [], []
            for name in ('serv_wtp_address_arg_init', 'serv_wtp_address_arg_destroy',
                         'cw_priv_mesh_private_control_sub_ele_free', 'cw_pkt_buf_destroy',
                         'cw_parsed_pkt_destroy', 'cw_service_msg_add',
                         'capwap_packet_assemble', 'mesh_pkt_dump'):
                install(m, name, lambda: m.ret(0))
            m.handlers[0x51ad88] = lambda: m.ret(0)
            install(m, 'cw_pkt_buf_create', lambda: m.ret(0x110000))
            install(m, 'cw_parsed_pkt_create', lambda: m.ret(0x111000))
            def address():
                filters.append([arg(m, i) for i in range(2, 8)])
                m.word(m.arg(1) + 8, int(eligible))
                m.ret(0)
            install(m, 'apmngr_db_get_addr_by_sub_capacity', address)
            install(m, 'cw_priv_mesh_private_control_add', lambda: (records.append([m.arg(1), m.u.mem_read(m.arg(2), 1)[0]]), m.ret(0)))
            install(m, 'serv_packet_send', lambda: (sends.append(m.arg(2)), m.ret(0)))
            result = run(m, 'mesh_pkt_wan_status_request_send', 1, value)
            assert result == (0xffffffff if value > 3 else 0)
            if value <= 3:
                assert filters == [[1, 1, 0xe0000, 44, 1, 2]], filters
            assert records == ([[24, value]] if value <= 3 and eligible else [])
            assert sends == ([1] if records else [])  # ACK required
            vectors.append(dict(status=value, eligible=eligible, records=records, expect_reply=sends))
    return vectors


def wan_timer(elf):
    m = machine(elf, 'mesh_wan_status_send_interval')
    sent, timers = [], []
    install(m, 'mesh_db_mesh_wan_status_get', lambda: (m.u.mem_write(m.arg(0), b'\x02'), m.ret(0)))
    install(m, 'mesh_pkt_wan_status_request_send_to_all', lambda: (sent.append(m.arg(0)), m.ret(0)))
    m.handlers[0x408340] = lambda: (timers.append([m.arg(0), m.arg(2)]), m.ret(1))
    run(m, 'mesh_wan_status_send_interval')
    assert sent == [2] and timers == [[600, SYM['mesh_wan_status_send_interval'][0]]]
    return dict(sent=sent, timers=timers)


def config_roles(elf):
    vectors = []
    for role in range(9):
        m = machine(elf, '_mesh_pkt_config_status_req_listen')
        records = []
        def entry():
            m.word(m.arg(1) + 0x14, role)
            m.word(m.arg(1) + 0x254, 0x1000)
            m.ret(0)
        install(m, 'apmngr_db_entry_get_by_mac', entry)
        for name in ('mesh_db_backhaul_info_get', 'mesh_db_web_password_get',
                     'cw_priv_mesh_private_control_sub_ele_free', 'mesh_pkt_dump',
                     'cw_service_msg_add'):
            install(m, name, lambda: m.ret(0))
        install(m, 'mesh_db_policy_get', lambda: m.ret(0))
        install(m, 'mesh_db_policy_mask_get', lambda: m.ret(0))
        install(m, 'apmngr_db_get_sub_capability_idx', lambda: m.ret(0))
        install(m, 'cw_priv_mesh_private_control_add', lambda: (records.append(m.arg(1)), m.ret(0)))
        for at in (0x407920, 0x407b90, 0x4081e0, 0x51ad88):
            m.handlers[at] = lambda: m.ret(0)  # bounded strings, empty synthetic credentials
        run(m, '_mesh_pkt_config_status_req_listen', 0x100000, 0x101000, 0x102000)
        assert records == ([15, 10] if role in (1, 2, 3, 4, 6, 8) else []), (role, records)
        vectors.append(dict(role=role, records=records))
    return vectors


def pair_query_vectors(elf):
    vectors = []
    for role in range(9):
        for known in (False, True):
            for kind in (0, 1, 7):
                for automatic in (False, True):
                    for temporary in (False, True):
                        m = machine(elf, '_mesh_pkt_wtp_event_req_listen')
                        def unreviewed():
                            raise AssertionError('unreviewed service called by Mesh query')
                        for target in m.calls - m.handlers.keys():
                            m.handlers[target] = unreviewed
                        request, source, query = 0x100000, 0x101000, 0x103000
                        m.u.mem_write(query, bytes.fromhex('020000000002') + bytes([kind]))
                        records, sends = [], []
                        install(m, 'cw_msg_ele_priv_val_get_from_pkt', lambda: m.ret(0x104000))
                        install(m, 'mesh_pkt_dump', lambda: m.ret(0))
                        install(m, 'cw_priv_mesh_private_control_get', lambda: m.ret(query if m.arg(1) == 12 else 0))
                        def entry():
                            if m.arg(0) == query:
                                m.ret(0 if known else -1)
                            else:
                                assert m.arg(0) == source
                                m.word(m.arg(1) + 0x14, role)
                                m.u.mem_write(m.arg(1) + 0x10, bytes.fromhex('0001'))
                                m.u.mem_write(m.arg(1) + 0x18, bytes.fromhex('0002'))
                                m.ret(0)
                        install(m, 'apmngr_db_entry_get_by_mac', entry)
                        install(m, 'mesh_db_mesh_enable_get', lambda: (m.word(m.arg(0), 1), m.ret(0)))
                        install(m, 'mesh_db_discover_state_get', lambda: m.ret(0))
                        install(m, 'mesh_db_re_auto_switch_get', lambda: (m.word(m.arg(0), int(automatic)), m.ret(0)))
                        install(m, 'mesh_db_ap_entry_get', lambda: (m.u.mem_write(m.arg(1) + 0x34, bytes([int(temporary)])), m.ret(0)))
                        # Explicitly fail send helpers: the native reply still
                        # reflects eligibility and attempts both destinations.
                        install(m, 'mesh_pkt_re_add_tmp_request_send', lambda: (sends.append([m.arg(0), arg(m, 3)]), m.ret(-1)))
                        install(m, 'cw_priv_mesh_private_control_add', lambda: (records.append([m.arg(1), m.word(m.arg(2) + 8)]), m.ret(0)))
                        install(m, 'cw_priv_mesh_private_control_sub_ele_free', lambda: m.ret(0))
                        install(m, 'cw_service_msg_add', lambda: m.ret(0))
                        m.handlers[0x51ad88] = lambda: m.ret(0)
                        run(m, '_mesh_pkt_wtp_event_req_listen', request, source, 0x102000)
                        eligible_role = role in (1, 2, 3, 4, 6, 8)
                        permit = known and (kind == 1 or automatic or temporary)
                        assert records == ([[13, int(not permit)]] if eligible_role else []), (role, records)
                        targets = []
                        if eligible_role and permit:
                            targets = [[1, 60]]
                            if role in (4, 6, 8):
                                targets += [[2, 60]]
                        assert sends == targets, (role, sends, targets)
                        vectors.append(dict(role=role, known=known, kind=kind, automatic=automatic,
                                            temporary=temporary, reply=records, temporary_grants=sends))
    return vectors


def ap_wired_gate():
    elf = ELF32(ROOT / '.local/ac100/ap-report-review/xap3007-rootfs/bin/dms')
    assert hashlib.sha256(elf.data).hexdigest() == '18a94b5513a50f71151c6a95b8871125fa2b641000f9b14c0a95690dee75ff51'
    sym = {v[3]: int(v[0], 16) for l in (ROOT / '.local/ac100/ap-report-review/xap3007-dms-symbols.txt').read_text().splitlines() if len(v := l.split()) == 4}
    vectors = []
    for wired in (False, True):
        for band in (0, 1, 2, 255):
            vm = Uc(UC_ARCH_ARM, UC_MODE_ARM)
            vm.mem_map(0, 0x1000000)
            for va, offset, length in elf.loads:
                vm.mem_write(va, elf.data[offset:offset + length])
            handlers = {sym['self_device_uplink_wired']: int(wired),
                        sym['bh_db_get_connected_band']: 0,
                        sym['dbgPrintfMaskCheck']: 0}
            def hook(u, at, size, data):
                if at in handlers:
                    u.reg_write(UC_ARM_REG_R0, handlers[at])
                    u.reg_write(UC_ARM_REG_PC, u.reg_read(UC_ARM_REG_LR))
                else:
                    assert 0x14aad0 <= at < 0x14ad54, hex(at)
            vm.hook_add(UC_HOOK_CODE, hook)
            vm.reg_write(UC_ARM_REG_SP, 0xf00000)
            vm.reg_write(UC_ARM_REG_LR, 0xeffffc)
            vm.reg_write(UC_ARM_REG_R0, band)
            vm.emu_start(0x14aad0, 0xeffffc, count=1000)
            assert vm.reg_read(UC_ARM_REG_PC) == 0xeffffc
            result = vm.reg_read(UC_ARM_REG_R0)
            assert result == int(not wired and band < 2)
            vectors.append(dict(wired=wired, band=band, build_wireless_backhaul=bool(result)))
    return vectors


def rf_copy_flags(elf):
    vectors = []
    address, size = 0x4bde50, 632
    for band in (0, 1):
        for copy_rf in (False, True):
            for ax in (False, True):
                m = Machine(elf, [(address, size)])
                m.handlers[0x4073c0] = lambda: m.u.mem_write(m.arg(0), bytes(m.arg(2)))
                m.handlers[0x406dd0] = lambda: m.ret(0)
                row, ap = 0x100000, 0x101000
                initial = bytearray(84)
                initial[8:11] = bytes([band, 6 if band == 0 else 7, 0])
                initial[12:14] = struct.pack('>H', 1)
                initial[25] = 10
                m.u.mem_write(row, bytes(initial))
                def capabilities():
                    out = arg(m, 3)
                    m.word(out + 4, 0)  # no AC
                    m.word(out + 8, int(ax))
                    m.word(out + 12, 0)  # no160 MHz
                    m.u.mem_write(out + 0x1e, struct.pack('>H', 64))
                    m.ret(0)
                install(m, 'apdb_get_radio_by_id', capabilities)
                install(m, '_uac_rdmngr_check_rd_chnl', lambda: m.ret(1))
                install(m, 'rdmngr_db_rd_cfg_changed_by_mesh', lambda: m.ret(0))
                assert not (m.calls - m.handlers.keys())
                for i, value in enumerate((3, 128, ap, 1, int(copy_rf), 1), 4):
                    m.word(0x1f0000 + i * 4, value)
                m.u.reg_write(UC_MIPS_REG_A3, 40)
                result = m.run(address, row, 10 if band == 0 else 11, 5)
                assert result == 0
                got = bytes(m.u.mem_read(row, 84))
                expected = bytearray(initial)
                expected[26:28] = struct.pack('>H', 64)
                if copy_rf:
                    expected[9] = (10 if band == 0 else 11) if ax else (6 if band == 0 else 7)
                    expected[10] = 2
                    expected[12:14] = struct.pack('>H', 40)
                    expected[25] = 3
                assert got == bytes(expected), (band, copy_rf, ax, got.hex(), expected.hex())
                vectors.append(dict(band=band, copy_rf=copy_rf, ax=ax, before=bytes(initial).hex(), after=got.hex()))
    return vectors


def main():
    elf = ELF32BE(ROOT / IMAGES['v4'][0], IMAGES['v4'][1])
    reviewed = ['mesh_wtp_packet_send', 'mesh_wan_status_send_interval',
                'mesh_pkt_wan_status_request_send', '_mesh_pkt_config_status_req_listen',
                '_mesh_pkt_wtp_event_req_listen', 'mesh_global_config_init',
                'mesh_jcs_global_set', 'mesh_jcs_wan_status_set',
                'mesh_pkt_backhaul_request_send', 'mesh_pkt_web_password_request_send',
                'mesh_pkt_auto_switch_request_send', 'mesh_cb_for_ap_cap_change',
                'mesh_cb_for_ap_role_change', '_mesh_sync_rf_entry_to_re_cb',
                'mesh_set_rd_cfg_to_re_handle', 'mesh_pkt_tmp_re_roam_timer_start',
                '_mesh_tmp_re_roam_timer_timeout']
    anchors = [dict(name=name, address=hex(SYM[name][0]), size=SYM[name][1],
                    sha256=hashlib.sha256(elf.read(*SYM[name])).hexdigest())
               for name in reviewed]
    return dict(scope=__doc__, ac_sha256=elf.sha256,
                ac_anchors=anchors,
                rf_leaf=dict(address='0x4bde50', size=632,
                             sha256=hashlib.sha256(elf.read(0x4bde50, 632)).hexdigest()),
                ap_sha256='18a94b5513a50f71151c6a95b8871125fa2b641000f9b14c0a95690dee75ff51',
                ap_wired_gate_address='0x14aad0',
                master=master_vectors(elf), wan=wan_vectors(elf),
                wan_timer=wan_timer(elf), config=config_roles(elf),
                pair_queries=pair_query_vectors(elf),
                rf_copy_flags=rf_copy_flags(elf),
                ap_wired=ap_wired_gate())


if __name__ == '__main__':
    print(json.dumps(main(), ensure_ascii=False, indent=2))
