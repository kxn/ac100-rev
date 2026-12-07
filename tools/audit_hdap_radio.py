#!/usr/bin/env python3
"""Execute V4 HDAP RF inheritance and its narrow peer transformation.

Only named original MIPS routines run. Radio indexing, model classification,
hardware capacity and container lookups are explicit substitutes; memcpy and
locks are modeled. No SQLite, firmware service, socket or AP driver runs.
"""
import hashlib
import json
from pathlib import Path
from audit_hdap_paths import SYM, execute, vm
from audit_four_round_paths import IMAGES
from audit_mobility_firmware import ELF32BE
from unicorn.mips_const import UC_MIPS_REG_A3

ROOT = Path(__file__).resolve().parents[1]
FIELDS = {5: 1, 6: 1, 10: 1, 12: 2, 14: 2, 18: 2, 20: 1, 69: 1,
          35: 1, 36: 1, 22: 2, 39: 1, 40: 1, 41: 1, 42: 1}


def peer_transform(elf):
    rows = []
    for channel in [0xffff, *range(1, 14), 36, 149, 161, 165]:
        for flag in (0xffff, 0):
            m = vm(elf, ['rdmngr_db_do_relativity'])
            source, peer = 0x100000, 0x101000
            original = bytes((i * 3 + 1) % 256 for i in range(72))
            incoming = bytearray((i * 5 + 2) % 256 for i in range(72))
            incoming[8:10] = channel.to_bytes(2, 'big')
            m.u.mem_write(source, bytes(incoming))
            m.u.mem_write(peer, original)
            changed = execute(m, 'rdmngr_db_do_relativity', source, peer, flag)
            expected = bytearray(original)
            for at, length in FIELDS.items():
                expected[at:at+length] = incoming[at:at+length]
            mapped = 0xffff if channel == 0xffff or 2 <= channel <= 13 and channel != 11 else 11 if channel == 1 else 1 if channel == 11 else 161 if channel == 149 else 149
            if channel <= 13 or channel == 0xffff or flag == 0xffff:
                expected[8:10] = mapped.to_bytes(2, 'big')
            assert bytes(m.u.mem_read(peer, 72)) == expected, (channel, flag)
            assert changed == 1
            rows.append(dict(channel=channel, inherit_flag=flag, peer_channel=int.from_bytes(expected[8:10], 'big'),
                             copied_fields={str(at): length for at, length in FIELDS.items()},
                             preserves_every_other_byte=True, result=changed))
    # Channel assignment alone reports a change even when it writes the
    # same value; all other fields use value comparisons.
    for channel, flag, want in [(149, 0, 0), (1, 0, 1), (149, 0xffff, 1)]:
        m = vm(elf, ['rdmngr_db_do_relativity'])
        data = bytearray(72)
        data[8:10] = channel.to_bytes(2, 'big')
        m.u.mem_write(0x100000, bytes(data))
        m.u.mem_write(0x101000, bytes(data))
        result = execute(m, 'rdmngr_db_do_relativity', 0x100000, 0x101000, flag)
        assert result == want
        rows.append(dict(channel=channel, inherit_flag=flag, initially_equal=True, result=result))
    return rows


