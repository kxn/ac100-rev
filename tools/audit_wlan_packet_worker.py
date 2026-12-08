#!/usr/bin/env python3
"""Execute V4 WLAN MD5, empty/delete worker branches and ADD/DELETE producer states.

Original JCS deletion coordinator, producer, checksum-update coordinator,
pending-state helpers, packet worker and MD5 timer arm/DB wrappers execute. The checksum contribution body
uses distinct synthetic digests to identify calculation times; full native
serialization is independently exercised by audit_native_config_checksum.py.
JSON access, service disable/delete, bitmap collection, AP/checksum lookup,
RD status/capacity lookup (producer vectors use enabled RD, cap63 and service),
locks, allocators, OS timers, packet containers/assembly, IGMP tail senders and
transport submission are explicit substitutes. No AP,
ACK, real worker thread, timer service or driver is run. Unselected external
services trap instead of silently succeeding.
"""
import hashlib
import itertools
import json
from pathlib import Path

from unicorn.mips_const import UC_MIPS_REG_V1
from audit_checksum_timer import NAMES as TIMER_NAMES
from audit_four_round_paths import IMAGES
from audit_hdap_paths import SYM, execute, vm
from audit_mesh_paths import arg
from audit_mobility_firmware import ELF32BE
from audit_native_config_checksum import OBJECTS

ROOT = Path(__file__).resolve().parents[1]
PRODUCE = '_uac_wserv_update_aps_md5'
WORK = '_uac_wserv_packet_send_callback'
NAMES = ['_uac_wserv_add_cb', '_uac_wserv_del_cb', '_uac_wserv_packet_type_init_cb',
         '_uac_wserv_packet_cur_id_get_by_ap_id', '_uac_wserv_packet_cur_id_set_by_ap_id',
         '_uac_wserv_jcs_del', PRODUCE, WORK, 'apmngr_checksum_update',
         'apmngr_pkt_checksum_pkt_send',
         '_uac_wserv_packet_waiting_status_get_by_ap_id',
         '_uac_wserv_packet_waiting_status_set_by_ap_id',
         '_uac_wserv_packet_md5_type_set_by_ap_id',
         '_uac_wserv_packet_last_send_status_set_by_ap_id',
         '_uac_wserv_packet_type_get_by_wlan_id',
         '_uac_wserv_packet_type_set_by_wlan_id',
         '_uac_wserv_packet_next_cur_id_update_by_ap_id'] + TIMER_NAMES


