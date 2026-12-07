#!/usr/bin/env python3
"""Bounded original Mesh callback execution, with explicit synthetic services.

Execute AC master ordering, Config role gates, WAN TLV/ACK selection, WAN
timer registration, pair-query eligibility, discovery/recovery, candidate DB
updates, global/local setters, the local DB byte write, delete coordination
and child RF copy flags; execute the AP's wired-uplink
gate in ARM. Other DBs, addresses, allocation/assembly, JSON, timers and sends are
substituted. No firmware service, kernel driver, device or socket is used.
"""
import hashlib
import json
from pathlib import Path
import struct

from unicorn import Uc, UC_ARCH_ARM, UC_MODE_ARM, UC_HOOK_CODE
from unicorn.arm_const import (UC_ARM_REG_PC, UC_ARM_REG_SP, UC_ARM_REG_LR,
                              UC_ARM_REG_R0, UC_ARM_REG_R1, UC_ARM_REG_R2)
from unicorn.mips_const import UC_MIPS_REG_A3, UC_MIPS_REG_SP, UC_MIPS_REG_PC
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


def master_vectors(elf, failure=None, enabled=1, temporary=1):
    vectors = []
    for role in range(9):
        for recovery in (False, True):
            m = machine(elf, 'mesh_wtp_packet_send')
            trace, forced_switches, ordered = [], [], []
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
            for name, value in [('mesh_db_mesh_enable_get', enabled),
                                ('mesh_db_re_auto_add_state_get', int(recovery)),
                                ('mesh_db_re_auto_switch_get', 0),
                                ('mesh_db_bh_work_mode_get', 1)]:
                def get(value=value):
                    m.word(m.arg(0), value)
                    m.ret(0)
                install(m, name, get)
            install(m, 'mesh_db_mesh_wan_status_get', lambda: (m.u.mem_write(m.arg(0), b'\x02'), m.ret(0)))
            install(m, 'mesh_db_ap_entry_get', lambda: (m.u.mem_write(m.arg(1) + 0x34, bytes([temporary])), m.ret(0)))
            install(m, 'ap_mesh_switch_is_enable', lambda: m.ret(enabled))
            def update():
                forced_switches.append([m.arg(0), m.arg(1)])
                ordered.append(['store_local', m.arg(0), m.arg(1)])
                m.ret(0)
            install(m, 'apmngr_db_ap_mesh_switch_update', update)
            for name, typ in [('mesh_pkt_re_operation_request_send', 11), ('mesh_pkt_enable_request_send', 21),
                              ('mesh_pkt_auto_switch_request_send', 14), ('mesh_pkt_bh_work_mode_send', 23),
                              ('mesh_pkt_wan_status_request_send', 24)]:
                def send(typ=typ):
                    trace.append([typ, m.arg(1)])
                    ordered.append(['send', typ, m.arg(1)])
                    m.ret(-1 if failure == typ else 0)
                install(m, name, send)
            result = run(m, 'mesh_wtp_packet_send', 1)
            expected = []
            if role in (1, 2, 3):
                expected += [[11, 0 if recovery else 1], [21, enabled]]
            if role in (1, 2, 3, 4, 6, 8):
                expected += [[14, temporary]]
            # Sender entries themselves apply their independent capability
            # and role filters. This trace records calls, not network sends.
            expected += [[23, 1], [24, 2]]
            failed = failure in [r[0] for r in expected]
            if failed:
                expected = expected[:next(i for i, r in enumerate(expected) if r[0] == failure)+1]
            assert result == (0xffffffff if failed else 0)
            assert trace == expected, (role, trace, expected)
            assert forced_switches == ([[1, 1]] if enabled and role in (2, 3) and failure != 11 else [])
            expected_order = [['send', *row] for row in expected]
            if forced_switches:
                expected_order.insert(1, ['store_local', 1, 1])
            assert ordered == expected_order, (role, failure, ordered, expected_order)
            vectors.append(dict(role=role, recovery=recovery, sender_calls=trace,
                                forced_switches=forced_switches, ordered_calls=ordered))
            if failure is not None:
                vectors[-1]['submission_failure'] = failure
            if not enabled:
                vectors[-1]['global_enabled'] = 0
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


def stub_tail(m, name, handler):
    at = SYM[name][0]
    m.calls.add(at)
    m.u.mem_write(at, bytes.fromhex('03e0000800000000'))
    m.handlers[at] = handler


def discovery_timers(elf):
    results = []
    for old in (-1, 7):
        m = machine(elf, 'mesh_start_re_auto_add_proc')
        events = []
        m.word(0x731a90, old & 0xffffffff)
        install(m, 'mesh_db_re_auto_add_state_set', lambda: (events.append(['recovery', m.arg(0)]), m.ret(0)))
        m.handlers[0x408060] = lambda: (events.append(['cancel', m.arg(0)]), m.ret(0))
        m.handlers[0x408340] = lambda: (events.append(['timer', m.arg(0), m.arg(2)]), m.ret(9))
        assert run(m, 'mesh_start_re_auto_add_proc') == 0
        expected = [['recovery', 1]] + ([] if old == -1 else [['cancel', 7]]) + [['timer', 60, SYM['mesh_re_auto_add_wait_time_out'][0]]]
        assert events == expected and m.word(0x731a90) == 9, events
        results.append(dict(path='recovery_wait', previous=old, events=events))
    for enabled in (0, 1):
        m = machine(elf, 'mesh_re_auto_add_wait_time_out')
        starts = []
        install(m, 'mesh_db_re_auto_add_state_get', lambda: (m.word(m.arg(0), enabled), m.ret(0)))
        install(m, 'mesh_start_discover', lambda: (starts.append(True), m.ret(0)))
        run(m, 'mesh_re_auto_add_wait_time_out')
        assert bool(starts) == bool(enabled)
        results.append(dict(path='wait_callback', enabled=enabled, start=bool(starts)))
    for previous in (0, 1, 2):
        for count in (0, 1):
            m = machine(elf, 'mesh_start_discover')
            events = []
            for at in (0x731a94, 0x731a98, 0x731a9c):
                m.word(at, 0xffffffff)
            install(m, 'mesh_db_discover_state_get', lambda: m.ret(previous))
            install(m, 'mesh_db_discover_state_set', lambda: (events.append(['state', m.arg(0)]), m.ret(0)))
            install(m, 'mesh_db_discover_list_clear', lambda: (events.append(['clear']), m.ret(0)))
            install(m, 'mesh_pkt_discover_request_send_with_check', lambda: (m.word(m.arg(1), count), events.append(['discover', m.arg(0)]), m.ret(0)))
            m.handlers[0x408060] = lambda: m.ret(0)
            m.handlers[0x408340] = lambda: (events.append(['timer', m.arg(0), m.arg(2)]), m.ret(9))
            result = run(m, 'mesh_start_discover')
            expected = ([['state', 0], ['clear']] if previous else []) + [['discover', 1]]
            if count:
                expected += [['timer', 120, SYM['mesh_stop_discover_time'][0]], ['state', 1]]
            assert events == expected and result == (0 if count else 0xfffffffe), (events, result)
            results.append(dict(path='start_scan', previous=previous, count=count, events=events))
    m = machine(elf, 'mesh_stop_discover_time')
    events = []
    install(m, 'mesh_db_discover_state_set', lambda: (events.append(['state', m.arg(0)]), m.ret(0)))
    install(m, 'mesh_db_discover_list_idle_state_refresh_by_timeout', lambda: (events.append(['idle_expired']), m.ret(0)))
    install(m, 'mesh_db_discover_list_pair_state_refresh_by_timeout', lambda: m.ret(0))
    install(m, 'mesh_db_discover_list_clear', lambda: m.ret(0))
    m.handlers[0x408060] = lambda: m.ret(0)
    m.handlers[0x408340] = lambda: (events.append(['timer', m.arg(0), m.arg(2)]), m.ret(9))
    stub_tail(m, 'mesh_db_re_auto_add_state_set', lambda: (events.append(['recovery', m.arg(0)]), m.ret(0)))
    run(m, 'mesh_stop_discover_time')
    assert events == [['state', 2], ['idle_expired'], ['timer', 30, SYM['mesh_clear_pairing_discover_list'][0]], ['timer', 300, SYM['mesh_clear_discover_list'][0]], ['recovery', 0]], events
    results.append(dict(path='scan_expiry', events=events))
    return results


