#!/usr/bin/env python3
"""Execute original RSSI registration/cache and statistics master sender.

Original registration, consumer getters, cache update, roam DB set, stats DB
get, stats master callback, packet producer/sender and roam master coordinator
execute. Locks/libc, AP/recipient queries, packet containers/assembly and final
serv_packet_send are explicit substitutes. The roam coordinator's66, RF-info,
9d and terminal57 helpers are explicit substitutes recording invocation and
submission failure. Unreviewed external calls trap. No ACK is offered to the
original callbacks; no firmware thread, controller or driver runs.
"""
import hashlib
import json
from audit_four_round_paths import IMAGES
from audit_hdap_paths import SYM, execute, vm
from audit_mesh_paths import arg
from audit_mobility_firmware import ELF32BE
from audit_rate_projection import ROOT, OBJECTS

NAMES = ['stats_db_ctl_rssi_register', 'stats_db_ctl_rssi_update',
         '_wsta_roam_rssi_switch', '_wsta_roam_rssi_interval',
         'wsta_roam_db_cfg_set', 'stats_db_ctl_get', '_stats_ctl_pkt_send_cb',
         '_stats_ctl_packet_send', '_stats_ctl_packet_create',
         '_wsta_intelligent_roam_ctl_pkt_send_cb']


def machine(elf):
    m = vm(elf, NAMES)
    for kind, _, va, _, size, _, _, _ in elf.segments:
        if kind == 1:
            m.u.mem_write(va, elf.read(va, size))
    return m


def trap_unknown(m):
    for at in m.calls - m.handlers.keys():
        if not any(a <= at < a + n for a, n in m.ranges):
            def trap(at=at):
                raise AssertionError(('unreviewed statistics callee', hex(at)))
            m.handlers[at] = trap


def registration(elf, enabled, interval):
    m = machine(elf)
    trap_unknown(m)
    cfg, out = 0x110000, 0x111000
    raw = bytearray(34)
    raw[31], raw[32:34] = enabled, interval.to_bytes(2, 'big')
    m.u.mem_write(cfg, bytes(raw))
    assert execute(m, 'wsta_roam_db_cfg_set', cfg) == 0
    execute(m, 'stats_db_ctl_rssi_register', SYM['_wsta_roam_rssi_switch'][0], SYM['_wsta_roam_rssi_interval'][0])
    assert m.word(OBJECTS['rssi_reg_num']) == 1
    execute(m, 'stats_db_ctl_rssi_update')
    assert execute(m, 'stats_db_ctl_get', out) == 0
    control = bytes(m.u.mem_read(out, 10))
    expire = m.word(OBJECTS['stats_nbr_expire_time'])
    # Editing the roam DB does not recalculate the registered stats cache.
    raw[31], raw[32:34] = 1 - enabled, (17 if interval != 17 else 30).to_bytes(2, 'big')
    m.u.mem_write(cfg, bytes(raw))
    assert execute(m, 'wsta_roam_db_cfg_set', cfg) == 0
    assert execute(m, 'stats_db_ctl_get', out) == 0
    assert bytes(m.u.mem_read(out, 10)) == control
    assert m.word(OBJECTS['stats_nbr_expire_time']) == expire
    return dict(enabled=bool(enabled), interval=interval,
                wire=(control[:3] + control[4:]).hex(), neighbor_age=expire,
                cache_unchanged_after_roam_db_set=True)


