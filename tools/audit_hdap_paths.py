#!/usr/bin/env python3
"""Execute isolated V4 HDAP direction, creation, names and SQLite row restore.

Original MIPS instructions own comparisons, pair-record writes and the
creation coordinator's ordering; its DB callee is independently exercised.
The SQLite restore callback consumes synthetic column/value arrays; the
SQLite engine, database file queries and full startup sequence are not run.
Locks, hashes/lists, SQLite notification, events and libc are explicit mocks.
This is not a complete Join, firmware service, driver or hardware run.
"""
import hashlib
import json
from pathlib import Path
from unicorn.mips_const import UC_MIPS_REG_A3

from audit_four_round_paths import IMAGES, Machine
from audit_master_send_order import symbols
from audit_mesh_paths import arg
from audit_mobility_firmware import ELF32BE

ROOT = Path(__file__).resolve().parents[1]
SYM = symbols()


def vm(elf, names):
    m = Machine(elf, [SYM[n] for n in names])
    m.handlers[0x407230] = lambda: (m.u.mem_write(m.arg(0), bytes(m.u.mem_read(m.arg(1), m.arg(2)))), m.ret(m.arg(0)))
    m.handlers[0x4073c0] = lambda: (m.u.mem_write(m.arg(0), bytes([m.arg(1) & 255]) * m.arg(2)), m.ret(m.arg(0)))
    m.handlers[0x4082d0] = lambda: m.ret(0)  # lock
    m.handlers[0x407f30] = lambda: m.ret(0)  # unlock
    m.handlers[0x406dd0] = lambda: m.ret(0)  # printf
    m.handlers[0x589da8] = lambda: m.ret(0)  # debug predicate

    def compare():
        a = bytes(m.u.mem_read(m.arg(0), m.arg(2)))
        b = bytes(m.u.mem_read(m.arg(1), m.arg(2)))
        m.ret((a > b) - (a < b))

    m.handlers[0x407930] = compare  # memcmp: JAL in apmngr_hdap_get_direct
    return m


def execute(m, name, *args):
    external = {a for a in m.calls if not any(p <= a < p + n for p, n in m.ranges)}
    assert not external - m.handlers.keys(), (name, [hex(a) for a in external - m.handlers.keys()])
    # Some original routines tail-jump to unlock/libc rather than JAL.
    # Install explicit return stubs for those reviewed callees as well.
    for at in m.handlers:
        if not any(p <= at < p + n for p, n in m.ranges):
            m.u.mem_write(at, bytes.fromhex('03e0000800000000'))
            m.calls.add(at)
    return m.run(SYM[name][0], *args)


def directions(elf):
    rows = []
    for a, b in [(b'\x02\0\0\0\0\1', b'\x02\0\0\0\0\3'),
                 (b'\x02\0\0\0\0\3', b'\x02\0\0\0\0\1'),
                 (b'\x02\0\0\0\0\1', b'\x02\0\0\0\0\1'),
                 (b'\x02\0\0\0\1\xff', b'\x02\0\0\0\2\0')]:
        for declared in (0, 1, 2, 3, 0xffffffff):
            m = vm(elf, ['apmngr_hdap_get_direct', 'apmngr_hdap_check'])
            m.u.mem_write(0x100000, a)
            m.u.mem_write(0x101000, b)
            direct = 1 if a < b else 2 if a > b else 0
            assert execute(m, 'apmngr_hdap_get_direct', 0x100000, 0x101000) == direct
            accepted = execute(m, 'apmngr_hdap_check', declared, 0x100000, 0x101000)
            assert accepted == int(declared != 0 and declared == direct)
            rows.append(dict(mac=a.hex(), peer=b.hex(), declared=declared, actual=direct, accepted=bool(accepted)))
    for a, b in ((0, 0x101000), (0x100000, 0), (0, 0)):
        m = vm(elf, ['apmngr_hdap_get_direct'])
        assert execute(m, 'apmngr_hdap_get_direct', a, b) == 0
        rows.append(dict(null_mac=a == 0, null_peer=b == 0, actual=0))
    return rows