def discovery_states_and_links(elf):
    results = []
    for name, source, target in [('mesh_db_discover_list_idle_state_refresh_by_timeout', 0, 4),
                                  ('mesh_db_discover_list_pair_state_refresh_by_timeout', 1, 3)]:
        m = machine(elf, name)
        m.handlers[0x4082d0] = lambda: m.ret(0)
        m.handlers[0x407f30] = lambda: m.ret(0)
        m.handlers[0x4081b0] = lambda: m.ret(0x100000)
        m.handlers[0x408680] = lambda: m.ret(0)
        for state in range(6):
            m.word(0x100064, state)
            run(m, name)
            actual = m.word(0x100064)
            assert actual == (target if state == source else state)
            results.append(dict(path=name, before=state, after=actual))
    m = machine(elf, '_mesh_db_discover_link_info_compare')
    for atype in (0, 1, 2):
        for btype in (0, 1, 2):
            for arssi in (-90, -50):
                for brssi in (-90, -40):
                    m.u.mem_write(0x100004, bytes([atype, arssi & 255]))
                    m.u.mem_write(0x101004, bytes([btype, brssi & 255]))
                    actual = run(m, '_mesh_db_discover_link_info_compare', 0x100000, 0x101000)
                    expected = 1 if atype == 1 and btype == 2 else -1 if atype == 2 and btype == 1 else (arssi > brssi) - (arssi < brssi)
                    assert actual == expected & 0xffffffff
                    results.append(dict(path='link_compare', a=[atype, arssi], b=[btype, brssi], result=expected))
    return results


def recovery_auto_pair(elf):
    results = []
    for recovery in (0, 1):
        for state in (0, 1, 2):
            m = machine(elf, '_mesh_auto_pair_task')
            sleeps, sent, paired = [], [], []
            def sleep():
                assert m.arg(0) == 1
                sleeps.append(1)
                if len(sleeps) == 2:
                    m.u.reg_write(UC_MIPS_REG_PC, 0x1ffff0)
            m.handlers[0x407b10] = sleep
            install(m, 'mesh_db_re_auto_add_state_get', lambda: (m.word(m.arg(0), recovery), m.ret(0)))
            install(m, 'mesh_db_discover_state_get', lambda: m.ret(state))
            def candidates():
                assert m.arg(2) == 0 and arg(m, 3) == 1
                m.u.mem_write(m.arg(0), bytes.fromhex('020000000011'))
                m.word(m.arg(1), 1)
                m.ret(0)
            install(m, 'mesh_db_discover_list_get', candidates)
            install(m, 'apmngr_db_entry_get_by_mac', lambda: (m.u.mem_write(m.arg(1) + 0x18, bytes.fromhex('002a')), m.ret(0)))
            install(m, 'mesh_pkt_re_operation_request_send', lambda: (sent.append([m.arg(0), m.arg(1), bytes(m.u.mem_read(m.arg(2), 6)).hex(), arg(m, 3)]), m.ret(0)))
            install(m, 'mesh_db_discover_pair_state_update', lambda: (paired.append([m.arg(1), m.arg(2)]), m.ret(0)))
            run(m, '_mesh_auto_pair_task')
            active = recovery == state == 1
            assert sent == ([[42, 1, '020000000011', 0]] if active else [])
            assert paired == ([[1, 1]] if active else [])
            results.append(dict(recovery=recovery, state=state, sends=sent, pair_updates=paired))
    return results


def discovery_event_branch(elf):
    results = []
    for state in (0, 1, 2):
        for present in (False, True):
            m = machine(elf, '_mesh_pkt_wtp_event_req_listen')
            def unexpected():
                raise AssertionError('unreviewed service in discovery event branch')
            for at in m.calls - m.handlers.keys():
                m.handlers[at] = unexpected
            source, discovery, statuses, row = 0x101000, 0x103000, 0x104000, 0x105000
            # Empty discovery list still selects the discovery branch. The
            # ordinary status independently requests pairing when not scanning.
            m.u.mem_write(statuses, bytes.fromhex('00010000') + struct.pack('>I', row))
            m.u.mem_write(row, bytes.fromhex('02000000001101000000000001000000'))
            sent = []
            install(m, 'cw_msg_ele_priv_val_get_from_pkt', lambda: m.ret(0x106000))
            install(m, 'mesh_pkt_dump', lambda: m.ret(0))
            install(m, 'mesh_db_mesh_enable_get', lambda: (m.word(m.arg(0), 1), m.ret(0)))
            install(m, 'mesh_db_discover_state_get', lambda: m.ret(state))
            def entry():
                assert m.arg(0) == source
                m.word(m.arg(1) + 0x14, 1)
                m.u.mem_write(m.arg(1) + 0x10, bytes.fromhex('002a'))
                m.ret(0)
            install(m, 'apmngr_db_entry_get_by_mac', entry)
            install(m, 'cw_priv_mesh_private_control_get', lambda: m.ret(
                discovery if m.arg(1) == 1 and present else statuses if m.arg(1) == 0x16 else 0))
            install(m, 'mesh_pkt_re_operation_request_send', lambda: (
                sent.append([m.arg(0), m.arg(1), bytes(m.u.mem_read(m.arg(2), 6)).hex(), arg(m, 3)]), m.ret(0)))
            run(m, '_mesh_pkt_wtp_event_req_listen', 0x100000, source, 0x102000)
            expected = [] if state == 1 and present else [[42, 1, '020000000011', 0]]
            assert sent == expected, (state, present, sent)
            results.append(dict(state=state, discovery_present=present, sends=sent))
    return results


def recovery_candidate_filter(elf):
    results = []
    for known in (False, True):
        for same_cap in (False, True):
            for state in (0, 1):
                m = machine(elf, 'mesh_db_discover_list_get')
                node, link, out, count = 0x100000, 0x101000, 0x102000, 0x103000
                m.u.mem_write(node + 12, bytes.fromhex('020000000011'))
                m.word(node + 100, state)
                m.u.mem_write(link + 12, struct.pack('>H', 42 if same_cap else 43))
                m.handlers[0x4082d0] = lambda: m.ret(0)
                m.handlers[0x407f30] = lambda: m.ret(0)
                m.handlers[0x407fe0] = lambda: m.ret(1)
                m.handlers[0x4081b0] = lambda: m.ret(link if m.arg(0) == node + 0x58 else node)
                m.handlers[0x408680] = lambda: m.ret(0)
                install(m, 'apmngr_db_entry_get_by_mac', lambda: (
                    m.u.mem_write(m.arg(1) + 0x18, bytes.fromhex('002a')), m.ret(0 if known else -1)))
                m.u.reg_write(UC_MIPS_REG_A3, 1)
                run(m, 'mesh_db_discover_list_get', out, count, 0)
                selected = m.word(count)
                assert selected == int(known and same_cap and state == 0)
                if selected:
                    assert bytes(m.u.mem_read(out, 6)).hex() == '020000000011'
                results.append(dict(known=known, former_cap_link=same_cap, state=state, selected=selected))
    return results


