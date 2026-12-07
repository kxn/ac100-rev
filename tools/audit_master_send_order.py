#!/usr/bin/env python3
"""Execute original master registration/list dispatch and stats/roam callbacks.

The signed-byte registration, list insertion/traversal, master dispatcher,
statistics callback and roaming callback/parameter wrapper execute original MIPS.
Other master callback bodies, DB/config/capability lookups, allocation and send
entries are synthetic. Traces identify callback and send-entry order, not real
packets or ACK timing. No main, firmware service or network socket is run.
Descriptor values reproduce constants read from pinned initializer structs;
the initializer functions themselves are fingerprinted, not executed here.
Two extra vectors execute the complete capability51 checksum listener with
explicit master-switch/checksum-scheduler stubs to check its conditional tail.
"""
import hashlib
import json
from pathlib import Path

from unicorn import UC_HOOK_CODE
from unicorn.mips_const import UC_MIPS_REG_SP
from audit_callback_dispatch import ROUTINES as LIST_ROUTINES
from audit_four_round_paths import IMAGES, Machine
from audit_mobility_firmware import ELF32BE

ROOT = Path(__file__).resolve().parents[1]
ROUTINES = LIST_ROUTINES + [(0x663b60, 176), (0x6632bc, 404),
                          (0x6744dc, 380), (0x489930, 436), (0x4897a4, 396)]


def symbols():
    result = {}
    for line in (ROOT / 'firmware/usr/sbin/uac_symbol_fun').read_text().splitlines():
        f = line.split()
        if len(f) == 4:
            result[f[3]] = (int(f[0], 16), int(f[1], 16))
    return result


def execute(elf, sym, changed, mode, failure):
    m = Machine(elf, ROUTINES)
    m.run(0x51ad90, 0x7ccab0)
    m.word(0x7cc814, 0x140000)
    trace, allocated = [], []
    def alloc():
        pointer = 0x110000 + len(allocated) * 64
        allocated.append(pointer)
        m.ret(pointer)
    m.handlers[0x408450] = alloc
    m.handlers[0x407230] = lambda: m.u.mem_write(m.arg(0), bytes(m.u.mem_read(m.arg(1), m.arg(2))))
    m.handlers[0x4073c0] = lambda: m.u.mem_write(m.arg(0), bytes(m.arg(2)))
    def entry():
        out = m.arg(1)
        m.word(out + 12, 1)  # a real AP, not a template
        m.u.mem_write(out + 16, bytes.fromhex('0001'))
        m.ret(0)
    m.handlers[sym['apmngr_db_entry_get_by_id'][0]] = entry
    def capacity():
        m.word(m.arg(1) + 8, 1)
        m.ret(0)
    m.handlers[sym['apmngr_db_get_addr_by_capacity'][0]] = capacity
    def configuration():
        m.u.mem_write(m.arg(0), bytes([mode]))
        m.ret(0)
    m.handlers[sym['wsta_roam_db_cfg_get'][0]] = configuration
    def marker(name, result=0):
        def record():
            trace.append(name)
            m.ret(result)
        return record
    m.handlers[sym['apmngr_pkt_ac_ipaddr_pkt_send'][0]] = marker('addresses', -1 if failure == 'addresses' else 0)
    m.handlers[sym['_stats_ctl_packet_send'][0]] = marker('send55', -1 if failure == 'statistics' else 0)
    m.handlers[sym['rdmngr_working_channel_send_by_ap_id'][0]] = marker('send66')
    m.handlers[sym['_wsta_intelligent_roam_set_rd_info'][0]] = marker('mode_radio')
    m.handlers[sym['_wstat_roam_update_wireless_network_mode_to_ap'][0]] = marker('send9d')
    m.handlers[sym['_wsta_intelligent_roam_ctl_packet_send'][0]] = marker('send57')
    # Descriptor byte values come from the pinned original initializer
    # structs. Registration order follows main: statistics before roaming.
    descriptors = [('management',121), ('radio',90), ('wlan',80),
                   ('statistics',10), ('passthrough',130), ('dhcp',10), ('arp',90), ('roaming',10),
                   ('balance',100), ('mesh',125)]
    for index, (name, priority) in enumerate(descriptors):
        callback = 0x6744dc if name == 'statistics' else 0x489930 if name == 'roaming' else 0x180000 + index * 16
        if callback < 0x400000:
            m.calls.add(callback)
            m.u.mem_write(callback, bytes.fromhex('03e0000800000000'))
            m.handlers[callback] = marker('callback_' + name, -1 if failure == name else 0)
        descriptor = 0x120000 + index * 32
        m.u.mem_write(descriptor + 4, bytes([priority]))
        m.word(descriptor + 8, callback)
        assert m.run(0x663b60, descriptor) == 0
    def original_callback(u, pc, size, data):
        if pc == 0x6744dc:
            trace.append('callback_statistics')
        elif pc == 0x489930:
            trace.append('callback_roaming')
    m.u.hook_add(UC_HOOK_CODE, original_callback)
    result = m.run(0x6632bc, 1, 1, changed)
    if failure == 'addresses':
        assert trace == ['addresses'] and result == 0xffffffff
    else:
        expected = ['addresses', 'callback_mesh', 'callback_management', 'callback_balance',
                    'callback_radio', 'callback_arp', 'callback_wlan', 'callback_statistics', 'send55', 'callback_dhcp',
                    'callback_roaming', 'send66']
        if mode == 1:
            expected += ['mode_radio', 'send9d']
        expected += ['send57', 'callback_passthrough']
        assert trace == expected, (changed, mode, failure, trace)
        assert result == (0xffffffff if failure in ('management', 'statistics') else 0)
    return dict(checksum_changed=bool(changed), mode=mode, failure=failure, trace=trace)