def inheritance(elf):
    objects = {s[3]: int(s[0], 16) for line in (ROOT / 'firmware/usr/sbin/uac_symbol_obj').read_text().splitlines() if len(s := line.split()) == 4}
    rows = []
    for scenario in ('single', 'low_then_high', 'ordinary', 'no_peer_radio', 'unused_peer_radio', 'missing_parent', 'missing_child'):
        m = vm(elf, ['rdmngr_db_rd_inherit', 'rdmngr_db_do_relativity'])
        table, parent, low, high, ap = 0x100000, 0x110000, 0x111000, 0x112000, 0x113000
        m.word(0x7cc65c, 4)
        m.word(0x7cc650, table)
        for key, value in [('apmngr_ap_num_max', 16), ('apmngr_template_num_max', 4), ('apmngr_sensor_num_max', 2)]:
            m.word(objects[key], value)
        m.handlers[SYM['rdmngr_db_generate_rd_idx_by_rd_id'][0]] = lambda: m.ret({0x11: 1, 0x31: 3, 0x41: 4}.get(m.arg(0), 0xffffffff))
        m.handlers[SYM['rdmngr_db_generate_rd_idx'][0]] = lambda: m.ret(m.arg(0))
        for name, value in [('apmngr_db_get_ap_max',16), ('apmngr_db_get_template_max',4), ('apmngr_db_get_sensor_max',2)]:
            m.handlers[SYM[name][0]] = lambda value=value: m.ret(value)
        m.handlers[SYM['apdb_is_hdap_by_id'][0]] = lambda: m.ret(int(scenario != 'ordinary'))
        for idx, at in [(1, low), (3, high), (4, parent)]:
            m.word(table + idx * 8 + 4, at)
            m.word(at, idx << 4 | 1)
            data = bytes([idx + 1]) * 72
            m.u.mem_write(at + 4, data)
        # Parent auto/DCS/etc differ from peer; exact byte slices prove that
        # only its 72-byte config is copied, not the runtime state tail.
        m.u.mem_write(parent + 4 + 8, (1).to_bytes(2, 'big'))
        m.u.mem_write(low + 76, bytes([0xA1]) * 8)
        m.u.mem_write(high + 76, bytes([0xA3]) * 8)
        if scenario == 'missing_parent': m.word(table + 4 * 8 + 4, 0)
        if scenario == 'missing_child': m.word(table + 1 * 8 + 4, 0)
        if scenario == 'no_peer_radio': m.word(table + 3 * 8 + 4, 0)
        if scenario == 'unused_peer_radio': m.word(high, 0xffffffff)
        m.u.mem_write(ap + 0x298, (3).to_bytes(2, 'big'))
        result = execute(m, 'rdmngr_db_rd_inherit', 0x41, 0x11, ap)
        if scenario in ('missing_parent', 'missing_child'):
            assert result == 0xffffffff
        else:
            assert result == 0 and m.word(low + 4) == 0x11
            assert int.from_bytes(m.u.mem_read(low + 12, 2), 'big') == 1
            high_channel = int.from_bytes(m.u.mem_read(high + 12, 2), 'big')
            assert high_channel == (11 if scenario in ('single', 'low_then_high') else 0x0404)
        if scenario == 'low_then_high':
            m.u.mem_write(ap + 0x298, (1).to_bytes(2, 'big'))
            assert execute(m, 'rdmngr_db_rd_inherit', 0x41, 0x31, ap) == 0
            assert int.from_bytes(m.u.mem_read(low + 12, 2), 'big') == 11
            assert int.from_bytes(m.u.mem_read(high + 12, 2), 'big') == 1
        assert bytes(m.u.mem_read(low + 76, 8)) == bytes([0xA1]) * 8
        assert bytes(m.u.mem_read(high + 76, 8)) == bytes([0xA3]) * 8
        rows.append(dict(scenario=scenario, result=result, low_channel=int.from_bytes(m.u.mem_read(low+12,2),'big'),
                         high_channel=int.from_bytes(m.u.mem_read(high+12,2),'big'), runtime_tail_preserved=True))
    return rows