class DiscoveryDBProbe:
    """Original candidate/link updates with explicit allocation/list/hash stubs."""
    def __init__(self, elf):
        self.m = machine(elf, 'mesh_db_discover_list_add')
        self.lists, self.entry, self.next_alloc = {}, 0, 0x110000
        m = self.m
        compare = SYM['_mesh_db_discover_link_info_compare']
        m.ranges.append(compare)
        m.u.mem_write(compare[0], elf.read(*compare))
        install(m, '_mesh_db_discover_link_info_compare', lambda: None)  # executes original range
        m.handlers[0x4082d0] = lambda: m.ret(0)
        m.handlers[0x407f30] = lambda: m.ret(0)
        m.handlers[0x407fa0] = lambda: m.ret(self.entry)
        def allocate():
            at = self.next_alloc
            self.next_alloc += (m.arg(0) + 15) & ~15
            m.ret(at)
        m.handlers[0x408450] = allocate
        m.handlers[0x51ad88] = lambda: self.lists.setdefault(m.arg(0), [])
        def hash_insert():
            self.entry = m.arg(1)
            m.ret(0)
        m.handlers[0x408380] = hash_insert
        m.handlers[0x4081b0] = lambda: m.ret(next(iter(self.lists.get(m.arg(0), [])), 0))
        def next_node():
            node = m.arg(0)
            for nodes in self.lists.values():
                if node in nodes:
                    index = nodes.index(node) + 1
                    m.ret(nodes[index] if index < len(nodes) else 0)
                    return
            raise AssertionError(('unmapped list node', hex(node)))
        m.handlers[0x408680] = next_node
        def remove():
            for nodes in self.lists.values():
                if m.arg(0) in nodes:
                    nodes.remove(m.arg(0))
                    return
            raise AssertionError('removing unknown node')
        m.handlers[0x408500] = remove
        m.handlers[0x4086b0] = lambda: self.lists.setdefault(m.arg(0), []).append(m.arg(1))
        def insert():
            for nodes in self.lists.values():
                if m.arg(0) in nodes:
                    nodes.insert(nodes.index(m.arg(0)), m.arg(1))
                    return
            raise AssertionError('inserting before unknown node')
        m.handlers[0x408170] = insert
        def strncpy():
            src = bytes(m.u.mem_read(m.arg(1), m.arg(2))).split(b'\0', 1)[0]
            m.u.mem_write(m.arg(0), src.ljust(m.arg(2), b'\0'))
        m.handlers[0x407920] = strncpy
        m.handlers[0x407df0] = lambda: m.ret(0)

    def update(self, cap, kind, rssi, product=1, allowed=1):
        m = self.m
        mac, model, hw, info = 0x100000, 0x100100, 0x100200, 0x100300
        m.u.mem_write(mac, bytes.fromhex('020000000011'))
        m.u.mem_write(model, b'AP\0' + bytes(61))
        m.u.mem_write(hw, b'\x01\x00')
        m.u.mem_write(info, struct.pack('>HHBB', cap, cap, kind, rssi & 255) + bytes(6))
        m.u.reg_write(UC_MIPS_REG_A3, product)
        for n, value in enumerate((2, allowed, info), 4):
            m.word(0x1f0000 + n * 4, value)
        assert run(m, 'mesh_db_discover_list_add', mac, model, hw) == 0
        return self.snapshot()

    def snapshot(self):
        m = self.m
        links = []
        for at in self.lists[self.entry + 0x58]:
            cap, parent, kind, rssi = struct.unpack('>HHBb', bytes(m.u.mem_read(at + 12, 6)))
            links.append(dict(cap=cap, kind=kind, rssi=rssi, selected=bool(m.u.mem_read(at + 24, 1)[0])))
        return dict(state=m.word(self.entry + 100), product=m.u.mem_read(self.entry + 0x55, 1)[0], links=links)


def discovery_database_updates(elf):
    results = []
    p = DiscoveryDBProbe(elf)
    for cap, kind, rssi in [(1, 2, -80), (2, 2, -60), (3, 2, -40)]:
        results.append(dict(input=[cap, kind, rssi], after=p.update(cap, kind, rssi)))
    assert [v['cap'] for v in results[-1]['after']['links']] == [2, 3, 1]
    # Manual selections survive a better same-CAP update. A new wired CAP
    # clears the existing selections and is placed before the last weaker
    # path, rather than assuming a conventional globally sorted container.
    first = p.lists[p.entry + 0x58][0]
    p.m.u.mem_write(first + 24, b'\x01')
    for cap, kind, rssi in [(2, 2, -50), (4, 1, -90)]:
        results.append(dict(input=[cap, kind, rssi], after=p.update(cap, kind, rssi)))
    assert next(v for v in results[-2]['after']['links'] if v['cap'] == 2)['selected']
    assert not any(v['selected'] for v in results[-1]['after']['links'])
    assert [v['cap'] for v in results[-1]['after']['links']] == [3, 2, 4, 1]
    # Weak same-CAP paths cannot replace permission metadata; a stronger
    # denied path sets forbidden5 and later allowed paths do not reset it.
    for cap, kind, rssi, product, allowed in [(2, 2, -80, 0, 0), (2, 2, -45, 0, 0), (2, 2, -30, 1, 1)]:
        results.append(dict(input=[cap, kind, rssi, product, allowed], after=p.update(cap, kind, rssi, product, allowed)))
    assert [v['after']['state'] for v in results[-3:]] == [0, 5, 5]
    return results


def discovery_selection_and_collection(elf):
    results = []
    for types in ((1, 2), (2, 1), (2, 2)):
        for target in (1, 2, 3):
            m = machine(elf, 'mesh_db_discover_select_cap_set')
            entry, a, b = 0x100000, 0x101000, 0x102000
            for at, cap, kind in ((a, 1, types[0]), (b, 2, types[1])):
                m.u.mem_write(at + 12, struct.pack('>HHB', cap, cap, kind))
            m.handlers[0x4082d0] = lambda: m.ret(0)
            m.handlers[0x407f30] = lambda: m.ret(0)
            m.handlers[0x407fa0] = lambda: m.ret(entry)
            m.handlers[0x4081b0] = lambda: m.ret(a)
            m.handlers[0x408680] = lambda: m.ret(b if m.arg(0) == a else 0)
            actual = run(m, 'mesh_db_discover_select_cap_set', 0x103000, target, 1)
            allowed = types[0] != 1 and (target == 1 or target == 2 and types[1] != 1)
            assert actual == (0 if allowed else 0xffffffff)
            flags = [m.u.mem_read(at + 24, 1)[0] for at in (a, b)]
            assert flags == [int(allowed and target == cap) for cap in (1, 2)]
            results.append(dict(path='select_cap', types=types, target=target, result=actual, flags=flags))
    for state in (0, 1, 5):
        for flags in (0, 1, 2, 3):
            for full in (False, True):
                m = machine(elf, '_mesh_collect_pair_list')
                entry, a, b, context, groups = 0x100000, 0x101000, 0x102000, 0x103000, 0x110000
                m.word(entry + 100, state)
                m.u.mem_write(entry + 12, bytes.fromhex('020000000011'))
                for at, cap in ((a, 1), (b, 2)):
                    m.u.mem_write(at + 12, struct.pack('>H', cap))
                    m.u.mem_write(at + 24, bytes([int(bool(flags & (1 << (cap - 1))))]))
                    m.word(groups + cap * 0x140 + 16, 50 if full else 0)
                m.word(context + 12, groups)
                appended = []
                m.handlers[0x4081b0] = lambda: m.ret(a)
                m.handlers[0x408680] = lambda: m.ret(b if m.arg(0) == a else 0)
                m.handlers[0x4086b0] = lambda: appended.append(m.arg(1))
                actual = run(m, '_mesh_collect_pair_list', entry, context)
                selected = 2 if flags == 2 else 1
                assert actual == (2 if full and state == 0 else 0)
                assert appended == ([groups + selected * 0x140] if state == 0 and not full else [])
                if appended:
                    assert m.word(appended[0] + 12) == selected and m.word(appended[0] + 16) == 1
                    assert bytes(m.u.mem_read(appended[0] + 20, 6)).hex() == '020000000011'
                results.append(dict(path='collect_pair', state=state, selected_flags=flags, full=full,
                                    chosen_cap=selected if appended else None, result=actual))
    return results


