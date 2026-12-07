#!/usr/bin/env python3
"""Execute V4 physical-frequency WLAN callback ordering and removal rules.

Original instructions own changed-band gating, radio iteration, role paths,
notify/unbind order and ignored failures. Model/DB/container/allocation and
checksum/network callees are explicit substitutes. The frequency-adjustment wrapper also executes, with common initialization
substituted (independently audited by audit_model_radio.py). Full JCS and AP driver
frequency selection are not executed by this tool.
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


def callbacks(elf):
    rows = []
    for role, radio, changed, alloc_error, sync_error in itertools.product(range(9), (1, 2, 3), (False, True), (False, True), (False, True)):
        m = vm(elf, ['_uac_wserv_rd_change'])
        old, new, bitmap = 0x100000, 0x101000, 0x140000
        m.u.mem_write(old + 8, b'\0'); m.u.mem_write(new + 8, bytes([int(changed)]))
        trace = []
        m.handlers[SYM['rdmngr_db_generate_ap_id'][0]] = lambda: m.ret(3)
        m.handlers[SYM['apmngr_db_get_ap_max'][0]] = lambda: m.ret(64)
        m.handlers[0x4082a0] = lambda: (trace.append(['allocate']), m.ret(0 if alloc_error else bitmap))
        def entry():
            at = m.arg(1)
            m.u.mem_write(at + 0x10, b'\0\3'); m.word(at + 0x14, role)
            m.u.mem_write(at + 0x18, b'\0\2'); m.word(at + 0x40, 333); m.ret(0)
        m.handlers[SYM['apmngr_db_entry_get_by_id'][0]] = entry
        m.handlers[SYM['uac_wservice_get_ap_radio_cnt'][0]] = lambda: m.ret(3)
        m.handlers[SYM['rdmngr_db_generate_rd_id'][0]] = lambda: m.ret(m.arg(0)*16 + m.arg(1))
        m.handlers[SYM['wserv_db_rd_unbind_due_to_freq_change'][0]] = lambda: (trace.append(['remove', m.arg(0), m.arg(1)]), m.ret(0))
        def children():
            assert m.arg(0) == 2 and m.arg(1) == 3 and arg(m, 4) == bitmap
            trace.append(['copy_cap', 2, 3]); m.ret(-1 if sync_error else 0)
        m.handlers[SYM['wserv_db_ap_sync_bind_list'][0]] = children
        m.handlers[SYM['wserv_db_entry_for_each'][0]] = lambda: (trace.append(['auto_bind', m.arg(0)]), m.ret(0))
        def descendants():
            assert int.from_bytes(m.u.mem_read(m.arg(0), 2), 'big') == 3
            trace.append(['descendants', 3]); m.ret(-1 if sync_error else 0)
        m.handlers[SYM['wserv_db_sync_wlan_to_re'][0]] = descendants
        m.handlers[SYM['_uac_wserv_update_aps_md5'][0]] = lambda: (trace.append(['checksum', m.word(m.arg(0)), m.arg(1)]), m.ret(0))
        m.handlers[0x407df0] = lambda: (trace.append(['free']), m.ret(0))
        result = execute(m, '_uac_wserv_rd_change', 0x30 + radio, old, new)
        expected = []
        if changed:
            expected.append(['allocate'])
            if not alloc_error:
                expected += [['remove', 0x30+n, int(n == radio)] for n in range(radio, 4)]
                if role in (4, 5, 6, 8):
                    expected.append(['copy_cap', 2, 3])
                else:
                    expected.append(['auto_bind', SYM['_wserv_db_entry_auto_bind'][0]])
                    if role in (1, 2, 3):
                        expected.append(['descendants', 3])
                expected += [['checksum', 8, 1], ['free']]
        assert trace == expected and result == (0xffffffff if changed and alloc_error else 0), (role, radio, changed, trace, result)
        rows.append(dict(role=role, radio=radio, changed=changed, allocation_error=alloc_error, sync_error=sync_error, trace=trace, result=result))
    return rows


def removals(elf):
    objects = {s[3]: int(s[0], 16) for line in (ROOT/'firmware/usr/sbin/uac_symbol_obj').read_text().splitlines() if len(s := line.split()) == 4}
    rows = []
    for mask, whole, lookup_error, notify_error, slot_error in itertools.product(range(8), (False, True), (False, True), (False, True), (False, True)):
        m = vm(elf, ['wserv_db_rd_unbind_due_to_freq_change'])
        m.word(objects['l_wserv_profile'], 3)
        slots = [-1, 0, 1, 2]
        trace = []
        m.handlers[SYM['rdmngr_profile_get_max_wlan_per_rd'][0]] = lambda: m.ret(4)
        m.handlers[SYM['wserv_db_rd_get_wserv_id'][0]] = lambda: m.ret(slots[m.arg(1)-1])
        def entry():
            m.word(m.arg(1) + 0x11f, (mask >> m.arg(0)) & 1)
            m.ret(-1 if lookup_error and m.arg(0) == 1 else 0)
        m.handlers[SYM['wserv_db_get_entry_by_id'][0]] = entry
        m.handlers[SYM['wserv_db_wlanid_get_by_wservid'][0]] = lambda: m.ret(-1 if slot_error and m.arg(1) == 1 else slots.index(m.arg(1))+1)
        def notify():
            at = m.arg(1)
            trace.append(['notify', m.arg(0), m.word(at), m.u.mem_read(at+4, 1)[0]])
            m.ret(-1 if notify_error else 0)
        m.handlers[SYM['wserv_sqlite_notify'][0]] = notify
        def unbind():
            sid = m.arg(1); trace.append(['unbind', sid]); slots[slots.index(sid)] = -1; m.ret(0)
        m.handlers[SYM['wserv_db_rd_unbind'][0]] = unbind
        assert execute(m, 'wserv_db_rd_unbind_due_to_freq_change', 0x31, int(whole), SYM['_uac_wserv_del_cb'][0]) == 0
        expected = []
        for sid in range(3):
            remove = whole or bool(mask & (1 << sid)) and not (lookup_error and sid == 1)
            if remove and not (slot_error and sid == 1):
                expected += [['notify', 3, 0x31, sid+2], ['unbind', sid]]
        assert trace == expected, (mask, whole, lookup_error, notify_error, slot_error, trace)
        rows.append(dict(auto_mask=mask, whole=whole, lookup_error=lookup_error, notify_error=notify_error, slot_error=slot_error, trace=trace, remaining=slots))
    return rows


def adjustments(elf):
    rows = []
    for band, enabled, ap_error, profile_error, nil in itertools.product((0, 1), (0, 1), (False, True), (False, True), (False, True)):
        m = vm(elf, ['_uac_rdmngr_para_adjust_by_freq'])
        at, model = 0x100000, 0x12345678
        before = bytearray([0x6a]*0x54)
        before[4:8] = (0x31).to_bytes(4, 'big')
        before[8], before[0x48] = band, enabled
        m.u.mem_write(at, bytes(before))
        calls = []
        m.handlers[SYM['rdmngr_db_generate_ap_id'][0]] = lambda: m.ret(3)
        m.handlers[SYM['apmngr_db_entry_get_by_id'][0]] = lambda: m.ret(-1 if ap_error else 0)
        m.handlers[SYM['apdb_get_radio_by_id'][0]] = lambda: m.ret(-1 if profile_error else 0)
        def reset():
            calls.append([arg(m, i) for i in range(4)])
            m.ret(0)
        m.handlers[SYM['rdmngr_db_init_comPara'][0]] = reset
        execute(m, '_uac_rdmngr_para_adjust_by_freq', 0 if nil else at, model)
        expected = before[:]
        active = not (nil or ap_error or profile_error)
        if active:
            expected[0x3a] = expected[0x40] = 255
            expected[0x3c:0x3e] = b'\xff\xff'
        assert bytes(m.u.mem_read(at, 0x54)) == bytes(expected)
        assert calls == ([[model, at+4, band, enabled]] if active else []), (band, enabled, ap_error, profile_error, nil, calls)
        rows.append(dict(band=band, enabled=enabled, ap_error=ap_error, profile_error=profile_error, nil=nil, calls=calls, after=bytes(expected).hex()))
    return rows


def main():
    path, digest = IMAGES['v4']; elf = ELF32BE(ROOT/path, digest)
    names = ['_uac_wserv_rd_change', 'wserv_db_rd_unbind_due_to_freq_change', '_uac_rdmngr_jcs_modify', '_uac_rdmngr_jcs_multi_modify', '_uac_rdmngr_para_adjust_by_freq', '_wserv_db_entry_auto_bind', 'uac_wservice_init', 'rdmngr_packet_create']
    anchors = [dict(name=n, address=hex(SYM[n][0]), size=SYM[n][1], sha256=hashlib.sha256(elf.read(*SYM[n])).hexdigest()) for n in names]
    print(json.dumps(dict(scope=__doc__, binary_sha256=digest, anchors=anchors, callbacks=callbacks(elf), removals=removals(elf), adjustments=adjustments(elf)), indent=2))


if __name__ == '__main__':
    main()