def peer_mac(elf):
    rows = []
    for last in range(256):
        m = vm(elf, ['apmngr_hdap_peer_mac_get'])
        mac = bytes.fromhex('0200010203') + bytes([last])
        m.u.mem_write(0x100000, mac)
        result = execute(m, 'apmngr_hdap_peer_mac_get', 0x100000, 0x101000)
        peer = bytes(m.u.mem_read(0x101000, 6))
        assert peer == mac[:5] + bytes([last + 2 if last < 254 else last - 2])
        assert result == (2 if last < 254 else 1)
        rows.append(dict(mac=mac.hex(), peer=peer.hex(), return_direction=result))
    return rows


def pair_records(elf):
    objects = {s[3]: int(s[0], 16) for line in (ROOT / 'firmware/usr/sbin/uac_symbol_obj').read_text().splitlines() if len(s := line.split()) == 4}
    rows = []
    for fault in ('none', 'first_slot', 'second_slot', 'first_hash', 'second_hash', 'notify', 'invalid_id'):
        m = vm(elf, ['apmngr_db_hdap_add', 'apmngr_hdap_postfix_get'])
        entry, ids, peer, table, groups = 0x100000, 0x101000, 0x102000, 0x110000, 0x120000
        for name, value in [('apmngr_ap_num_max', 16), ('apmngr_template_num_max', 4), ('apmngr_sensor_num_max', 2),
                            ('g_apmngr_entry_array', table), ('g_apmngr_group_array', groups)]:
            m.word(objects[name], value)
        m.u.mem_write(0x6cd69c, elf.read(0x6cd69c, 8))
        m.u.mem_write(ids, bytes.fromhex('ffff0003') if fault == 'invalid_id' else bytes.fromhex('00010003'))
        m.u.mem_write(entry + 0x10, bytes.fromhex('00010000'))
        m.word(entry + 0xc, 2)
        m.word(entry + 0x14, 4)
        m.u.mem_write(entry + 0x48, bytes.fromhex('020000000001'))
        m.u.mem_write(entry + 0x4e, b'NativeHDAP\0')
        m.u.mem_write(peer, bytes.fromhex('020000000003'))
        m.word(entry + 0x124, 123)
        m.word(entry + 0x1b8, 456)
        if fault in ('first_slot', 'second_slot'):
            m.word(table + (1 if fault == 'first_slot' else 3) * 0x2d8 + 0x1c, 1)
        before = bytes(m.u.mem_read(table, 20 * 0x2d8))
        m.handlers[0x407fa0] = lambda: m.ret(int(fault == ('first_hash' if m.arg(1) == entry + 0x48 else 'second_hash')))
        m.handlers[0x4086b0] = lambda: m.ret(0)  # list insert
        m.handlers[0x408380] = lambda: m.ret(0)  # hash insert

        def cstring(at):
            return bytes(m.u.mem_read(at, 154)).split(b'\0', 1)[0]

        def snprintf():
            assert cstring(m.arg(2)) == b'%s%s'
            value = cstring(arg(m, 3)) + cstring(arg(m, 4))
            m.u.mem_write(m.arg(0), value[:m.arg(1) - 1] + b'\0')
            m.ret(len(value))

        m.handlers[0x4077b0] = snprintf
        # Machine loads only functions, so load the actual format string used
        # by the original instruction at the snprintf call.
        m.u.mem_write(0x6980c4, elf.read(0x6980c4, 154))
        notifications, callbacks = [], []
        def notify():
            notifications.append([m.arg(0), m.arg(2)])
            m.ret(-1 if fault == 'notify' else 0)
        m.handlers[SYM['apmngr_db_sqlite_notify_msg'][0]] = notify
        # Event7 receives an 8-byte group-change prefix followed by APEntry.
        m.handlers[SYM['apmngr_evt_notify'][0]] = lambda: (callbacks.append([m.arg(0), bytes(m.u.mem_read(m.arg(1) + 8 + 0x10, 2)).hex()]), m.ret(0))
        result = execute(m, 'apmngr_db_hdap_add', entry, ids, peer)
        created = fault in ('none', 'notify')
        snapshot_peer = int.from_bytes(m.u.mem_read(entry + 0x298, 2), 'big')
        if created:
            assert snapshot_peer == 1  # mutable caller snapshot retains the low ID
        records = []
        if created:
            for own, other, mac, suffix in [(1, 3, '020000000001', '_01'), (3, 1, '020000000003', '_02')]:
                at = table + own * 0x2d8
                record = dict(id=int.from_bytes(m.u.mem_read(at + 0x10, 2), 'big'),
                              peer_id=int.from_bytes(m.u.mem_read(at + 0x298, 2), 'big'),
                              mac=bytes(m.u.mem_read(at + 0x48, 6)).hex(),
                              name=cstring(at + 0x4e).decode(),
                              used=m.word(at + 0x1c),
                              parameters=[m.word(at + 0x124), m.word(at + 0x1b8)])
                assert record == dict(id=own, peer_id=other, mac=mac, name='NativeHDAP' + suffix, used=1,
                                      parameters=[123, 456] if own == 1 else [0xffffffff, 0xffffffff]), record
                records.append(record)
        else:
            assert bytes(m.u.mem_read(table, 20 * 0x2d8)) == before, fault
        assert result == (0 if fault == 'none' else 0xffffffff), (fault, result)
        assert notifications == ([[17, 0x2e8]] if created else [])
        assert callbacks == ([[7, '0001'], [7, '0003']] if fault == 'none' else [])
        rows.append(dict(fault=fault, result=result, records=records, sqlite=notifications, callbacks=callbacks,
                         coordinator_snapshot_peer_id=snapshot_peer))
    return rows