def discovery_join_and_empty_destination(elf):
    results = []
    for role in range(9):
        for state in (0, 1, 5):
            m = machine(elf, 'mesh_cb_for_ap_join')
            paired, added = [], []
            entry = 0x100000
            m.word(entry + 0x14, role)
            m.u.mem_write(entry + 0x10, bytes.fromhex('002a'))
            m.u.mem_write(entry + 0x18, bytes.fromhex('002b'))
            install(m, 'mesh_db_discover_entry_get', lambda: (m.word(m.arg(1) + 100, state), m.ret(0)))
            install(m, 'mesh_db_discover_pair_state_update', lambda: (paired.append([m.arg(1), m.arg(2)]), m.ret(0)))
            install(m, 'mesh_db_ap_entry_add', lambda: (added.append(m.arg(0)), m.ret(0)))
            run(m, 'mesh_cb_for_ap_join', entry)
            accepted = role in (1, 2, 3, 4, 5, 6, 8)
            assert paired == ([[1, 2]] if accepted and state == 1 else [])
            assert added == ([42] if accepted else [])
            results.append(dict(path='join', role=role, state=state, pairing_updates=paired))
    for selector_error in (False, True):
        m = machine(elf, 'mesh_pkt_re_operation_request_send')
        def unexpected():
            raise AssertionError('packet allocation in empty-address pairing branch')
        for at in m.calls - m.handlers.keys():
            m.handlers[at] = unexpected
        for name in ('serv_wtp_address_arg_init', 'serv_wtp_address_arg_destroy',
                     'cw_priv_mesh_private_control_sub_ele_free'):
            install(m, name, lambda: m.ret(0))
        m.handlers[0x51ad88] = lambda: m.ret(0)
        def address():
            assert [arg(m, i) for i in range(2, 7)] == [1, 1, 0xe0000, 1, 44]
            m.word(m.arg(1) + 8, 0)
            m.ret(-1 if selector_error else 0)
        install(m, 'apmngr_db_get_addr_by_capacity', address)
        m.u.reg_write(UC_MIPS_REG_A3, 0)
        actual = run(m, 'mesh_pkt_re_operation_request_send', 42, 1, 0x100000)
        assert actual == (0xffffffff if selector_error else 0)
        results.append(dict(path='empty_pair_destination', selector_error=selector_error, result=actual))
    return results


def discovery_pair_all_dispatch(elf):
    results = []
    for state in (0, 1, 2):
        for first_error in (False, True):
            m = machine(elf, 'mesh_jcs_trigger_pair_all')
            sent, updated, status = [], [], []
            a, b = 0x120000, 0x121000
            for at, cap in ((a, 1), (b, 2)):
                m.word(at + 12, cap)
                m.word(at + 16, 1)
                m.u.mem_write(at + 20, bytes.fromhex('0200000000') + bytes([cap]))
            install(m, 'mesh_db_discover_state_get', lambda: m.ret(state))
            install(m, 'apmngr_db_get_ap_max', lambda: m.ret(4))
            m.handlers[0x408450] = lambda: m.ret(0x110000)
            m.handlers[0x407df0] = lambda: m.ret(0)
            m.handlers[0x51ad88] = lambda: m.ret(0)
            def foreach():
                assert m.arg(0) == SYM['_mesh_collect_pair_list'][0]
                m.ret(0)
            install(m, 'mesh_db_discover_list_foreach_proc', foreach)
            m.handlers[0x4081b0] = lambda: m.ret(a)
            m.handlers[0x408680] = lambda: m.ret(b if m.arg(0) == a else 0)
            def send():
                sent.append([m.arg(0), m.arg(1), arg(m, 3)])
                m.ret(-1 if first_error and m.arg(0) == 1 else 0)
            install(m, 'mesh_pkt_re_operation_request_send', send)
            install(m, 'mesh_db_discover_pair_state_update', lambda: (
                updated.append([bytes(m.u.mem_read(m.arg(0), 6)).hex(), m.arg(1), m.arg(2)]), m.ret(0)))
            m.handlers[0x4074d0] = lambda: (status.append(m.arg(0)), m.ret(0x130000))
            m.handlers[0x4075e0] = lambda: m.ret(0)
            run(m, 'mesh_jcs_trigger_pair_all', 0x100000, 0x101000)
            assert sent == ([[1, 1, 0], [2, 1, 0]] if state == 1 else [])
            expected_updates = ([] if first_error else [['020000000001', 1, 1]]) + [['020000000002', 1, 1]]
            assert updated == (expected_updates if state == 1 else [])
            assert status == ([0] if state == 1 else [0xfffffffe])
            results.append(dict(state=state, first_send_error=first_error, sent=sent, updated=updated, status=status))
    for state in (0, 1):
        m = machine(elf, 'mesh_db_re_auto_add_state_set')
        events = []
        m.handlers[0x4082d0] = lambda: (events.append('lock'), m.ret(0))
        m.handlers[0x407f30] = lambda: (events.append('unlock'), m.ret(0))
        run(m, 'mesh_db_re_auto_add_state_set', state)
        assert m.word(0x767fb8) == state and events == ['lock', 'unlock']
        results.append(dict(path='recovery_set_only', state=state, events=events))
    return results