def channel_setter(elf):
    rows = []
    for hdap in (False, True):
        for channel in (0xffff, *range(1, 14), 36, 149, 161):
            for apply in (False, True):
                m = vm(elf, ['uac_rdmngr_chnl_pwr_modify_by_rdid'])
                original = bytearray(84)
                original[:8] = (0x11).to_bytes(4, 'big') * 2
                original[8], original[9] = (1, 7) if 14 < channel < 0xffff else (0, 6)
                previous = 149 if original[8] else 1
                original[12:14] = previous.to_bytes(2, 'big')
                original[0x27] = 1
                writes, events = [], []
                def rd_get():
                    m.u.mem_write(m.arg(1), bytes(original))
                    m.ret(0)
                def ap_get():
                    m.u.mem_write(m.arg(1), bytes(728))
                    m.word(m.arg(1) + 0x40, 123)
                    m.ret(0)
                m.handlers[SYM['rdmngr_db_rd_entry_get'][0]] = rd_get
                m.handlers[SYM['rdmngr_db_generate_ap_id'][0]] = lambda: m.ret(1)
                m.handlers[SYM['apmngr_db_entry_get_by_id'][0]] = ap_get
                m.handlers[SYM['rdmngr_db_datasync_rd_chnl_bw_pwr'][0]] = lambda: m.ret(0)
                m.handlers[SYM['_uac_rdmngr_check_rd_chnl'][0]] = lambda: m.ret(1)  # requested channels accepted
                m.handlers[SYM['apdb_is_hdap_by_id'][0]] = lambda: m.ret(int(hdap))
                m.handlers[SYM['rdmngr_db_rd_entry_set'][0]] = lambda: (writes.append(bytes(m.u.mem_read(m.arg(0), 84))), m.ret(0))
                m.handlers[SYM['rdmngr_db_rd_update'][0]] = lambda: m.ret(0)  # asynchronous DB notification
                m.handlers[SYM['rdmngr_callback_proc'][0]] = lambda: (events.append(m.arg(0)), m.ret(0))
                m.handlers[0x6270b4] = lambda: m.ret(0)  # same-AP linked strategy outside this channel gate
                def memcmp():
                    a, b = bytes(m.u.mem_read(m.arg(0), m.arg(2))), bytes(m.u.mem_read(m.arg(1), m.arg(2)))
                    m.ret((a > b) - (a < b))
                m.handlers[0x407930] = memcmp
                def unexpected(target): raise AssertionError(('unexpected helper in bounded channel setter', hex(target)))
                for target in m.calls:
                    if target not in m.handlers and not any(a <= target < a+n for a,n in m.ranges):
                        m.handlers[target] = lambda target=target: unexpected(target)
                # No bandwidth or power update: their unrelated helpers must
                # remain unreachable, rather than silently returning success.
                m.u.reg_write(UC_MIPS_REG_A3, 0)
                for at in (0x1f0010, 0x1f0014, 0x1f0018): m.word(at, 0)
                result = execute(m, 'uac_rdmngr_chnl_pwr_modify_by_rdid', 0x11, channel, int(apply))
                expected = 0xffff if hdap and apply and 2 <= channel <= 13 and channel != 11 else channel if apply else previous
                assert result == 0 and len(writes) == 1
                stored = int.from_bytes(writes[0][12:14], 'big')
                assert stored == expected, (hdap, channel, apply, stored)
                rows.append(dict(hdap=hdap, channel=channel, channel_apply=apply, stored_channel=stored,
                                 callbacks=events, result=result))
    return rows


def inheritance_listener(elf):
    rows = []
    for copy in (False, True):
        name = 'rdmngr_api_for_apmngr_copy' if copy else 'rdmngr_api_for_apmngr_inherit'
        for case in ('enabled', 'first_disabled', 'all_disabled', 'model_mismatch', 'missing_target', 'inherit_failure'):
            m = vm(elf, [name])
            target, parent = 0x100000, 0x101000
            for at, identity, model in [(target, 1, 123), (parent, 4, 124 if case == 'model_mismatch' else 123)]:
                m.u.mem_write(at + 0x10, identity.to_bytes(2,'big'))
                m.word(at + 0x40, model)
            calls, updates = [], []
            m.handlers[SYM['rdmngr_db_get_ap_radio_cnt'][0]] = lambda: m.ret(2)
            m.handlers[SYM['rdmngr_db_generate_rd_id'][0]] = lambda: m.ret(m.arg(0)<<4 | m.arg(1))
            def status():
                m.ret(0 if case == 'all_disabled' or case == 'first_disabled' and m.arg(0)&15 == 1 else 1)
            m.handlers[SYM['rdmngr_db_get_rd_status'][0]] = status
            m.handlers[SYM['rdmngr_db_rd_inherit'][0]] = lambda: (calls.append([m.arg(0),m.arg(1)]),m.ret(-1 if case == 'inherit_failure' else 0))
            m.handlers[SYM['rdmngr_db_rd_update'][0]] = lambda: (updates.append([m.arg(0),m.arg(1)]),m.ret(0))
            result = execute(m, name, 0 if case == 'missing_target' else target, parent)
            expected = [] if case in ('all_disabled','model_mismatch','missing_target') else [[0x42,0x12]] if case == 'first_disabled' else [[0x41,0x11]] if case == 'inherit_failure' else [[0x41,0x11],[0x42,0x12]]
            assert calls == expected
            assert updates == ([[to,2] for _,to in expected] if copy and case != 'inherit_failure' else [])
            assert result == (0xffffffff if case in ('model_mismatch','missing_target','inherit_failure') else 0)
            rows.append(dict(callback=name,scenario=case,result=result,inherit_calls=calls,db_updates=updates))
    return rows