def creation_callbacks(elf):
    rows = []
    for upper in (False, True):
        for fault in ('none', 'first_alloc', 'second_alloc', 'database', 'first_callback', 'second_callback'):
            m = vm(elf, ['apmngr_hdap_add', 'apmngr_hdap_get_direct'])
            entry, firmware, peer = 0x100000, 0x101000, 0x102000
            own, other = (bytes.fromhex('020000000003'), bytes.fromhex('020000000001')) if upper else (bytes.fromhex('020000000001'), bytes.fromhex('020000000003'))
            m.u.mem_write(entry + 0x48, own)
            m.u.mem_write(peer, other)
            m.word(entry + 0x14, 1)
            m.word(entry + 0x40, 123)
            trace, allocated, freed, callbacks = [], [], [], []
            def text(at):
                return bytes(m.u.mem_read(at, 256)).split(b'\0', 1)[0]
            m.handlers[0x407b90] = lambda: m.ret(len(text(m.arg(0))))
            m.handlers[0x407920] = lambda: (m.u.mem_write(m.arg(0), (text(m.arg(1)) + bytes(m.arg(2)))[:m.arg(2)]), m.ret(m.arg(0)))
            def snprintf():
                m.u.mem_write(m.arg(2), elf.read(m.arg(2), 64))
                assert text(m.arg(2)) == b'%s-%.4d'
                value = text(arg(m, 3)) + b'-' + f'{arg(m, 4):04d}'.encode()
                m.u.mem_write(m.arg(0), value[:m.arg(1)-1] + b'\0')
                m.ret(len(value))
            m.handlers[0x4077b0] = snprintf
            m.handlers[SYM['apmngr_db_entry_get_by_mac'][0]] = lambda: m.ret(-1)
            m.handlers[SYM['apmngr_db_template_get'][0]] = lambda: m.ret(-1)
            m.handlers[SYM['apdb_hwver_exist_by_id'][0]] = lambda: m.ret(1)
            m.handlers[SYM['apdb_get_ap_by_id'][0]] = lambda: (m.u.mem_write(m.arg(2) + 0xda, b'NativeHDAP\0'), m.ret(0))
            def allocate():
                value = 5 if not allocated else 7
                if fault == ('first_alloc' if not allocated else 'second_alloc'):
                    value = 0xffff
                allocated.append(value)
                m.ret(value)
            m.handlers[SYM['apmngr_db_id_alloc'][0]] = allocate
            m.handlers[SYM['apmngr_db_id_free'][0]] = lambda: (freed.append([m.arg(0), m.arg(1)]), m.ret(0))
            def database():
                trace.append(['database', bytes(m.u.mem_read(m.arg(0) + 0x48, 6)).hex(), bytes(m.u.mem_read(m.arg(2), 6)).hex(), text(m.arg(0) + 0x4e).decode()])
                assert bytes(m.u.mem_read(m.arg(1), 4)) == bytes.fromhex('00050007')
                m.ret(-1 if fault == 'database' else 0)
            m.handlers[SYM['apmngr_db_hdap_add'][0]] = database
            for name in ('apmngr_db_sync_ap_entry', 'apmngr_db_datasync_ap_entry'):
                m.handlers[SYM[name][0]] = lambda name=name: (trace.append([name]), m.ret(0))
            def event():
                kind = m.arg(0)
                identity = int.from_bytes(m.u.mem_read(m.arg(1) + 0x10, 2), 'big')
                mac = bytes(m.u.mem_read(m.arg(1) + 0x48, 6)).hex()
                trace.append(['event', kind, identity, mac])
                callbacks.append(kind)
                failed = kind == 0 and fault == ('first_callback' if callbacks.count(0) == 1 else 'second_callback')
                m.ret(-1 if failed else 0)
            m.handlers[SYM['apmngr_evt_notify'][0]] = event
            m.u.reg_write(UC_MIPS_REG_A3, 1)
            m.word(0x1f0010, 1)
            result = execute(m, 'apmngr_hdap_add', entry, firmware, peer)
            expected = []
            if fault not in ('first_alloc', 'second_alloc'):
                expected.append(['database', '020000000001', '020000000003', 'NativeHDAP-0005'])
                if fault != 'database':
                    expected += [['apmngr_db_sync_ap_entry'], ['apmngr_db_datasync_ap_entry'], ['event', 0, 5, '020000000001']]
                    if fault != 'first_callback':
                        expected += [['event', 0, 7, '020000000003']]
                    if fault in ('first_callback', 'second_callback'):
                        expected += [['event', 3, 5 if fault == 'first_callback' else 7, '020000000001' if fault == 'first_callback' else '020000000003']]
            assert trace == expected, (upper, fault, trace, expected)
            assert result == ((7 if upper else 5) if fault == 'none' else 0xffff), (upper, fault, result)
            assert freed == ([[2, 5], [2, 7]] if fault in ('database', 'first_callback', 'second_callback') else [[2, 5]] if fault == 'second_alloc' else [])
            rows.append(dict(upper_first=upper, fault=fault, result=result, trace=trace, allocated=allocated, freed=freed))
    return rows