def global_edit_vectors(elf):
    """Execute the complete setter with synthetic JSON/DB/list/sender services."""
    results = []
    cases = [(old, new, recovery, backhaul, False, False, False, None)
             for old in (0, 1) for new in (None, 0, 1) for recovery in (0, 1)
             for backhaul in (False, True)]
    cases += [(1, 1, 0, False, password, automatic, mode, None)
              for password in (False, True) for automatic in (False, True) for mode in (False, True)]
    cases += [(1, 0, 0, True, True, True, True, failure) for failure in (10, 15, 14, 23)]
    cases += [(1, 1, 0, False, 'same', False, True, None)]
    for old, new, recovery, backhaul, password, automatic, mode, failure in cases:
        m = machine(elf, 'mesh_jcs_global_set')
        trace, values, types, strings = [], {}, {}, {}
        next_handle, next_string = 0x110000, 0x120000
        def cstring(ptr):
            return bytes(m.u.mem_read(ptr, 256)).split(b'\0', 1)[0]
        def value(key, raw):
            nonlocal next_handle, next_string
            handle = next_handle
            next_handle += 16
            values[key] = handle
            if isinstance(raw, int):
                types[handle] = 3
                strings[handle] = raw
            else:
                types[handle] = 6
                strings[handle] = next_string
                m.u.mem_write(next_string, raw.encode() + b'\0')
                next_string += 128
        value('re_recover_flag', recovery)
        if new is not None:
            value('enable', 'on' if new else 'off')
        if backhaul:
            value('backhaul_ssid', 'changed')
        if password:
            value('web_password', 'password' if password == 'same' else 'changed-password')
        if automatic:
            value('re_auto_switch', 'off')
        if mode:
            value('bh_work_mode', '2')  # unchanged but explicitly present
        m.u.mem_write(0x731f88, elf.read(0x731f88, 8))
        m.u.mem_write(0x731fc0, elf.read(0x731fc0, 32))
        for at in (elf.u32(0x731fc0), elf.u32(0x731fd0)):
            m.u.mem_write(at, elf.read(at, 16))
        def obj_get():
            key = elf.read(m.arg(1), 64).split(b'\0', 1)[0].decode()
            m.ret(values.get(key, 0))
        m.handlers[0x407ab0] = obj_get
        m.handlers[0x406ff0] = lambda: m.ret(types[m.arg(0)])
        m.handlers[0x407190] = lambda: m.ret(strings[m.arg(0)])
        m.handlers[0x407440] = lambda: m.ret(strings[m.arg(0)])
        m.handlers[0x407d10] = lambda: m.ret(int(cstring(m.arg(0)) != cstring(m.arg(1))))
        m.handlers[0x407930] = lambda: m.ret(int(bytes(m.u.mem_read(m.arg(0), m.arg(2))) != bytes(m.u.mem_read(m.arg(1), m.arg(2)))))
        m.handlers[0x407920] = lambda: m.u.mem_write(m.arg(0), cstring(m.arg(1))[:m.arg(2)].ljust(m.arg(2), b'\0'))
        m.handlers[0x407b90] = lambda: m.ret(len(cstring(m.arg(0))))
        m.handlers[0x4076d0] = lambda: m.ret(int(cstring(m.arg(0))))
        for at in (0x407150, 0x407c30):
            m.handlers[at] = lambda: (_ for _ in ()).throw(AssertionError('unexpected floating JSON type'))
        install(m, 'mesh_db_mesh_enable_get', lambda: (m.word(m.arg(0), old), m.ret(0)))
        install(m, 'mesh_db_mesh_enable_set', lambda: (trace.append(['enable_db', m.arg(0)]), m.ret(0)))
        install(m, 'handle_global_mesh_switch', lambda: (trace.append(['switch', m.arg(0)]), m.ret(0)))
        install(m, 'mesh_start_re_auto_add_proc', lambda: (trace.append(['recovery_start']), m.ret(0)))
        install(m, 'mesh_stop_re_auto_add_proc', lambda: (trace.append(['recovery_stop']), m.ret(0)))
        install(m, 'mesh_db_backhaul_info_get', lambda: (m.u.mem_write(m.arg(0), b'before' + bytes(124)), m.ret(0)))
        install(m, 'mesh_db_backhaul_info_set', lambda: m.ret(0))
        install(m, 'mesh_db_web_password_get', lambda: (m.u.mem_write(m.arg(0), b'password\0'), m.ret(0)))
        install(m, 'mesh_db_web_password_set', lambda: m.ret(0))
        install(m, 'mesh_db_re_auto_switch_get', lambda: (m.word(m.arg(0), 1), m.ret(0)))
        install(m, 'mesh_db_re_auto_switch_set', lambda: m.ret(0))
        install(m, 'mesh_db_bh_work_mode_get', lambda: (m.word(m.arg(0), 2), m.ret(0)))
        install(m, 'mesh_db_bh_work_mode_set', lambda: m.ret(0))
        for name, typ in [('mesh_pkt_backhaul_request_send_to_all', 10), ('mesh_pkt_web_password_request_send_to_all', 15),
                          ('mesh_pkt_auto_switch_request_send_to_all', 14), ('mesh_pkt_bh_work_mode_send_to_all', 23)]:
            install(m, name, lambda typ=typ: (trace.append(['send', typ]), m.ret(-1 if failure == typ else 0)))
        def foreach():
            callback = m.arg(1)
            if callback == SYM['_mesh_del_all_re_router'][0]:
                trace.append(['delete_routers'])
            elif callback == SYM['_mesh_tmp_re_roam_close'][0]:
                trace.append(['close_windows'])
            elif callback == SYM['_mesh_cb_all_child_collect'][0]:
                trace.append(['collect_children'])
                m.word(m.arg(2), 1)
                m.u.mem_write(m.word(m.arg(2) + 8), bytes.fromhex('0002'))
            else:
                raise AssertionError(('unreviewed foreach', hex(callback)))
            m.ret(0)
        install(m, 'apmngr_db_foreach_proc', foreach)
        install(m, 'apmngr_db_get_ap_max', lambda: m.ret(16))
        install(m, 'apmngr_ap_delete', lambda: (trace.append(['delete_children', m.arg(1), arg(m, 4)]), m.ret(0)))
        m.handlers[0x408450] = lambda: m.ret(0x140000)
        for at in (0x407e80, 0x4082b0, 0x407df0):
            m.handlers[at] = lambda: m.ret(0)
        m.handlers[0x407f60] = lambda: (trace.append(['sync']), m.ret(0))
        run(m, 'mesh_jcs_global_set', 0x100000)
        changed = new is not None and new != old
        expected = []
        if changed:
            expected += [['enable_db', new]]
            if new == 0:
                expected += [['delete_routers']]
                if recovery:
                    expected += [['recovery_stop']]
            expected += [['switch', new]]
            if new and recovery:
                expected += [['recovery_start']]
        if backhaul:
            expected += [['send', 10]]
        if password and password != 'same':
            expected += [['send', 15]]
        if automatic:
            expected += [['close_windows'], ['send', 14]]
        if mode:
            expected += [['send', 23]]
        if old and not recovery and (backhaul or changed and new == 0):
            expected += [['collect_children'], ['delete_children', 1, 1]]
        if changed or backhaul:
            expected += [['sync']]
        assert trace == expected, (old, new, recovery, backhaul, password, automatic, mode, trace, expected)
        results.append(dict(old=old, new=new, recovery=recovery, backhaul=backhaul,
                            password=password, automatic=automatic, mode_present=mode, submission_failure=failure, trace=trace))
    return results


def local_mesh_switch_gates(elf):
    results = []
    for enabled in (0, 1):
        for old in (0, 1):
            for requested in (0, 1):
                m = machine(elf, 'apmngr_set_ap_mesh_switch')
                trace = []
                install(m, 'is_target_debug_ap', lambda: m.ret(0))
                install(m, 'mesh_db_mesh_enable_get', lambda: (m.word(m.arg(0), enabled), m.ret(0)))
                install(m, 'apmngr_db_entry_get_by_id', lambda: (m.u.mem_write(m.arg(1)+0x207, bytes([old])), m.ret(0)))
                install(m, 'apmngr_db_ap_mesh_switch_update', lambda: (trace.append(['update', m.arg(1)]), m.ret(0)))
                install(m, 'ap_mesh_switch_is_enable', lambda: m.ret(requested))
                install(m, 'mesh_pkt_enable_request_send', lambda: (trace.append(['send21', m.arg(1)]), m.ret(0)))
                install(m, 'close_ap_mesh_switch_cb', lambda: (trace.append(['close_children']), m.ret(0)))
                assert run(m, 'apmngr_set_ap_mesh_switch', 1, requested) == 0
                expected = []
                if enabled and old != requested:
                    expected = [['update', requested], ['send21', requested]] + ([] if requested else [['close_children']])
                assert trace == expected, (enabled, old, requested, trace)
                results.append(dict(path='local_switch', global_enabled=enabled, old=old, requested=requested, trace=trace))
    for enabled in (0, 1):
        for role in range(9):
            for old in (0, 1):
                for requested in (None, 0, 1):
                    m = machine(elf, 'apmngr_ap_edit_mesh_switch')
                    sent = []
                    install(m, 'is_target_debug_ap', lambda: m.ret(0))
                    install(m, 'mesh_db_mesh_enable_get', lambda: (m.word(m.arg(0), enabled), m.ret(0)))
                    def get():
                        m.word(m.arg(1)+0x14, role)
                        m.u.mem_write(m.arg(1)+0x207, bytes([old]))
                        m.ret(0)
                    install(m, 'apmngr_db_entry_get_by_id', get)
                    install(m, 'apmngr_set_ap_mesh_switch', lambda: (sent.append(m.arg(1)), m.ret(0)))
                    m.u.mem_write(0x110000, b'0\0')
                    m.handlers[0x407ab0] = lambda: m.ret(0 if requested is None else 0x101000)
                    m.handlers[0x406ff0] = lambda: m.ret(6)
                    m.handlers[0x407190] = lambda: m.ret(0x110000)
                    m.handlers[0x4076d0] = lambda: m.ret(requested)
                    assert run(m, 'apmngr_ap_edit_mesh_switch', 1, 0x100000) == 0
                    wanted = 1 if role in (2, 3) else old if requested is None else requested
                    assert sent == ([wanted] if enabled else [])
                    results.append(dict(path='AP_edit', global_enabled=enabled, role=role, old=old,
                                        requested=requested, setter_values=sent))
    return results