def template_role_gate(elf):
    rows = []
    for role in range(9):
        m = vm(elf, ['apmngr_hdap_add', 'apmngr_hdap_get_direct'])
        entry, firmware, peer = 0x100000, 0x101000, 0x102000
        m.u.mem_write(entry + 0x48, bytes.fromhex('020000000001'))
        m.u.mem_write(peer, bytes.fromhex('020000000003'))
        m.word(entry + 0x14, role)
        m.word(entry + 0x40, 123)
        m.word(entry + 0x3c, 1)
        m.u.mem_write(entry + 0xe8, b'\x55')
        m.u.mem_write(0x670000, elf.read(0x670000, 0x80000))
        def text(at): return bytes(m.u.mem_read(at, 256)).split(b'\0',1)[0]
        m.handlers[0x407b90] = lambda: m.ret(len(text(m.arg(0))))
        m.handlers[0x407920] = lambda: (m.u.mem_write(m.arg(0),(text(m.arg(1))+bytes(m.arg(2)))[:m.arg(2)]),m.ret(m.arg(0)))
        from audit_mesh_paths import arg
        def format_name():
            assert text(m.arg(2)) == b'%s-%.4d'
            value = text(arg(m,3)) + b'-' + f'{arg(m,4):04d}'.encode()
            m.u.mem_write(m.arg(0),value[:m.arg(1)-1]+b'\0')
            m.ret(len(value))
        m.handlers[0x4077b0] = format_name
        m.handlers[SYM['apmngr_db_entry_get_by_mac'][0]] = lambda: m.ret(-1)
        lookups, events, inherited = [], [], []
        def template():
            lookups.append(m.arg(0))
            m.u.mem_write(m.arg(1)+0x4e,b'Template\0')
            m.u.mem_write(m.arg(1)+0xe8,b'\x33')
            m.word(m.arg(1)+0x40,123)
            m.ret(0)
        m.handlers[SYM['apmngr_db_template_get'][0]] = template
        m.handlers[SYM['apdb_hwver_exist_by_id'][0]] = lambda: m.ret(1)
        m.handlers[SYM['apdb_get_ap_by_id'][0]] = lambda: (m.u.mem_write(m.arg(2)+0xda,b'NativeHDAP\0'),m.ret(0))
        allocated = []
        def allocate():
            value = 7 if allocated else 5
            allocated.append(value)
            m.ret(value)
        m.handlers[SYM['apmngr_db_id_alloc'][0]] = allocate
        m.handlers[SYM['apmngr_db_id_free'][0]] = lambda: m.ret(0)
        # The real pair helper leaves the mutable coordinator snapshot's
        # peer ID pointing at the low entry, even while it visits both IDs.
        m.handlers[SYM['apmngr_db_hdap_add'][0]] = lambda: (m.u.mem_write(m.arg(0)+0x298,b'\0\5'),m.ret(0))
        for name in ('apmngr_db_sync_ap_entry','apmngr_db_datasync_ap_entry'):
            m.handlers[SYM[name][0]] = lambda: m.ret(0)
        def event():
            kind = m.arg(0)
            events.append(kind)
            if kind == 4:
                child = m.word(m.arg(1))
                inherited.append(dict(child_id=int.from_bytes(m.u.mem_read(child+0x10,2),'big'),
                                      peer_id=int.from_bytes(m.u.mem_read(child+0x298,2),'big')))
            m.ret(0)
        m.handlers[SYM['apmngr_evt_notify'][0]] = event
        m.u.reg_write(UC_MIPS_REG_A3,1)
        m.word(0x1f0010,1)
        result = execute(m,'apmngr_hdap_add',entry,firmware,peer)
        assert result == 5
        assert lookups == ([123] if role <= 3 else [])
        assert events == ([0,4,2,0,4,2] if role <= 3 else [0,2,0,2])
        assert bytes(m.u.mem_read(entry+0xe8,1)) == (b'\x33' if role <= 3 else b'\x55')
        assert inherited == ([dict(child_id=5,peer_id=5),dict(child_id=7,peer_id=5)] if role <= 3 else [])
        rows.append(dict(role=role,template_lookups=lookups,events=events,inherit_snapshots=inherited,result=result))
    return rows