def sender(elf, recipient, failure):
    m = machine(elf)
    trace = []

    def lookup():
        m.u.mem_write(m.arg(1), bytes(728))
        m.u.mem_write(m.arg(1) + 16, b'\0\1')
        m.ret(-1 if failure == 'lookup' else 0)

    m.handlers[SYM['apmngr_db_entry_get_by_id'][0]] = lookup
    m.handlers[SYM['serv_wtp_address_arg_init'][0]] = lambda: m.ret(-1 if failure == 'address_init' else 0)

    def address():
        selection = [arg(m, i) for i in range(2, 7)]
        assert selection == [1, 1, 0x15f0000, 1, 24]
        trace.append(['recipient', selection])
        m.word(m.arg(1) + 8, int(recipient))
        m.ret(0)

    m.handlers[SYM['apmngr_db_get_addr_by_capacity'][0]] = address
    m.handlers[SYM['serv_wtp_address_arg_destroy'][0]] = lambda: m.ret(0)
    m.handlers[SYM['cw_pkt_buf_create'][0]] = lambda: m.ret(0 if failure == 'buffer' else 0x120000)
    m.handlers[SYM['cw_pkt_buf_destroy'][0]] = lambda: m.ret(0)
    m.handlers[SYM['cw_parsed_pkt_create'][0]] = lambda: m.ret(0 if failure == 'packet' else 0x121000)
    m.handlers[SYM['cw_parsed_pkt_destroy'][0]] = lambda: m.ret(0)
    m.handlers[0x51ad88] = lambda: m.ret(0)

    def element():
        assert m.arg(1) == 0x25 and arg(m, 4) == 0x55
        value = bytes(m.u.mem_read(arg(m, 5), 10))
        trace.append(['control', (value[:3] + value[4:]).hex()])
        m.ret(0)

    m.handlers[SYM['cw_service_msg_add'][0]] = element
    m.handlers[SYM['capwap_packet_assemble'][0]] = lambda: m.ret(-1 if failure == 'assemble' else 0)
    m.handlers[SYM['serv_packet_send'][0]] = lambda: (trace.append(['send', m.arg(2)]), m.ret(-1 if failure == 'send' else 0))
    trap_unknown(m)
    result = execute(m, '_stats_ctl_pkt_send_cb', 1)
    sends = [r for r in trace if r[0] == 'send']
    assert len(sends) == int(recipient and failure in ('none', 'send'))
    assert not sends or sends[0][1] == 1
    return dict(recipient=recipient, failure=failure, result=result, trace=trace)


def roaming_callback(elf, failure):
    m = machine(elf)
    trace = []

    def cfg():
        m.u.mem_write(m.arg(0), b'\1\1' + bytes(32))
        m.ret(0)

    def entry():
        m.u.mem_write(m.arg(1), bytes(728))
        m.word(m.arg(1) + 12, 1)
        m.u.mem_write(m.arg(1) + 16, b'\0\1')
        m.ret(0)

    def send(name):
        trace.append(name)
        m.ret(-1 if failure == name else 0)

    m.handlers[SYM['wsta_roam_db_cfg_get'][0]] = cfg
    m.handlers[SYM['apmngr_db_entry_get_by_id'][0]] = entry
    m.handlers[SYM['rdmngr_working_channel_send_by_ap_id'][0]] = lambda: send('66')
    m.handlers[SYM['_wsta_intelligent_roam_set_rd_info'][0]] = lambda: send('rf_info')
    m.handlers[SYM['_wstat_roam_update_wireless_network_mode_to_ap'][0]] = lambda: send('9d')
    # This terminal helper has separate packet/capability evidence already;
    # here its invocation is the end of the original master callback chain.
    m.handlers[0x4897a4] = lambda: send('57')
    trap_unknown(m)
    result = execute(m, '_wsta_intelligent_roam_ctl_pkt_send_cb', 1)
    expected = ['66'] if failure == '66' else ['66', 'rf_info', '9d'] if failure == '9d' else ['66', 'rf_info', '9d', '57']
    assert trace == expected
    assert result == (0 if failure == 'none' else 0xffffffff)
    return dict(failure=failure, result=result, trace=trace)


def main():
    path, digest = IMAGES['v4']
    elf = ELF32BE(ROOT / path, digest)
    anchors = [dict(name=n, address=hex(SYM[n][0]), size=SYM[n][1],
                    sha256=hashlib.sha256(elf.read(*SYM[n])).hexdigest()) for n in NAMES]
    rows = [registration(elf, enabled, interval) for enabled in (0, 1)
            for interval in (0, 1, 17, 30, 120, 121, 3600, 65535)]
    sends = [sender(elf, recipient, failure) for recipient in (False, True)
             for failure in ('none', 'lookup', 'address_init', 'buffer', 'packet', 'assemble', 'send')]
    roaming = [roaming_callback(elf, failure) for failure in ('none', '66', '9d', '57')]
    print(json.dumps(dict(scope=__doc__, binary_sha256=digest,
                          anchors=anchors, rows=rows, sends=sends,
                          roaming_callbacks=roaming), indent=2))


if __name__ == '__main__':
    main()