def mesh_callback_registration(elf):
    m = machine(elf, 'uac_mesh_init')
    callbacks, jcs, threads = [], [], []
    for name in ('mesh_db_init', 'mesh_pkt_init', 'mesh_help_reg', 'apmngr_support_capacity_register',
                 'apmngr_support_sub_capacity_register', 'apdb_support_product_type_register', 'rdmngr_callback_register',
                 'mesh_wan_status_send_interval'):
        install(m, name, lambda: m.ret(0))
    install(m, 'uac_mesh_uninit', lambda: (_ for _ in ()).throw(AssertionError('unexpected failed init cleanup')))
    def ap_callbacks():
        callbacks.append(dict(path='AP', join=hex(m.word(m.arg(0)+20)), leave=hex(m.word(m.arg(0)+24)), delete=hex(m.word(m.arg(0)+32))))
        m.ret(0)
    install(m, 'apmngr_callback_register', ap_callbacks)
    def master():
        callbacks.append(dict(path='master', priority=m.u.mem_read(m.arg(0)+4, 1)[0], callback=hex(m.word(m.arg(0)+8))))
        m.ret(0)
    install(m, 'multi_link_reg', master)
    m.handlers[0x4085e0] = lambda: m.ret(1)
    m.handlers[0x4084d0] = lambda: (jcs.append(elf.read(m.arg(0), 64).split(b'\0', 1)[0].decode()), m.ret(0))
    m.handlers[0x4084e0] = lambda: (threads.append(hex(m.arg(2))), m.ret(0))
    assert run(m, 'uac_mesh_init') == 0
    assert callbacks == [dict(path='AP', join=hex(SYM['mesh_cb_for_ap_join'][0]), leave=hex(SYM['mesh_cb_for_ap_leave'][0]), delete=hex(SYM['mesh_cb_for_ap_delete'][0])),
                         dict(path='master', priority=125, callback=hex(SYM['mesh_wtp_packet_send'][0]))]
    assert 'ac_mesh_global_settings' in jcs and len(jcs) == 10
    assert threads == [hex(SYM['_mesh_auto_pair_task'][0])]
    return dict(callbacks=callbacks, jcs=jcs, threads=threads)


def global_mesh_switch_database(elf):
    vectors = []
    for enabled in (0, 1):
        for role in range(9):
            m = machine(elf, 'mesh_switch_set')
            updates = []
            install(m, 'apmngr_db_ap_mesh_switch_update',
                    lambda: (updates.append([m.arg(0), m.arg(1)]), m.ret(0)))
            m.u.mem_write(0x110010, bytes.fromhex('0011'))
            m.word(0x110014, role)
            m.word(0x111000, enabled)
            assert run(m, 'mesh_switch_set', 0x110000, 0x111000) == 0
            assert updates == ([[17, enabled]] if not enabled or role in (2, 3) else [])
            vectors.append(dict(path='database_callback', global_enabled=enabled,
                                role=role, updates=updates))
        m = machine(elf, 'handle_global_mesh_switch')
        trace = []
        def foreach():
            callback = m.arg(1)
            if callback == SYM['mesh_switch_set'][0]:
                trace.append(['database', m.arg(0), m.word(m.arg(2))])
            else:
                assert callback == SYM['mesh_switch_send'][0]
                trace.append(['send_each_local', m.arg(0)])
            m.ret(0)
        install(m, 'apmngr_db_foreach_proc', foreach)
        install(m, 'mesh_pkt_enable_request_send_to_all',
                lambda: (trace.append(['send_all', m.arg(0)]), m.ret(0)))
        assert run(m, 'handle_global_mesh_switch', enabled) == 0
        assert trace == [['database', 0xe0000, enabled],
                         ['send_each_local', 0xe0000] if enabled else ['send_all', 0]]
        vectors.append(dict(path='global_dispatch', global_enabled=enabled, trace=trace))
    return vectors


def ap_delete_order(elf):
    """Execute the real delete coordinator; DB bodies and transports are stubs.

    This proves its selected reset mode and callback order, not that the Go
    implementation already deletes the native inventory or AP session.
    """
    vectors = []
    for role, online, delete_ok in ([(r, o, True) for r in range(9) for o in (False, True)] +
                                     [(4, True, False), (5, False, False)]):
        m = machine(elf, 'apmngr_ap_delete')
        trace, addresses = [], {}
        def init():
            addresses[m.arg(0)] = []
            m.ret(0)
        def get():
            assert m.arg(0) == 17
            out = m.arg(1)
            m.u.mem_write(out + 0x10, bytes.fromhex('0011'))
            m.word(out + 0x14, role)
            m.word(out + 0x2ac, int(online))
            m.ret(0)
        def add():
            addresses[m.arg(0)].append('direct')
            m.ret(0)
        def via_cap():
            assert m.arg(0) == 17 and m.arg(2) == 1
            addresses[m.arg(1)].append('via_master_CAP')
            m.ret(0)
        install(m, 'serv_wtp_address_arg_init', init)
        install(m, 'serv_wtp_address_arg_add', add)
        install(m, 'serv_wtp_address_arg_destroy', lambda: m.ret(0))
        install(m, 'apmngr_db_entry_get_by_id', get)
        install(m, 'apmngr_db_get_cap_addr', via_cap)
        install(m, 'apmngr_db_active_ap_dec', lambda: (trace.append(['active_dec', m.arg(0)]), m.ret(0)))
        install(m, 'apmngr_db_entry_delete', lambda: (trace.append(['database_delete', m.arg(0)]), m.ret(0 if delete_ok else -1)))
        install(m, 'apmngr_evt_notify', lambda: (trace.append(['callback', m.arg(0)]), m.ret(0)))
        install(m, 'apmngr_db_id_free', lambda: (trace.append(['free_id', m.arg(1)]), m.ret(0)))
        install(m, 'apmngr_db_sync_ap_entry_del', lambda: (trace.append(['sync_delete']), m.ret(0)))
        install(m, 'apmngr_db_datasync_ap_entry_del', lambda: (trace.append(['datasync_delete']), m.ret(0)))
        install(m, 'apmngr_pkt_reset_pkt_send',
                lambda: (trace.append(['reset', m.arg(1), addresses[m.arg(0)]]), m.ret(0)))
        for name in ('is_target_debug_ap', 'apmngr_db_product_type_str_by_ap_role'):
            install(m, name, lambda: m.ret(0))
        m.handlers[0x408190] = lambda: m.ret(0)  # address formatting, logging only
        m.handlers[0x4077b0] = lambda: m.ret(0)  # snprintf, logging only
        m.handlers[0x4073e0] = lambda: m.ret(0)  # loggerk_reg, logging only
        m.u.mem_write(0x110000, bytes.fromhex('0011'))
        m.u.reg_write(UC_MIPS_REG_A3, 0)
        m.word(0x1f0010, 1)  # fifth argument: synchronize the deletion
        assert run(m, 'apmngr_ap_delete', 0x110000, 1, 0) == 0
        normal = ['via_master_CAP'] if role == 5 else ['direct'] if online and role not in (2, 3) else []
        router = ['direct'] if online and role in (2, 3) else []
        expected = [['active_dec', 17], ['database_delete', 17]]
        if delete_ok:
            expected += [['callback', 1], ['callback', 3], ['free_id', 17]]
        expected += [['sync_delete'], ['datasync_delete'], ['reset', 1, normal], ['reset', 3, router]]
        assert trace == expected, (role, online, delete_ok, trace, expected)
        vectors.append(dict(role=role, online=online, database_delete_succeeded=delete_ok, trace=trace))
    return vectors