def copy_gate(elf):
    rows = []
    cases = [(role,kind,'Target_01','Source_01',True) for role in range(9) for kind in (1,2)]
    cases += [(0,2,'Target_02','Source_01',True),(0,2,'X','Source_01',True),(0,2,'Target_01','X',True),
              (0,1,'Target_01','Source_01',False),(0,2,'Target_01','Source_01',False)]
    cases = [(*case, True) for case in cases]
    cases += [(0,kind,'Target_01','Source_01',True,False) for kind in (1,2)]
    for role,kind,own_name,source_name,match,edit_ok in cases:
        m = vm(elf,['apmngr_ap_copy'])
        old, parent = 0x100000,0x101000
        m.u.mem_write(old+0x10,b'\0\1')
        m.word(old+0x14,role)
        m.word(old+0xc,kind)
        m.word(old+0x40,123)
        m.word(parent+0x40,123 if match else 124)
        m.u.mem_write(old+0x4e,own_name.encode()+b'\0')
        m.u.mem_write(parent+0x4e,source_name.encode()+b'\0')
        m.handlers[SYM['apmngr_db_entry_get_by_id'][0]] = lambda: (m.u.mem_write(m.arg(1),bytes(m.u.mem_read(old,728))),m.ret(0))
        def text(at): return bytes(m.u.mem_read(at,256)).split(b'\0',1)[0]
        m.handlers[0x407b90] = lambda: m.ret(len(text(m.arg(0))))
        edits, events, reboots, trace = [],[],[],[]
        m.handlers[SYM['apmngr_ap_cfg_edit'][0]] = lambda: (trace.append('edit'),edits.append(text(m.arg(1)+14).decode()),m.ret(0 if edit_ok else 0xffffffff))
        m.handlers[SYM['apmngr_evt_notify'][0]] = lambda: (trace.append('event8'),events.append(m.arg(0)),m.ret(0))
        m.handlers[SYM['apmngr_ap_reboot'][0]] = lambda: (trace.append('reboot'),reboots.append([int.from_bytes(m.u.mem_read(m.arg(0),2),'big'),m.arg(1),m.arg(2)]),m.ret(0))
        result = execute(m,'apmngr_ap_copy',1,parent,0)
        accepted = role <= 3 and match and (kind != 2 or len(own_name)>3 and len(source_name)>3 and own_name[-1]==source_name[-1])
        copied = accepted and edit_ok
        assert result == (0 if copied else 0xffffffff)
        assert events == ([8] if copied else []) and reboots == ([[1,1,1]] if copied else [])
        assert trace == (['edit','event8','reboot'] if copied else ['edit'] if accepted else [])
        assert edits == ([source_name[:-3] if kind == 2 else source_name] if accepted else [])
        rows.append(dict(role=role,kind=kind,own_name=own_name,source_name=source_name,model_matches=match,
                         accepted=accepted,edit_ok=edit_ok,requested_name=edits,events=events,reboots=reboots,trace=trace,result=result))
    return rows


def main():
    path, digest = IMAGES['v4']
    elf = ELF32BE(ROOT / path, digest)
    names = ['rdmngr_db_do_relativity','rdmngr_db_rd_inherit','rdmngr_api_for_apmngr_inherit',
             'rdmngr_api_for_apmngr_copy','rdmngr_db_init_comPara','_uac_rdmngr_jcs_modify',
             'uac_rdmngr_chnl_pwr_modify_by_rdid','_uac_rdmngr_rd_chnl_bw_set','rdmngr_init',
             'apmngr_hdap_add','apmngr_ap_add','apmngr_ap_copy','rdmngr_db_get_rd_status',
             'apmngr_ap_reboot','apmngr_pkt_reset_pkt_send']
    anchors = [dict(name=n,address=hex(SYM[n][0]),size=SYM[n][1],sha256=hashlib.sha256(elf.read(*SYM[n])).hexdigest()) for n in names]
    print(json.dumps(dict(scope=__doc__, binary_sha256=digest, anchors=anchors, peer_transform=peer_transform(elf), inheritance=inheritance(elf), channel_setter=channel_setter(elf), inheritance_listener=inheritance_listener(elf), template_role_gate=template_role_gate(elf), copy_gate=copy_gate(elf)), indent=2))


if __name__ == '__main__': main()