class Worker:
    def __init__(self, elf, rrm=False):
        self.m = m = vm(elf, NAMES)
        # Every external call is accounted for; only selected services below
        # can execute. Faults cannot take an unreviewed zero-return shortcut.
        for at in m.calls:
            if not any(a <= at < a + n for a, n in m.ranges):
                def trap(at=at):
                    raise AssertionError(f'unselected external service {at:#x}')
                m.handlers.setdefault(at, trap)
        self.trace, self.timers, self.packets = [], [], []
        self.phase = 'disabled-bound'
        self.now = 100
        self.db, self.bitmap, self.mac = 0x110000, 0x100000, 0x100100
        self.pending, self.types, self.packet = 0x140000, 0x141000, 0x150000
        self.entry = self.db + 3 * 728
        self.state = self.pending + 3 * 12
        m.word(self.bitmap, 1 << 3)
        m.u.mem_write(self.mac, bytes.fromhex('020000000003'))
        m.word(0x7598e8, self.pending)
        m.u.mem_write(self.state, bytes.fromhex('ffff010000000000'))
        m.word(self.state + 8, self.types)
        m.word(self.types, self.types + 0x100)
        for name, value in [('apmngr_ap_num_max', 16), ('apmngr_template_num_max', 4),
                            ('apmngr_sensor_num_max', 2), ('g_apmngr_entry_array', self.db)]:
            m.word(OBJECTS[name], value)
        m.word(self.entry + 12, 1)
        m.u.mem_write(self.entry + 16, b'\0\3')
        m.word(self.entry + 0x1c, 1)
        m.word(self.entry + 0x2ac, 1)
        m.u.mem_write(self.entry + 0x2b0, bytes([int(rrm)]))
        m.word(self.entry + 0x30, 0xffffffff)
        for name in ['g_apmngr_timer_md5_send_interval_default',
                     'g_apmngr_timer_md5_send_interval_gap', 'g_apmngr_timer_md5_send_interval_max']:
            m.u.mem_write(OBJECTS[name], elf.read(OBJECTS[name], 2))
        self.desired = bytes(16)

        def handler(name, fn):
            m.handlers[SYM[name][0]] = fn

        def lookup():
            m.u.mem_write(m.arg(1), bytes(m.u.mem_read(self.entry, 728)))
            m.ret(0)

        handler('apmngr_db_entry_get_by_id', lookup)
        handler('apmngr_db_entry_get_by_mac', lookup)
        handler('apmngr_db_get_ap_max', lambda: m.ret(16))
        handler('rdmngr_db_get_rd_status', lambda: m.ret(1))
        handler('rdmngr_db_generate_ap_id', lambda: m.ret(3))
        handler('apmngr_db_capacity_support', lambda: m.ret(1))
        m.handlers[0x4073c0] = lambda: (m.u.mem_write(m.arg(0), bytes(m.arg(2))), m.ret(m.arg(0)))
        handler('rdmngr_profile_get_max_rd_per_ap', lambda: m.ret(1))
        handler('rdmngr_profile_get_max_wlan_per_rd', lambda: m.ret(1))
        handler('rdmngr_db_generate_rd_id', lambda: m.ret((m.arg(0) << 4) | m.arg(1)))

        def get_sum():
            m.u.mem_write(m.arg(1), self.desired)
            m.ret(0)

        def calculate():
            value = hashlib.md5(self.phase.encode()).digest()
            self.trace.append(['calculate', self.phase, value.hex()])
            m.u.mem_write(m.arg(0) + 0x29a, value)
            m.ret(0)

        def update_sum():
            self.desired = bytes(m.u.mem_read(m.arg(1), 16))
            m.u.mem_write(self.entry + 0x29a, self.desired)
            self.trace.append(['desired', self.desired.hex()])
            m.ret(0)

        # Original JCS orchestration executes through the native producer.
        # JSON and service DB mutations are explicit terminal substitutes.
        m.handlers[0x4082a0] = lambda: m.ret(self.bitmap)
        m.handlers[0x407ab0] = lambda: m.ret(0x1b0000)
        m.handlers[0x406ff0] = lambda: m.ret(3)
        m.handlers[0x407440] = lambda: m.ret(3)
        m.handlers[0x4074d0] = lambda: m.ret(0x1b0010)
        m.handlers[0x4075e0] = lambda: m.ret(0)
        handler('wserv_db_get_entry_by_id', lambda: m.ret(0))
        handler('uac_wservice_callback_proc', lambda: (self.trace.append(['service_event', m.arg(0)]), m.ret(0)))
        def disable():
            assert m.arg(0) == 3 and m.arg(1) == SYM['_uac_wserv_del_cb'][0]
            self.phase = 'disabled-bound'
            self.trace.append(['disable'])
            m.ret(0)
        def bitmap():
            assert m.arg(0) == 3
            m.word(m.arg(1), 1 << 3)
            m.word(arg(m, 3), 1)
            self.trace.append(['bound_bitmap'])
            m.ret(0)
        def remove():
            assert m.arg(0) == 3
            self.phase = 'deleted'
            self.trace.append(['entry_delete'])
            m.ret(0)
        handler('wserv_db_entry_disable', disable)
        handler('wserv_db_entry_get_binded_ap_id_bm', bitmap)
        handler('wserv_db_entry_del', remove)
        handler('uac_wservice_sync_all_wlan_to_re', lambda: (self.trace.append(['child_sync']), m.ret(0)))

        handler('apmngr_db_checksum_get', get_sum)
        handler('apmngr_checksum_caculate', calculate)
        handler('apmngr_db_checksum_update', update_sum)
        handler('serv_wtp_address_arg_init', lambda: m.ret(0))
        handler('serv_wtp_address_arg_destroy', lambda: m.ret(0))
        handler('apmngr_db_get_addr_by_capacity', lambda: (m.word(m.arg(1) + 8, 1), m.ret(0)))
        handler('serv_user_defined_packet_send', lambda: (self.trace.append(['schedule_worker']), m.ret(0)))
        for n in ['_uac_wserv_igmp_snooping_switch_to_ap', '_uac_wserv_igmp_query_switch_to_ap']:
            handler(n, lambda n=n: (self.trace.append([n]), m.ret(0)))

        def alloc():
            m.ret(0x160000)

        def timer_add():
            value = bytes(m.u.mem_read(arg(m, 3) + 2, 16)).hex()
            self.timers.append([m.arg(0), value])
            self.trace.append(['arm', m.arg(0), value])
            m.ret(101 + len(self.timers))

        m.handlers[0x408450] = alloc
        m.handlers[0x407ff0] = timer_add
        m.handlers[0x407f20] = lambda: m.ret(0)
        m.handlers[0x407e70] = lambda: (m.ret(0), m.u.reg_write(UC_MIPS_REG_V1, self.now))
        m.handlers[0x407df0] = lambda: m.ret(0)
        m.handlers[0x4082d0] = lambda: m.ret(0)
        m.handlers[0x407f30] = lambda: m.ret(0)
        m.handlers[0x589da8] = lambda: m.ret(0)
        # Native packet construction is observed before assembly, not encoded
        # by a synthetic serializer. The worker chooses the actual IE/type.
        handler('cw_user_send_pkt_node_create', lambda: (m.word(self.packet + 12, self.packet + 0x100), m.ret(self.packet)))
        handler('cw_user_send_pkt_node_destroy', lambda: m.ret(0))
        handler('cw_parsed_pkt_create', lambda: m.ret(self.packet + 0x1000))
        handler('cw_parsed_pkt_destroy', lambda: m.ret(0))

        def message():
            if m.arg(1) == 0x403:
                kind, value = 0x403, bytes(m.u.mem_read(m.arg(2), 2)).hex()
            else:
                assert m.arg(1) == 0x25 and arg(m, 3) == 1 and arg(m, 4) == 0x41
                kind, value = 0x41, bytes(m.u.mem_read(arg(m, 5), 16)).hex()
            self.packets.append([kind, value])
            self.trace.append(['packet', kind, value])
            m.ret(0)

        handler('cw_service_msg_add', message)
        handler('cw_pkt_buf_create', lambda: m.ret(self.packet + 0x2000))
        handler('cw_pkt_buf_destroy', lambda: m.ret(0))
        handler('capwap_parsed_packet_dump', lambda: m.ret(0))
        handler('serv_packet_send', lambda: (self.trace.append(['direct_send', m.arg(2)]), m.ret(0)))
        m.handlers[0x51ad88] = lambda: m.ret(0)
        handler('capwap_packet_assemble', lambda: m.ret(0))
        m.handlers[0x4086b0] = lambda: m.ret(0)

    def delete(self):
        execute(self.m, '_uac_wserv_jcs_del', 0x1b1000, 0x1b2000)
        assert self.phase == 'deleted'
        assert [row[0] for row in self.trace][:7] == ['service_event', 'disable', 'bound_bitmap', 'calculate', 'desired', 'entry_delete', 'child_sync']

    def produce(self, phase):
        self.phase = phase
        return execute(self.m, PRODUCE, self.bitmap, 1)

    def drain(self):
        return execute(self.m, WORK, self.mac, 0x170000)

    def bytes(self):
        return bytes(self.m.u.mem_read(self.state, 5)).hex()