def local_mesh_database_write(elf):
    vectors = []
    for used in (0, 1):
        for desired in (0, 1):
            for notify_ok in (False, True):
                m = machine(elf, 'apmngr_db_ap_mesh_switch_update')
                row = 0x110000 + 17 * 0x2d8
                m.word(0x7c5870, 64)  # AP count limit
                m.word(0x7c5880, 16)  # template count limit
                m.word(0x7c587c, 0x110000)  # real entry-array base pointer
                m.word(row + 0x1c, used)
                m.u.mem_write(row + 0x207, b'\x7f')
                for address in (0x4082d0, 0x407f30):  # DB mutex
                    m.handlers[address] = lambda: m.ret(0)
                install(m, 'is_target_debug_ap', lambda: m.ret(0))
                notifications = []
                def notify():
                    notifications.append(dict(kind=m.arg(0), payload=bytes(m.u.mem_read(m.arg(1), m.arg(2))).hex(),
                                              stored_before_notify=m.u.mem_read(row + 0x207, 1)[0]))
                    m.ret(0 if notify_ok else -1)
                install(m, 'apmngr_db_sqlite_notify_msg', notify)
                result = run(m, 'apmngr_db_ap_mesh_switch_update', 17, desired)
                assert result == (0 if notify_ok else 0xffffffff)
                assert notifications == [dict(kind=0x19, payload=(bytes.fromhex('0011') + bytes([desired, 0])).hex(),
                                               stored_before_notify=desired if used else 0x7f)]
                vectors.append(dict(used=used, requested=desired, notify_succeeded=notify_ok, notifications=notifications))
    return vectors


def mesh_startup_restore(elf):
    vectors = []
    for role in range(9):
        for enabled in (0, 1):
            for parent_enabled in (0, 1):
                for parent_exists in (False, True):
                    for add_ok in (False, True):
                        m = machine(elf, '_mesh_ap_entry_init_from_ap_entry')
                        trace = []
                        m.u.mem_write(0x110010, bytes.fromhex('0011'))
                        m.word(0x110014, role)
                        m.u.mem_write(0x110018, bytes.fromhex('0017'))
                        def add():
                            trace.append(['add_mesh', m.arg(0), m.arg(1), m.word(m.arg(2))])
                            m.ret(0 if add_ok else -1)
                        install(m, 'mesh_db_ap_entry_add', add)
                        install(m, 'mesh_db_mesh_enable_get', lambda: (m.word(m.arg(0), enabled), m.ret(0)))
                        def get():
                            assert m.arg(0) == 23
                            trace.append(['lookup_parent', 23])
                            m.u.mem_write(m.arg(1) + 0x207, bytes([parent_enabled]))
                            m.ret(0 if parent_exists else -1)
                        install(m, 'apmngr_db_entry_get_by_id', get)
                        install(m, 'apmngr_set_ap_mesh_switch', lambda: (trace.append(['local_setter', m.arg(0), m.arg(1)]), m.ret(0)))
                        result = run(m, '_mesh_ap_entry_init_from_ap_entry', 0x110000)
                        child = role in (4, 5, 6, 8)
                        expected = [['add_mesh', 17, int(role in (1, 2, 3)), 0x170017 if child else 0]]
                        if add_ok and enabled:
                            if role in (2, 3):
                                expected += [['local_setter', 17, 1]]
                            elif child:
                                expected += [['lookup_parent', 23]]
                                if parent_exists and not parent_enabled:
                                    expected += [['local_setter', 23, 1]]
                        assert result == (0 if add_ok else 1)
                        assert trace == expected, (role, enabled, parent_enabled, parent_exists, add_ok, trace, expected)
                        vectors.append(dict(role=role, global_enabled=enabled, parent_enabled=parent_enabled,
                                            parent_exists=parent_exists, mesh_add_succeeded=add_ok, trace=trace))
    # Verify which lifecycle calls this visitor: startup has two DB passes,
    # and the separately executed Join callback never invokes the setter.
    m = machine(elf, 'mesh_db_init')
    passes = []
    m.handlers[0x407f00] = lambda: m.ret(0x120000)  # mutex
    m.handlers[0x4080a0] = lambda: m.ret(0x121000)  # discovery hash
    m.handlers[0x408450] = lambda: m.ret(0x122000)  # mesh entry array
    m.handlers[0x51ad88] = lambda: m.ret(0)  # empty list init
    install(m, 'mesh_global_config_init', lambda: m.ret(0))
    install(m, 'apmngr_db_get_ap_max', lambda: m.ret(64))
    install(m, 'mesh_db_uninit', lambda: (_ for _ in ()).throw(AssertionError('unexpected startup failure cleanup')))
    def foreach():
        passes.append([m.arg(0), hex(m.arg(1))])
        assert m.arg(1) == SYM['_mesh_ap_entry_init_from_ap_entry'][0]
        m.ret(0)
    install(m, 'apmngr_db_foreach_proc', foreach)
    assert run(m, 'mesh_db_init') == 0
    assert passes == [[0xe0000, '0x4b8a2c'], [0xff70ffff, '0x4b8a2c']]
    assert run(m, 'mesh_db_init') == 0xffffffff
    assert len(passes) == 2
    vectors.append(dict(path='startup_db_passes', passes=passes, repeated_init_rejected=True))
    return vectors


def local_mesh_close_callback(elf):
    vectors = []
    for child_role in range(9):
        for enabled in (0, 1):
            for discovering in (False, True):
                for linked_exists in (False, True):
                    m = machine(elf, 'close_ap_mesh_switch_cb')
                    trace = []
                    def get():
                        ap_id, out = m.arg(0), m.arg(1)
                        if ap_id == 17:
                            m.word(out + 0x14, 1)
                            m.u.mem_write(out + 0x10, bytes.fromhex('0011'))
                            m.u.mem_write(out + 0x48, bytes.fromhex('020000000011'))
                            m.ret(0)
                        elif ap_id == 23:
                            m.word(out + 0x14, child_role)
                            m.u.mem_write(out + 0x48, bytes.fromhex('020000000017'))
                            m.u.mem_write(out + 0x298, bytes.fromhex('001d'))
                            m.ret(0)
                        else:
                            trace.append(['lookup_linked', ap_id])
                            m.ret(0 if ap_id == 29 and linked_exists else -1)
                    install(m, 'apmngr_db_entry_get_by_id', get)
                    install(m, 'mesh_db_discover_state_get', lambda: m.ret(int(discovering)))
                    install(m, 'mesh_db_discover_list_delete_by_capid', lambda: (trace.append(['clear_discovery_CAP', m.arg(0)]), m.ret(0)))
                    def collect():
                        assert m.arg(0) == 17 and m.arg(1) == 0
                        assert m.arg(2) == SYM['_mesh_cb_child_collect'][0]
                        m.word(arg(m, 3), 1)
                        m.u.mem_write(arg(m, 3) + 4, bytes.fromhex('0017'))
                        m.ret(0)
                    install(m, 'mesh_db_ap_entry_child_foreach_proc', collect)
                    install(m, 'mesh_db_mesh_enable_get', lambda: (m.word(m.arg(0), enabled), m.ret(0)))
                    def unpair():
                        trace.append(['re_operation', m.arg(0), m.arg(1), bytes(m.u.mem_read(m.arg(2), 6)).hex(), arg(m, 3)])
                        m.ret(0)
                    install(m, 'mesh_pkt_re_operation_request_send', unpair)
                    install(m, 'mesh_re_entry_delete', lambda: (trace.append(['delete_entry', m.arg(0)]), m.ret(0)))
                    assert run(m, 'close_ap_mesh_switch_cb', 17) == 0
                    expected = [['clear_discovery_CAP', 17]] if discovering else []
                    if enabled and child_role in (4, 5, 6, 8):
                        # The original callback copies the CAP entry's MAC,
                        # not the child's MAC, into its initial unpair call.
                        expected += [['re_operation', 17, 1, '020000000011', 1]]
                    expected += [['delete_entry', 23], ['lookup_linked', 29]]
                    if linked_exists:
                        expected += [['delete_entry', 29]]
                    assert trace == expected, (child_role, enabled, discovering, linked_exists, trace, expected)
                    vectors.append(dict(child_role=child_role, global_enabled=enabled,
                                        discovering=discovering, linked_exists=linked_exists, trace=trace))
    return vectors