def name_edits(elf):
    objects = {s[3]: int(s[0], 16) for line in (ROOT / 'firmware/usr/sbin/uac_symbol_obj').read_text().splitlines() if len(s := line.split()) == 4}
    rows = []
    cases = [
        ('left', 1, 'Old_01', 'Old_02', 'New', 'New_01', 'New_02', 2, True),
        ('right', 3, 'Old_02', 'Old_01', 'New', 'New_02', 'New_01', 2, True),
        ('same-base', 1, 'Old_01', 'Old_02', 'Old', 'Old_01', 'Old_02', 2, True),
        ('same-base-stale-peer', 1, 'Old_01', 'Different_02', 'Old', 'Old_01', 'Different_02', 2, True),
        ('empty', 1, 'Old_01', 'Old_02', '', '_01', '_02', 2, True),
        ('raw-full-name', 1, 'Old_01', 'Old_02', 'New_01', 'New_01_01', 'New_01_02', 2, True),
        ('peer-suffix-decides', 1, 'Old_01', 'Old_01', 'New', 'New_02', 'New_01', 2, True),
        ('nonstandard-peer-suffix', 1, 'Old_01', 'Old_xy', 'New', 'New_x1', 'New_xy', 2, True),
        ('ordinary', 1, 'Old', 'Other', 'New', 'New', 'Other', 1, True),
        ('unused', 1, 'Old_01', 'Old_02', 'New', 'Old_01', 'Old_02', 2, False),
    ]
    for name, own_id, own, peer, requested, want_own, want_peer, kind, used in cases:
        m = vm(elf, ['apmngr_db_entry_cfg_set'])
        table, cfg = 0x110000, 0x100000
        peer_id = 3 if own_id == 1 else 1
        own_at, peer_at = table + own_id * 0x2d8, table + peer_id * 0x2d8
        for key, value in [('apmngr_ap_num_max', 16), ('apmngr_template_num_max', 4), ('apmngr_sensor_num_max', 2), ('g_apmngr_entry_array', table)]:
            m.word(objects[key], value)
        m.word(own_at + 0x1c, int(used))
        m.word(own_at + 0xc, kind)
        m.u.mem_write(own_at + 0x298, peer_id.to_bytes(2, 'big'))
        for at, value in [(own_at + 0x4e, own), (peer_at + 0x4e, peer), (cfg + 0xe, requested)]:
            m.u.mem_write(at, value.encode() + b'\0')
        m.word(own_at + 0x1b8, 0x03040506)
        m.word(peer_at + 0x1b8, 0x05060708)
        m.word(cfg + 0x178, 0x10203040)
        def text(at):
            return bytes(m.u.mem_read(at, 256)).split(b'\0', 1)[0]
        m.handlers[0x407b90] = lambda: m.ret(len(text(m.arg(0))))
        def strncmp():
            a = text(m.arg(0))[:m.arg(2)]
            b = text(m.arg(1))[:m.arg(2)]
            m.ret((a > b) - (a < b))
        m.handlers[0x407010] = strncmp
        m.handlers[0x407920] = lambda: (m.u.mem_write(m.arg(0), (text(m.arg(1)) + bytes(m.arg(2)))[:m.arg(2)]), m.ret(m.arg(0)))
        m.handlers[0x407be0] = lambda: (m.u.mem_write(m.arg(0) + len(text(m.arg(0))), text(m.arg(1))[:m.arg(2)] + b'\0'), m.ret(m.arg(0)))
        execute(m, 'apmngr_db_entry_cfg_set', own_id, cfg)
        actual = [text(own_at + 0x4e).decode(), text(peer_at + 0x4e).decode()]
        assert actual == [want_own, want_peer], (name, actual)
        assert m.word(own_at + 0x1b8) == (0x10203040 if used else 0x03040506)
        assert m.word(peer_at + 0x1b8) == 0x05060708
        rows.append(dict(case=name, own_id=own_id, kind=kind, used=used, own_before=own, peer_before=peer,
                         requested=requested, names=actual, peer_led_unchanged=True))
    return rows