def vectors(elf):
    rows = []
    for rrm, second in itertools.product((False, True), (False, True)):
        w = Worker(elf, rrm)
        w.delete()
        if second:
            assert w.produce('later-edit') == 0
        before = w.bytes()
        result = w.drain()
        saved = hashlib.md5(('later-edit' if second else 'disabled-bound').encode()).hexdigest()
        assert w.desired.hex() == saved
        assert w.timers == ([] if rrm else [[10, saved]])
        assert w.bytes() == 'ffff000000' and result == 1
        assert w.drain() == 1 and len(w.timers) == int(not rrm)
        rows.append(dict(rrm=rrm, later_update=second, before=before, after=w.bytes(),
                         result=result, desired=saved, timers=w.timers, trace=w.trace))
    for kind in (2, 3):
        w = Worker(elf)
        w.m.u.mem_write(w.state, b'\0\0\1\1\0')
        w.m.u.mem_write(w.types + 0x100, bytes([kind]))
        first = w.drain()
        assert first == 1 and w.packets == [[0x403, '0101']]
        assert w.timers == []
        rows.append(dict(delete_type=kind, result=first, after=w.bytes(),
                         type_after=int(w.m.u.mem_read(w.types + 0x100, 1)[0]), trace=w.trace))
    w = Worker(elf)
    w.delete()
    assert w.drain() == 1 and len(w.timers) == 1
    saved = list(w.timers[0])
    w.m.u.mem_write(w.entry + 0x2b0, b'\1')
    w.m.u.mem_write(w.state + 2, b'\1')
    assert w.produce('later-edit') == 0 and w.drain() == 1
    assert w.timers == [saved] and w.bytes() == 'ffff000000'
    rows.append(dict(scenario='rrm_existing_timer', rrm=True, timers=w.timers,
                     desired=w.desired.hex(), after=w.bytes(), trace=w.trace))
    w = Worker(elf)
    w.delete()
    w.m.u.mem_write(w.state + 4, b'\1')
    assert w.drain() == 3 and w.timers == []
    assert w.bytes() == 'ffff010100'  # busy retry preserves waiting/MD5 flag
    assert w.drain() == 1 and len(w.timers) == 1
    rows.append(dict(scenario='busy_then_drain', timers=w.timers,
                     after=w.bytes(), desired=w.desired.hex(), trace=w.trace))
    w = Worker(elf)
    w.delete()
    assert w.drain() == 1 and len(w.timers) == 1
    saved = list(w.timers[0])
    w.m.u.mem_write(w.entry + 0x2b0, b'\1')
    w.m.u.mem_write(w.state + 2, b'\1')
    assert w.produce('later-edit') == 0
    w.phase = 'rf-edit'
    assert execute(w.m, 'apmngr_checksum_update', w.entry, 1) == 0
    direct = hashlib.md5(b'rf-edit').hexdigest()
    assert w.packets == [[0x41, direct]] and w.timers == [saved]
    assert w.drain() == 1 and w.bytes() == 'ffff000000' and w.timers == [saved]
    rows.append(dict(scenario='rf_direct_and_rrm_wlan', desired=w.desired.hex(),
                     packets=w.packets, timers=w.timers, after=w.bytes(), trace=w.trace))
    return rows


