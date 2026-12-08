#!/usr/bin/env python3
"""Execute V4 enter-RUN and live IGMP whitelist dispatch branches.

Original MIPS executes the enter-RUN coordinator, initial helper, change
producer, per-AP callback and packet sender. DB/address/collector, allocation,
packet containers/assembly, checksum update and timer services are explicit
substitutes. Foreach records its callback argument; callback execution is a
separate set of vectors. No socket, worker, real timer or AP driver runs.
"""
import hashlib
import itertools
import json
from pathlib import Path

from audit_four_round_paths import IMAGES
from audit_hdap_paths import SYM, execute, vm
from audit_mesh_paths import arg
from audit_mobility_firmware import ELF32BE

ROOT = Path(__file__).resolve().parents[1]
INITIAL = '_uac_wserv_igmp_white_list_to_ap'
CALLBACK = '_uac_wserv_send_igmp_white_list_to_all_ap_cb'
CHANGE = 'uac_wservice_igmp_white_list_change'
ENTER = '_uac_wserv_ap_enter_run'
SEND = '_uac_wserv_pkt_igmp_group_policy_send'
NAMES = [INITIAL, CALLBACK, CHANGE, ENTER, SEND]


def vector(elf, mode, count, fault):
    names = [CHANGE] if mode == 'change' else [INITIAL, SEND] if mode == 'initial' else [CALLBACK, SEND] if mode == 'callback' else [ENTER, INITIAL, SEND]
    m = vm(elf, names)
    trace = []
    entry, payload, collection = 0x100000, 0x101000, 0x110000
    m.u.mem_write(entry + 16, b'\0\3')
    m.word(payload, collection)
    m.u.mem_write(payload + 4, bytes([count]))
    if mode == 'callback':
        for i in range(count):
            at = collection + 28 * i
            m.word(at, i)
            m.u.mem_write(at + 4, b'\1\0\0\0\xef\1\2' + bytes([i + 1]) + bytes(12))
            m.u.mem_write(at + 24, b'\1')

    def handler(name, fn):
        m.handlers[SYM[name][0]] = fn

    def lookup_entry():
        trace.append(['entry', m.arg(0)])
        m.u.mem_write(m.arg(1), bytes(728))
        m.u.mem_write(m.arg(1) + 16, b'\0\3')
        m.ret(-1 if fault == 'entry' else 0)

    handler('apmngr_db_entry_get_by_id', lookup_entry)
    m.handlers[0x408450] = lambda: m.ret(0 if fault == ('allocate' if m.arg(0) == 896 else 'policy_allocate') else (collection if m.arg(0) == 896 else 0x130000))
    m.handlers[0x407df0] = lambda: m.ret(0)
    m.handlers[0x408190] = lambda: m.ret(0)  # diagnostic address formatter

    def collect():
        trace.append(['collect', count])
        m.u.mem_write(m.arg(1), bytes([count]))
        for i in range(count):
            at = m.arg(0) + 28 * i
            m.word(at, i)
            m.u.mem_write(at + 4, b'\1\0\0\0\xef\1\2' + bytes([i + 1]) + bytes(12))
            m.u.mem_write(at + 24, b'\1')
        m.ret(-1 if fault == 'collect' else 0)

    handler('uac_wservice_igmp_white_list_collect', collect)
    handler('serv_wtp_address_arg_init', lambda: (trace.append(['address_init']), m.ret(-1 if fault == 'init' else 0)))
    handler('serv_wtp_address_arg_destroy', lambda: (trace.append(['address_destroy']), m.ret(0)))

    def address():
        selector = [arg(m, i) for i in range(2, 7)]
        assert m.arg(0) == 3 and selector == [1, 1, 0x15f0000, 1, 43], selector
        trace.append(['lookup', *selector])
        m.word(m.arg(1) + 8, 0 if fault == 'no_recipient' else 1)
        m.ret(-1 if fault == 'lookup' else 0)

    handler('apmngr_db_get_addr_by_capacity', address)
    handler('cw_pkt_buf_create', lambda: m.ret(0 if fault == 'buffer' else 0x140000))
    handler('cw_pkt_buf_destroy', lambda: m.ret(0))

    def parsed():
        assert m.arg(0) == 7
        m.ret(0 if fault == 'parsed' else 0x141000)

    handler('cw_parsed_pkt_create', parsed)
    handler('cw_parsed_pkt_destroy', lambda: m.ret(0))
    m.handlers[0x51ad88] = lambda: m.ret(0)
    handler('capwap_parsed_packet_dump', lambda: m.ret(0))

    def message():
        assert m.arg(1) == 0x25 and arg(m, 3) == 1 and arg(m, 4) == 0x74
        data = arg(m, 5)
        assert m.word(data) == count
        pointer = m.word(data + 4)
        for i in range(count):
            actual = bytes(m.u.mem_read(pointer + i * 24, 24))
            assert actual == b'\1\0\0\0\1\0\0\0\xef\1\2' + bytes([i + 1]) + bytes(12), (mode, count, fault, i, actual.hex())
        trace.append(['private74', count])
        m.ret(-1 if fault == 'message' else 0)

    handler('cw_service_msg_add', message)
    handler('capwap_packet_assemble', lambda: m.ret(-1 if fault == 'assemble' else 0))
    handler('serv_packet_send', lambda: (trace.append(['send', m.arg(2)]), m.ret(-1 if fault == 'send' else 0)))

    def checksum():
        assert m.arg(0) == entry and m.arg(1) == 0
        trace.append(['checksum'])
        m.ret(-1 if fault == 'checksum' else 0)

    handler('apmngr_checksum_update', checksum)
    handler('apmngr_db_timer_md5_send_interval_default_get', lambda: (trace.append(['timer_default']), m.ret(17)))
    handler('apmngr_entry_timer_start', lambda: (trace.append(['timer', m.arg(0), m.arg(1), m.arg(2)]), m.ret(-1 if fault == 'timer' else 0)))

    def foreach():
        assert m.arg(0) == 0x15f0000 and m.arg(1) == SYM[CALLBACK][0]
        assert m.word(m.arg(2)) == collection
        assert bytes(m.u.mem_read(m.arg(2) + 4, 1)) == bytes([count])
        trace.append(['foreach', m.arg(0), hex(m.arg(1)), count])
        m.ret(-1 if fault == 'foreach' else 0)

    handler('apmngr_db_foreach_proc', foreach)
    handler('uac_wservice_get_ap_radio_cnt', lambda: m.ret(-1 if fault == 'radio_count' else 2))
    handler('uac_wservice_ap_enter_run', lambda: (trace.append(['wlan_enter']), m.ret(-1 if fault == 'wlan_enter' else 0)))
    for name in ['_uac_wserv_igmp_snooping_parameter_to_ap', '_uac_wserv_igmp_query_parameter_to_ap', '_uac_wserv_igmp_snooping_switch_to_ap', '_uac_wserv_igmp_query_switch_to_ap']:
        handler(name, lambda name=name: (trace.append([name]), m.ret(0)))

    name = dict(initial=INITIAL, callback=CALLBACK, change=CHANGE, enter=ENTER)[mode]
    result = execute(m, name, *( (entry, 0 if fault == 'null_payload' else payload) if mode == 'callback' else (3, 1) if mode == 'enter' else (3,) if mode == 'initial' else () ))
    sends = sum(t[0] == 'send' for t in trace)
    before_send = {'init', 'lookup', 'no_recipient', 'buffer', 'parsed', 'message', 'assemble'}
    if count != 0:
        before_send.add('policy_allocate')
    if mode in ('initial', 'enter'):
        before_send |= {'entry', 'allocate', 'collect'}
        if mode == 'enter':
            before_send |= {'radio_count', 'wlan_enter'}
        assert sends == int(count != 0 and fault not in before_send), (mode, count, fault, trace)
        assert not any(t[0] in ('checksum', 'timer') for t in trace)
    elif mode == 'callback':
        assert sends == int(fault not in before_send | {'null_payload'}), (mode, count, fault, trace)
        assert sum(t[0] == 'checksum' for t in trace) == int(sends == 1 and fault != 'send')
        assert sum(t[0] == 'timer' for t in trace) == int(sends == 1 and fault not in ('send', 'checksum'))
        if sends and fault not in ('send', 'checksum', 'timer'):
            assert trace[-5:] == [['send', 1], ['checksum'], ['timer_default'], ['timer', 3, 1, 17], ['address_destroy']]
    else:
        assert sum(t[0] == 'foreach' for t in trace) == int(fault not in ('allocate', 'collect'))
    expected = 0
    if mode == 'change':
        expected = 0xffffffff if fault in ('allocate', 'collect', 'foreach') else 0
    elif mode == 'callback':
        expected = int(fault != 'no_recipient' and fault in before_send | {'null_payload', 'send', 'checksum', 'timer'})
    elif mode == 'initial':
        expected = 0xffffffff if fault in {'entry', 'allocate', 'collect'} or count and fault in before_send - {'no_recipient'} | {'send'} else 0
    elif fault in ('entry', 'radio_count', 'wlan_enter'):
        expected = 0xffffffff
    assert result == expected, (mode, count, fault, result, expected, trace)
    return dict(mode=mode, count=count, fault=fault, result=result, trace=trace)


def main():
    path, digest = IMAGES['v4']
    elf = ELF32BE(ROOT / path, digest)
    faults = ['none', 'entry', 'allocate', 'collect', 'init', 'lookup', 'no_recipient', 'buffer', 'parsed', 'policy_allocate', 'message', 'assemble', 'send', 'checksum', 'timer', 'null_payload', 'foreach', 'radio_count', 'wlan_enter']
    rows = [vector(elf, mode, count, fault) for mode, count, fault in itertools.product(('initial', 'callback', 'change', 'enter'), (0, 1, 32), faults)]
    anchors = [dict(name=n, address=hex(SYM[n][0]), size=SYM[n][1], sha256=hashlib.sha256(elf.read(*SYM[n])).hexdigest()) for n in NAMES]
    print(json.dumps(dict(scope=__doc__, binary_sha256=digest, anchors=anchors, rows=rows), indent=2))


if __name__ == '__main__':
    main()