def sqlite_restore(elf):
    """Real SQLite row callback; SQLite itself and containers are not run."""
    objects = {s[3]: int(s[0], 16) for line in (ROOT / 'firmware/usr/sbin/uac_symbol_obj').read_text().splitlines() if len(s := line.split()) == 4}
    cases = [(role, None, False) for role in ('cap', 'cap_xvr', 'cap_router', 're_ap', 're_router', 're_mesh2_router', 'sensor', 're_xvr', 'vap', 'unknown', 'CAP', '')]
    cases += [('cap', peer, reverse) for peer in (None, '', '0', '3', '65535') for reverse in (False, True)
              if ('cap', peer, reverse) not in cases]
    cases.append((None, None, False))
    roles = dict(cap=1, cap_xvr=2, cap_router=3, re_ap=4, re_router=5, re_mesh2_router=6, sensor=7, re_xvr=8, vap=2)
    rows = []
    for role, peer, reverse in cases:
        m = vm(elf, ['apmngr_db_sqlite_ap_cfg_restore', 'apmngr_db_str_to_role'])
        m.u.mem_write(0x670000, elf.read(0x670000, 0x80000))
        table, groups, ctx, values, columns = 0x110000, 0x120000, 0x100000, 0x101000, 0x102000
        # Sensor allocation is a hardware-capacity boundary, not a policy
        # choice. Give its original role branch a valid synthetic slot.
        own_id = 50000 if role == 'sensor' else 1
        index = 20 if role == 'sensor' else own_id
        at = table + index * 0x2d8
        for key, value in [('apmngr_ap_num_max', 16), ('apmngr_template_num_max', 4), ('apmngr_sensor_num_max', 2),
                           ('apmngr_group_num_max', 4), ('apmngr_firm_sensor_num_max', 2),
                           ('g_apmngr_entry_array', table), ('g_apmngr_group_array', groups)]:
            m.word(objects[key], value)
        m.word(ctx, 1)
        m.u.mem_write(at + 0x298, bytes.fromhex('a5a5'))
        fields = [('entry_id', str(own_id)), ('group_id', '0'), ('ap_role', role), ('cap_id', '7'), ('hdap_peer_id', peer)]
        if reverse:
            fields.reverse()
        for i, (key, value) in enumerate(fields):
            kp, vp = 0x103000 + i * 0x100, 0x104000 + i * 0x100
            m.u.mem_write(kp, key.encode() + b'\0')
            m.word(columns + i * 4, kp)
            m.word(values + i * 4, 0 if value is None else vp)
            if value is not None:
                m.u.mem_write(vp, value.encode() + b'\0')
        def text(at):
            return bytes(m.u.mem_read(at, 256)).split(b'\0', 1)[0]
        m.handlers[0x407d10] = lambda: m.ret((text(m.arg(0)) > text(m.arg(1))) - (text(m.arg(0)) < text(m.arg(1))))
        m.handlers[0x4076d0] = lambda: m.ret(int(text(m.arg(0)) or b'0'))
        m.handlers[0x4086b0] = lambda: m.ret(0)  # group-list insertion
        m.handlers[0x408380] = lambda: m.ret(0)  # MAC-hash insertion
        costs = []
        m.handlers[SYM['apmngr_db_id_cost'][0]] = lambda: (costs.append([m.arg(0), m.arg(1)]), m.ret(0))
        skipped = []
        m.handlers[0x407ec0] = lambda: (skipped.append(m.arg(0)), m.ret(0))  # invalid-row DB deletion
        def unexpected():
            raise AssertionError('unexpected helper in bounded SQLite restore vector')
        for target in m.calls:
            if target not in m.handlers and not any(a <= target < a + n for a, n in m.ranges):
                m.handlers[target] = unexpected
        m.u.reg_write(UC_MIPS_REG_A3, columns)
        result = execute(m, 'apmngr_db_sqlite_ap_cfg_restore', ctx, len(fields), values)
        if role is None:
            assert result == 0 and m.word(at + 0x1c) == 0 and skipped == [own_id] and costs == []
            rows.append(dict(role_text=None, peer_value=peer, reversed_columns=reverse, skipped=True, result=result))
            continue
        kind = 2 if peer is not None else 3 if role == 'sensor' else 1
        peer_id = int.from_bytes(m.u.mem_read(at + 0x298, 2), 'big')
        assert result == 0 and m.word(at + 0xc) == kind and m.word(at + 0x14) == roles.get(role, 0), (role, peer, result, kind, m.word(at + 0xc), m.word(at + 0x14), costs)
        assert int.from_bytes(m.u.mem_read(at + 0x18, 2), 'big') == 7
        assert peer_id == (0xa5a5 if peer is None else int(peer or '0'))
        assert costs == [[kind, own_id]]
        rows.append(dict(role_text=role, role=roles.get(role, 0), peer_value=peer, reversed_columns=reverse,
                         entry_id=own_id, kind=kind, cap_id=7, peer_id=peer_id, result=result))
    return rows