def producer_vectors(elf):
    rows = []
    for waiting, high, low, operation in itertools.product((0, 1), (0, 0x10, 0x20), (0, 1, 2, 3), (1, 2)):
        w = Worker(elf)
        w.m.u.mem_write(w.state + 2, bytes([waiting]))
        w.m.u.mem_write(w.types + 0x100, bytes([high | low]))
        binding, service = 0x180000, 0x181000
        w.m.word(binding, 0x31)
        w.m.u.mem_write(binding + 4, b'\1')
        w.m.word(service + 0x11b, 1)
        name = '_uac_wserv_add_cb' if operation == 1 else '_uac_wserv_del_cb'
        result = execute(w.m, name, binding, service)
        value = int(w.m.u.mem_read(w.types + 0x100, 1)[0])
        expected = (high | operation) if not waiting else ((0x13 if operation == 1 else 0x12) if high == 0x10 else (high | (1 if operation == 1 else 0)))
        assert result == 0 and value == expected, (waiting, high, low, operation, result, value, expected)
        rows.append(dict(waiting=bool(waiting), before=high | low, operation=operation, after=value))
    return rows


def main():
    path, digest = IMAGES['v4']
    elf = ELF32BE(ROOT / path, digest)
    anchors = [dict(name=n, address=hex(SYM[n][0]), size=SYM[n][1],
                    sha256=hashlib.sha256(elf.read(*SYM[n])).hexdigest()) for n in NAMES]
    join = '_apmngr_pkt_join_req_listen'
    static_join = dict(name=join, address=hex(SYM[join][0]), size=SYM[join][1],
                       sha256=hashlib.sha256(elf.read(*SYM[join])).hexdigest())
    print(json.dumps(dict(scope=__doc__, binary_sha256=digest, anchors=anchors,
                          static_join_anchor=static_join,
                          join_scope='Static Join callsite 0x556c24 updates the DB checksum after run-state/connect work; the full Join is not executed here.',
                          rows=vectors(elf), producer_rows=producer_vectors(elf)), indent=2))


if __name__ == '__main__':
    main()
