#!/usr/bin/env python3
"""Execute a V4 Join listener with synthetic model/entry/message services.

Original Join instructions decide model/role gates and event/update ordering.
The packet helpers, model library, AP DB, event listeners, session handling
and reply builders are explicit substitutes. No whole controller/driver runs.
"""
import hashlib
import json
from pathlib import Path

from audit_four_round_paths import IMAGES
from audit_hdap_paths import SYM, execute, vm
from audit_mobility_firmware import ELF32BE

ROOT = Path(__file__).resolve().parents[1]


def join(elf, old_role, new_role, changed, lookup_failure=False, alias_match=True):
    name = '_apmngr_pkt_join_req_listen'
    m = vm(elf, [name])
    for at in m.calls - m.handlers.keys():
        def unexpected(at=at):
            raise AssertionError(f'Unreviewed Join callee {at:#x}')
        m.handlers[at] = unexpected
    packet, transport, reply = 0x100000, 0x101000, 0x102000
    model_ele, hw_ele, model_val, hw_val = 0x110000, 0x111000, 0x112000, 0x113000
    mesh, control = 0x114000, 0x115000
    old_model, new_model = 222, 333 if changed else 222
    old_cap = 2
    child_mac, parent_mac = bytes.fromhex('020000000003'), bytes.fromhex('020000000002')
    m.u.mem_write(transport, child_mac)
    m.u.mem_write(control, b'\x01' + parent_mac)
    m.u.mem_write(model_ele + 0xe, b'\0\4')
    m.word(model_ele + 0x10, model_val)
    m.word(model_val, new_model)
    m.u.mem_write(hw_ele + 0x12, b'\0\4')
    m.word(hw_ele + 0x14, hw_val)
    m.word(hw_val, 0x10000)
    trace = []
    state = dict(role=old_role, model=old_model)

    def ret(value=0):
        return lambda: m.ret(value)

    def hook(name, fn):
        m.handlers[SYM[name][0]] = fn

    hook('cw_msg_ele_val_get', ret())
    hook('cw_sub_msg_ele_get', lambda: m.ret(model_ele if m.arg(1) == 0x26 and m.arg(2) == 0 else hw_ele if m.arg(1) == 0x27 and m.arg(2) == 0 else 0))
    hook('apmngr_db_sync_device_ready', ret(1))
    hook('cw_msg_ele_priv_val_get_from_pkt', lambda: m.ret(mesh if m.arg(1) == 0x76 and new_role in (4, 6, 8) else 0))
    hook('cw_priv_mesh_private_control_get', lambda: m.ret(control))
    hook('mesh_db_mesh_enable_get', lambda: (m.word(m.arg(0), 1), m.ret(0)))

    def model():
        out = m.arg(2)
        m.u.mem_write(out, bytes(0x168))
        is_new = m.arg(0) == new_model
        m.word(out + 0x74, int(is_new))
        m.word(out + 0x7c, 1)
        m.word(out + 0x80, 1 if new_role == 6 else 0)
        m.u.mem_write(out + 0xda, b'Alias\0' if is_new or alias_match else b'Other\0')
        m.ret(-1 if lookup_failure else 0)
    hook('apdb_get_ap_by_id', model)

    def write_entry(out, parent=False):
        m.u.mem_write(out, bytes(0x2d8))
        m.u.mem_write(out + 0x10, (2 if parent else 3).to_bytes(2, 'big'))
        m.word(out + 0x14, 1 if parent else state['role'])
        m.u.mem_write(out + 0x18, (65535 if parent else old_cap).to_bytes(2, 'big'))
        m.word(out + 0x40, 111 if parent else state['model'])
        m.word(out + 0x44, 0x10000)

    def by_mac():
        write_entry(m.arg(1), bytes(m.u.mem_read(m.arg(0), 6)) == parent_mac)
        m.ret(0)
    hook('apmngr_db_entry_get_by_mac', by_mac)
    hook('apmngr_db_entry_get_by_id', lambda: (write_entry(m.arg(1)), m.ret(0)))
    hook('apmngr_check_evt_notify', ret(1))

    def update_model():
        trace.append(['model', m.arg(0), m.arg(2)])
        state['model'] = m.arg(2)
        m.ret(0)
    hook('apmngr_db_ap_hwver_and_model_update', update_model)
    for name, tag in [('apmngr_db_sync_ap_hwver_and_model', 'model_sync'), ('apmngr_db_datasync_ap_hwver_and_model', 'model_datasync')]:
        hook(name, lambda tag=tag: (trace.append([tag, m.arg(0), m.arg(2)]), m.ret(0)))

    def event():
        at = m.arg(1)
        trace.append(['event', m.arg(0), m.word(at + 0x14), int.from_bytes(m.u.mem_read(at + 0x18, 2), 'big'), m.word(at + 0x40)])
        m.ret(0)
    hook('apmngr_evt_notify', event)

    def role():
        trace.append(['role', m.arg(0), m.arg(1)])
        state['role'] = m.arg(1)
        m.ret(0)
    hook('apmngr_db_ap_role_update', role)
    for name in ('apmngr_ap_runinfo_update', 'apmngr_ap_run_state_update', 'apmngr_checksum_update', 'add_standby_ap', 'apmngr_support_capacity_get', 'cw_service_msg_add'):
        hook(name, ret())
    m.handlers[0x51ad88] = ret()  # reviewed reply list initialization
    hook('apmngr_ap_errno_set', lambda: (trace.append(['errno', m.arg(1)]), m.ret(0)))
    hook('_apmngr_pkt_result_code_set_err', lambda: (trace.append(['result_error', m.arg(1)]), m.ret(0)))
    # Actual read-only data used by strcmp on the matching-alias branch.
    def strcmp():
        a = bytes(m.u.mem_read(m.arg(0), 66)).split(b'\0', 1)[0]
        b = bytes(m.u.mem_read(m.arg(1), 66)).split(b'\0', 1)[0]
        m.ret((a > b) - (a < b))
    m.handlers[0x407d10] = strcmp
    result = execute(m, '_apmngr_pkt_join_req_listen', packet, transport, reply)
    return dict(old_role=old_role, new_role=new_role, model_changed=changed, lookup_failure=lookup_failure, alias_match=alias_match, result=result, trace=trace)