def mesh_delete_callbacks(elf):
    vectors = []
    for role in range(9):
        for enabled in (0, 1):
            for discovering in (False, True):
                for children in (0, 2):
                    m = machine(elf, 'mesh_cb_for_ap_delete')
                    trace = []
                    m.u.mem_write(0x110010, bytes.fromhex('0011'))
                    m.word(0x110014, role)
                    m.u.mem_write(0x110018, bytes.fromhex('0003'))
                    m.u.mem_write(0x110048, bytes.fromhex('020000000017'))
                    install(m, 'mesh_db_discover_state_get', lambda: m.ret(int(discovering)))
                    install(m, 'mesh_db_discover_list_delete_by_capid', lambda: (trace.append(['clear_discovery_CAP', m.arg(0)]), m.ret(0)))
                    def collect():
                        assert m.arg(0) == 17
                        m.word(arg(m, 3), children)
                        m.u.mem_write(arg(m, 3) + 4, bytes.fromhex('00170018'))
                        m.ret(0)
                    install(m, 'mesh_db_ap_entry_child_foreach_proc', collect)
                    install(m, 'mesh_db_mesh_enable_get', lambda: (m.word(m.arg(0), enabled), m.ret(0)))
                    install(m, 'mesh_pkt_re_operation_request_send', lambda: (trace.append(['re_operation', m.arg(0), m.arg(1), bytes(m.u.mem_read(m.arg(2), 6)).hex(), arg(m, 3)]), m.ret(0)))
                    install(m, 'apmngr_ap_delete', lambda: (trace.append(['delete_children', m.arg(1), arg(m, 4)]), m.ret(0)))
                    install(m, 'mesh_db_ap_entry_delete', lambda: (trace.append(['mesh_DB_delete', m.arg(0)]), m.ret(0)))
                    assert run(m, 'mesh_cb_for_ap_delete', 0x110000) == 0
                    expected = []
                    if role in (1, 2, 3):
                        if discovering:
                            expected += [['clear_discovery_CAP', 17]]
                        if children:
                            expected += [['delete_children', 2, 1]]
                    elif role in (4, 5, 6, 8) and enabled:
                        expected += [['re_operation', 3, 1, '020000000017', 1]]
                    if role in (1, 2, 3, 4, 5, 6, 8):
                        expected += [['mesh_DB_delete', 17]]
                    assert trace == expected, (role, enabled, discovering, children, trace, expected)
                    vectors.append(dict(role=role, global_enabled=enabled, discovering=discovering, children=children, trace=trace))
    for mesh_ok, ap_ok in ((True, True), (False, True), (True, False)):
        m = machine(elf, '_mesh_del_all_re_router')
        trace = []
        m.u.mem_write(0x110010, bytes.fromhex('0011'))
        install(m, 'mesh_db_ap_entry_delete', lambda: (trace.append(['mesh_DB_delete', m.arg(0)]), m.ret(0 if mesh_ok else -1)))
        install(m, 'apmngr_ap_delete', lambda: (trace.append(['AP_DB_delete', m.arg(1), arg(m, 4)]), m.ret(0 if ap_ok else -1)))
        result = run(m, '_mesh_del_all_re_router', 0x110000)
        assert trace == [['mesh_DB_delete', 17]] + ([['AP_DB_delete', 1, 1]] if mesh_ok else [])
        assert result == (0 if mesh_ok and ap_ok else 2)
        vectors.append(dict(path='global_disable_role5', mesh_delete_succeeded=mesh_ok, AP_delete_succeeded=ap_ok, trace=trace))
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
                '_mesh_tmp_re_roam_timer_timeout', 'mesh_start_re_auto_add_proc',
                'mesh_re_auto_add_wait_time_out', 'mesh_start_discover',
                'mesh_stop_discover_time', 'mesh_clear_pairing_discover_list',
                'mesh_clear_discover_list', 'mesh_jcs_trigger_discover',
                'mesh_jcs_stop_discover', '_mesh_auto_pair_task',
                'mesh_db_discover_list_get', 'mesh_db_discover_list_add',
                '_mesh_db_discover_link_info_compare',
                'mesh_db_discover_list_idle_state_refresh_by_timeout',
                'mesh_db_discover_list_pair_state_refresh_by_timeout']
    reviewed += ['mesh_db_discover_select_cap_set', '_mesh_collect_pair_list',
                 'mesh_jcs_trigger_pair_all', 'mesh_jcs_discover_cap_change',
                 'mesh_stop_discover', 'mesh_stop_re_auto_add_proc',
                 'mesh_cb_for_ap_join', 'mesh_cb_for_ap_leave',
                 'mesh_db_re_auto_add_state_set', 'mesh_db_discover_list_foreach_proc',
                 'mesh_pkt_re_operation_request_send']
    reviewed += ['_mesh_del_all_re_router', '_mesh_cb_all_child_collect', 'apmngr_ap_delete',
                 'local_serv_packet_send_single', 'serv_packet_send']
    reviewed += ['apmngr_ap_edit_mesh_switch', 'apmngr_set_ap_mesh_switch', 'uac_mesh_init']
    reviewed += ['handle_global_mesh_switch', 'mesh_switch_set', 'mesh_switch_send']
    reviewed += ['apmngr_db_ap_mesh_switch_update']
    reviewed += ['mesh_db_init', '_mesh_ap_entry_init_from_ap_entry']
    reviewed += ['close_ap_mesh_switch_cb', 'mesh_re_entry_delete', 'mesh_cb_for_ap_delete',
                 'mesh_db_ap_entry_delete', 'apmngr_db_entry_delete', 'apmngr_db_get_cap_addr',
                 'apmngr_pkt_reset_pkt_send', 'apmngr_callback_proc']
    reviewed += ['_uac_wserv_ap_del_cb', 'wserv_db_ap_del', '_wserv_rd_del', 'rdmngr_api_for_apmngr_del']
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
                disabled_master=master_vectors(elf, enabled=0, temporary=0),
                wan_timer=wan_timer(elf), config=config_roles(elf),
                pair_queries=pair_query_vectors(elf),
                rf_copy_flags=rf_copy_flags(elf),
                discovery_timers=discovery_timers(elf),
                discovery_states=discovery_states_and_links(elf),
                recovery_auto_pair=recovery_auto_pair(elf),
                discovery_event_branch=discovery_event_branch(elf),
                recovery_candidate_filter=recovery_candidate_filter(elf),
                discovery_database_updates=discovery_database_updates(elf),
                discovery_selection_and_collection=discovery_selection_and_collection(elf),
                discovery_join_and_empty_destination=discovery_join_and_empty_destination(elf),
                discovery_pair_all_dispatch=discovery_pair_all_dispatch(elf),
                global_edits=global_edit_vectors(elf),
                master_submission_failures=[v for failure in (11, 21, 14, 23, 24) for v in master_vectors(elf, failure)],
                local_mesh_switch_gates=local_mesh_switch_gates(elf),
                mesh_callback_registration=mesh_callback_registration(elf),
                global_mesh_switch_database=global_mesh_switch_database(elf),
                ap_delete_order=ap_delete_order(elf),
                local_mesh_database_write=local_mesh_database_write(elf),
                mesh_startup_restore=mesh_startup_restore(elf),
                local_mesh_close_callback=local_mesh_close_callback(elf),
                mesh_delete_callbacks=mesh_delete_callbacks(elf),
                ap_wired=ap_wired_gate())


if __name__ == '__main__':
    print(json.dumps(main(), ensure_ascii=False, indent=2))
