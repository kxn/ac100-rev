#!/usr/bin/env python3
"""Execute native WLAN disable -> unbind -> slot reuse before any AP ACK.

Original DB disable, unbind, bind and event dispatcher instructions execute.
Hash/list snapshots, event collection, indexes, allocation, locks, VLAN hash,
terminal event listeners and transport callback are explicit substitutes.
The callback records the DB bytes when invoked; no ACK is ever delivered.
This proves DB/event ordering, not the full JCS/packet worker/AP driver path.
"""
import hashlib
import itertools
import json
from pathlib import Path

from unicorn.mips_const import UC_MIPS_REG_A3
from audit_four_round_paths import IMAGES
from audit_hdap_paths import SYM, execute, vm
from audit_mobility_firmware import ELF32BE
from audit_wserv_creation import setup_rows

ROOT = Path(__file__).resolve().parents[1]
STATIC_NAMES = ['_uac_wserv_jcs_del', '_uac_wserv_update_aps_md5',
                '_uac_wserv_packet_send_callback', 'apmngr_checksum_update']
NAMES = ['wserv_db_entry_disable', 'wserv_db_rd_unbind',
         'wserv_db_rd_bind', '_wserv_db_do_evt']


def cases(elf):
    rows = []
    for slot, online, callback_failure in itertools.product((1, 4, 16), (False, True), (False, True)):
        m = vm(elf, NAMES)
        table, services, _, slots = setup_rows(m, 16)
        objects = {s[3]: int(s[0], 16) for line in
                   (ROOT / 'firmware/usr/sbin/uac_symbol_obj').read_text().splitlines()
                   if len(s := line.split()) == 4}
        m.word(objects['l_wserv_profile'], 8)
        for sid in (0, 3, 5):
            m.word(services + sid * 0x21c + 12, 1)
            m.u.mem_write(services + sid * 0x21c + 0x12b, b'\0\0\0\1')
            m.word(services + sid * 0x21c + 0x218, 0x160000 + sid * 16)
        for i in range(16):
            sid = 3 if i + 1 == slot else 0
            m.u.mem_write(slots + i * 6, bytes([1, i + 1]) + sid.to_bytes(2, 'big') + b'\0\x14')
        entry, node, callback = 0x170000, 0x171000, 0x180000
        m.word(entry, 0x21)
        m.u.mem_write(entry + 4, bytes([slot]))
        heads, trace = {}, []

        def snapshot(ctx):
            m.u.mem_write(node, bytes(0x220))
            m.word(node + 12, 10)
            m.word(node + 16, 0x21)
            m.u.mem_write(node + 20, bytes([slot]))
            heads[ctx + 4] = node
            m.ret(0)

        m.handlers[0x51ad88] = lambda: (heads.pop(m.arg(0), None), m.ret(0))
        m.handlers[0x408570] = lambda: snapshot(m.arg(2))
        m.handlers[SYM['_wserv_del_wlan_db_info_collect'][0]] = lambda: snapshot(m.arg(1))
        m.handlers[0x4081b0] = lambda: m.ret(heads.get(m.arg(0), 0))
        m.handlers[0x408680] = lambda: m.ret(0)
        m.handlers[0x407fa0] = lambda: m.ret(entry)
        m.handlers[0x407f40] = lambda: m.ret(0)
        m.handlers[0x407df0] = lambda: m.ret(0)
        m.handlers[0x408380] = lambda: m.ret(0)
        m.handlers[SYM['_wserv_db_vlan_ap_hash_op'][0]] = lambda: m.ret(0)
        m.handlers[SYM['rdmngr_db_get_rd_status'][0]] = lambda: m.ret(int(online))
        m.handlers[SYM['wserv_malloc'][0]] = lambda: m.ret(0x172000)
        m.handlers[SYM['_wserv_add_wlan_db_info_collect'][0]] = lambda: m.ret(0)
        m.handlers[SYM['_wserv_do_bind_event'][0]] = lambda: m.ret(0)
        m.handlers[SYM['_wserv_do_status_event'][0]] = lambda: m.ret(0)

        def packet_callback():
            raw = bytes(m.u.mem_read(slots + (slot - 1) * 6, 6)).hex()
            trace.append(['callback', raw])
            m.ret(-1 if callback_failure else 0)

        m.handlers[callback] = packet_callback
        before = bytes(m.u.mem_read(slots, 16 * 6))
        assert execute(m, 'wserv_db_entry_disable', 3, callback) == 0
        assert bytes(m.u.mem_read(slots, 16 * 6)) == before
        m.u.reg_write(UC_MIPS_REG_A3, 0)
        assert execute(m, 'wserv_db_rd_bind', 0x21, 5, 30) == 0xffffffff
        disable_trace = list(trace)
        trace.clear()
        assert execute(m, 'wserv_db_rd_unbind', 0x21, 3, callback) == 0
        raw = bytes(m.u.mem_read(slots + (slot - 1) * 6, 6)).hex()
        assert raw == bytes([0, slot]).hex() + 'ffffffff'
        assert trace == ([['callback', raw]] if online else [])
        unbind_trace = list(trace)
        m.u.reg_write(UC_MIPS_REG_A3, 0)
        assert execute(m, 'wserv_db_rd_bind', 0x21, 5, 30) == 0
        rebound = bytes(m.u.mem_read(slots + (slot - 1) * 6, 6)).hex()
        assert rebound == bytes([1, slot]).hex() + '0005001e'
        rows.append(dict(slot=slot, online=online, callback_failure=callback_failure,
                         disable_callbacks=disable_trace, unbind_callbacks=unbind_trace,
                         unbound=raw, rebound=rebound, delivered_acks=0))
    return rows


def main():
    path, digest = IMAGES['v4']
    elf = ELF32BE(ROOT / path, digest)
    anchors = [dict(name=n, address=hex(SYM[n][0]), size=SYM[n][1],
                    sha256=hashlib.sha256(elf.read(*SYM[n])).hexdigest()) for n in NAMES]
    static_anchors = [dict(name=n, address=hex(SYM[n][0]), size=SYM[n][1],
                           sha256=hashlib.sha256(elf.read(*SYM[n])).hexdigest())
                      for n in STATIC_NAMES]
    print(json.dumps(dict(scope=__doc__, binary_sha256=digest,
                          anchors=anchors, static_followup_anchors=static_anchors,
                          followup_scope='Static source pins only: JCS deletion calls checksum update before entry removal; full deferred sender snapshot selection is not executed here.',
                          rows=cases(elf)), indent=2))


if __name__ == '__main__':
    main()