def main():
    path, digest = IMAGES['v4']
    elf = ELF32BE(ROOT / path, digest)
    rows = []
    for old_role in range(9):
        for new_role in (4, 6):
            for changed in (False, True):
                for lookup_failure in (False, True):
                    for alias_match in (False, True):
                        row = join(elf, old_role, new_role, changed, lookup_failure, alias_match)
                        events = [t for t in row['trace'] if t[:2] == ['event', 12]]
                        emitted = old_role == 5 and new_role == 6 and changed and not lookup_failure and alias_match
                        assert events == ([['event', 12, 5, 2, 333]] if emitted else []), row
                        if emitted:
                            assert row['trace'][:5] == [['model', 3, 333], ['event', 12, 5, 2, 333], ['model_sync', 3, 333], ['model_datasync', 3, 333], ['role', 3, 6]], row
                        row['model_event'] = bool(events)
                        rows.append(row)
    names = ['_apmngr_pkt_join_req_listen', 'apmngr_db_ap_hwver_and_model_update', 'apmngr_evt_notify', 'rdmngr_api_for_ap_model_update', 'rdmngr_db_ap_model_update', 'rdmngr_init', 'apmngr_callback_register', 'main']
    anchors = [dict(name=n, address=hex(SYM[n][0]), size=SYM[n][1], sha256=hashlib.sha256(elf.read(*SYM[n])).hexdigest()) for n in names]
    print(json.dumps(dict(scope=__doc__, binary_sha256=digest, anchors=anchors, joins=rows), indent=2))


if __name__ == '__main__':
    main()
