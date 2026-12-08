#!/usr/bin/env python3
"""Execute V4 balance/band master wrappers and their complete packet senders.

DB/capability/address reads, balance connection bookkeeping, packet allocation,
list initialization, element append, assembly and serv_packet_send are explicit
substitutes. Original coordinators decide recipient gates, element grouping and
submission failure returns. Captured element values are the native sender's
inputs to cw_service_msg_add, not a claim to execute its serializer or driver.
No ACK, thread, service or network runs; unknown external targets trap.
"""
import hashlib
import json
from unicorn.mips_const import UC_MIPS_REG_SP
from audit_four_round_paths import IMAGES, Machine
from audit_hdap_paths import SYM
from audit_mobility_firmware import ELF32BE
from audit_rate_projection import ROOT

NAMES = ['balance_multilink_callback_balance_wtp_add', 'balance_packet_send',
         'band_navigation_wtp_packt_send', 'band_navigation_packet_send']


def scenario(elf, kind, enabled, recipient, failure):
    m = Machine(elf, [SYM[n] for n in NAMES])
    elements, packets = [], []
    address_queries = []

    def entry():
        m.u.mem_write(m.arg(1), bytes(728))
        m.u.mem_write(m.arg(1) + 16, b'\0\1')
        m.ret(0)

    def address():
        sp = m.u.reg_read(UC_MIPS_REG_SP)
        capability = m.word(sp + 24) if m.word(sp + 20) else None
        address_queries.append(dict(role_mask=m.word(sp+16), capability=capability))
        m.word(m.arg(1) + 8, int(recipient))
        m.ret(0)

    def config():
        out = m.arg(0)
        if kind == 'balance':
            m.word(out, int(enabled))
            m.word(out + 20, (-65) & 0xffffffff)
        else:
            for i, value in enumerate((0, int(enabled), 20, 4, 10)):
                m.word(out + i*4, value)
        m.ret(0)

    def add():
        sp = m.u.reg_read(UC_MIPS_REG_SP)
        typ, value = m.word(sp+16), m.word(sp+20)
        size = 8 if typ == 0x26 else 4
        elements.append(dict(type=typ, value=bytes(m.u.mem_read(value, size)).hex()))
        m.ret(0)

    def send():
        assert m.arg(2) == 1
        packets.append(list(elements))
        m.ret(-1 if failure else 0)

    m.handlers[0x4073c0] = lambda: (m.u.mem_write(m.arg(0), bytes(m.arg(2))), m.ret(m.arg(0)))
    m.handlers[0x51ad88] = lambda: m.ret(0)
    m.handlers[SYM['apmngr_db_entry_get_by_id'][0]] = entry
    m.handlers[SYM['apmngr_db_get_addr_by_capacity'][0]] = address
    for name in ('serv_wtp_address_arg_init', 'serv_wtp_address_arg_destroy', 'balance_wtp_connect_ac',
                 'cw_parsed_pkt_destroy', 'cw_pkt_buf_destroy', 'capwap_packet_assemble'):
        m.handlers[SYM[name][0]] = lambda: m.ret(0)
    for name in ('balance_db_config_get', 'band_navigation_db_get'):
        m.handlers[SYM[name][0]] = config
    m.handlers[SYM['cw_pkt_buf_create'][0]] = lambda: m.ret(0x110000)
    m.handlers[SYM['cw_parsed_pkt_create'][0]] = lambda: m.ret(0x111000)
    m.handlers[SYM['cw_service_msg_add'][0]] = add
    m.handlers[SYM['serv_packet_send'][0]] = send
    for at in m.calls - m.handlers.keys():
        if any(a <= at < a+n for a,n in m.ranges):
            continue
        def trap(at=at):
            raise AssertionError(('unreviewed early master callee', hex(at)))
        m.handlers[at] = trap
    root = NAMES[0 if kind == 'balance' else 2]
    result = m.run(SYM[root][0], 1)
    expected = [dict(type=0x26, value='00000001' + ('00000001' if enabled else '00000000'))]
    if enabled:
        expected += [dict(type=0x3e, value='ffffffbf')]
    if kind == 'band-navigation':
        expected = [dict(type=0x3a, value=('01' if enabled else '00')+'14040a')]
    assert packets == ([expected] if recipient else []), packets
    assert result == (0xffffffff if recipient and failure else 0), result
    assert address_queries == [dict(role_mask=0x15f0000, capability=3 if kind=='band-navigation' else None)], address_queries
    return dict(kind=kind, enabled=enabled, recipient=recipient, submission_failed=failure,
                result=result, packets=packets, address_queries=address_queries)


def main():
    path, digest = IMAGES['v4']
    elf = ELF32BE(ROOT/path, digest)
    rows = [scenario(elf,kind,enabled,recipient,failure) for kind in ('balance','band-navigation')
            for enabled in (False,True) for recipient in (False,True) for failure in (False,True)]
    anchors = [dict(name=n,address=hex(SYM[n][0]),size=SYM[n][1],sha256=hashlib.sha256(elf.read(*SYM[n])).hexdigest()) for n in NAMES]
    print(json.dumps(dict(scope=__doc__,binary_sha256=digest,anchors=anchors,rows=rows),indent=2))


if __name__ == '__main__':
    main()