def checksum_report(elf, matching):
    # Execute the complete original capability51 listener. Its master-switch
    # and checksum-scheduler callees are explicit trace stubs in these vectors;
    # the registration/switch/callback chain is executed separately above.
    m = Machine(elf, [(0x664354,1336)])
    request,basic,response,checksum,changed = 0x100000,0x101000,0x102000,0x103000,0x150000
    m.word(0x7cc818,changed)
    m.u.mem_write(checksum,b'A'*16 if matching else b'B'*16)
    m.handlers[0x4073c0] = lambda: m.u.mem_write(m.arg(0),bytes(m.arg(2)))
    m.handlers[0x583114] = lambda: m.ret(checksum if m.arg(1)==0x41 else 0)
    def entry():
        out=m.arg(1)
        m.u.mem_write(out+16,bytes.fromhex('0001'))
        m.word(out+0x254,1<<19) # capability51, without capability4
        m.u.mem_write(out+0x29a,b'A'*16)
        m.ret(0)
    m.handlers[0x53a248]=entry
    m.handlers[0x407930]=lambda: m.ret(0 if bytes(m.u.mem_read(m.arg(0),m.arg(2)))==bytes(m.u.mem_read(m.arg(1),m.arg(2))) else 1)
    trace=[]
    def master():
        trace.append(('master',m.arg(2)))
        m.ret(0)
    m.handlers[0x663c10]=master
    def schedule():
        trace.append(('schedule_checksum',m.arg(0)))
        m.ret(0)
    m.handlers[0x663190]=schedule
    def response_element():
        sp=m.u.reg_read(UC_MIPS_REG_SP)
        assert m.word(sp+16)==0x85
        trace.append(('reply85',m.u.mem_read(m.word(sp+20),1)[0]))
        m.ret(0)
    m.handlers[0x5886f8]=response_element
    assert m.run(0x664354,request,basic,response)==0
    expected=[('master',0 if matching else 1)]
    if not matching: expected.append(('schedule_checksum',1))
    expected.append(('reply85',0 if matching else 1))
    assert trace==expected,(matching,trace)
    assert m.u.mem_read(changed+1,1)[0]==1 # original tail marks changed again
    return dict(matching=matching,trace=trace)


def main():
    path, sha = IMAGES['v4']
    elf = ELF32BE(ROOT/path, sha)
    sym = symbols()
    vectors = [execute(elf, sym, changed, mode, failure)
               for changed in (0,1) for mode in (1,2)
               for failure in ('none','management','statistics','addresses')]
    checksum_vectors=[checksum_report(elf,matching) for matching in (False,True)]
    initializer_names = ['apmngr_multilink_callback_init','rdmngr_init','uac_wservice_init',
                         'stats_pkt_init','wsta_roam_pkt_init','ac_passthrough_init',
                         'balance_init','uac_mesh_init','arp_defend_init','uac_dhcpdef_init']
    sources = ROUTINES + [(0x664354,1336)] + [sym[n] for n in initializer_names]
    print(json.dumps(dict(scope=__doc__, firmware_sha256=sha, vectors=vectors,
                         vector_count=len(vectors),
                         checksum_report_vectors=checksum_vectors,total_vector_count=len(vectors)+len(checksum_vectors),
                         sources=[dict(address=hex(a), size=n, sha256=hashlib.sha256(elf.read(a,n)).hexdigest()) for a,n in sources]),indent=2))


if __name__ == '__main__':
    main()