def main():
    path, digest = IMAGES['v4']
    elf = ELF32BE(ROOT / path, digest)
    names = ['apmngr_hdap_get_direct', 'apmngr_hdap_check', 'apmngr_hdap_peer_mac_get', 'apmngr_hdap_postfix_get',
             'apmngr_db_hdap_add', 'apmngr_hdap_add', '_apmngr_pkt_join_req_listen', 'apdb_is_hdap_by_id', '_apdb_ap_list_parse',
             '_apdb_pkt_manage', '_apmngr_ap_cfg_insert_sql_gene', 'apmngr_db_sqlite_ap_cfg_restore',
             '_apmngr_pkt_discover_req_listen', 'close_ap_mesh_switch_cb', 'apmngr_db_entry_cfg_set',
             'apmngr_ap_cfg_edit', '_apmngr_jcs_entry_set', 'apmngr_hdap_get_direct_by_name', 'apmngr_db_str_to_role']
    anchors = [dict(name=n, address=hex(SYM[n][0]), size=SYM[n][1], sha256=hashlib.sha256(elf.read(*SYM[n])).hexdigest()) for n in names]
    report = dict(scope=__doc__, binary_sha256=digest, anchors=anchors,
                  directions=directions(elf), proposed_peers=peer_mac(elf), pair_records=pair_records(elf),
                  creation_callbacks=creation_callbacks(elf), name_edits=name_edits(elf), sqlite_restore=sqlite_restore(elf))
    print(json.dumps(report, ensure_ascii=False, indent=2))


if __name__ == '__main__':
    main()
