#!/usr/bin/env python3
"""Execute V4/V6 roam master coordinators to verify the9d entry gate.

Only each complete master callback executes original instructions. Config/AP
reads, memset/logging, working-channel entry points, RF-info,9d/57 entry points
and automatic-mode count queries are explicit substitutes. Eligible AP/CAP is
assumed for sender-entry traces; packets/drivers are not executed. All reached
external targets must be reviewed handlers. No sockets or firmware threads run.
"""
import hashlib
import json
from audit_four_round_paths import IMAGES, Machine
from audit_hdap_paths import SYM
from audit_mobility_firmware import ELF32BE
from audit_rate_projection import ROOT


def run(elf, symbols, version, configured, actual):
    root = symbols['_wsta_intelligent_roam_ctl_pkt_send_cb']
    m = Machine(elf, [root])
    trace = []

    def cfg():
        m.u.mem_write(m.arg(0), bytes([configured, actual]) + bytes(34 if version == 'v6' else 32))
        m.ret(0)

    def entry():
        m.u.mem_write(m.arg(1), bytes(984 if version == 'v6' else 728))
        m.word(m.arg(1) + 12, 1)
        m.u.mem_write(m.arg(1) + 16, b'\0\1')
        m.ret(0)

    def called(name):
        trace.append(name)
        m.ret(0)

    m.handlers[symbols['wsta_roam_db_cfg_get'][0]] = cfg
    m.handlers[symbols['apmngr_db_entry_get_by_id'][0]] = entry
    m.handlers[symbols['rdmngr_working_channel_send_by_ap_id'][0]] = lambda: called('working_channels')
    m.handlers[symbols['_wsta_intelligent_roam_set_rd_info'][0]] = lambda: called('rf_info')
    m.handlers[symbols['_wstat_roam_update_wireless_network_mode_to_ap'][0]] = lambda: called('9d')
    m.handlers[symbols['apmngr_db_active_ap_num_get'][0]] = lambda: m.ret(0)
    m.handlers[symbols['get_high_per_ap_cnt'][0]] = lambda: m.ret(5)
    m.handlers[symbols['wireless_network_mode_change_handle'][0]] = lambda: called('global_mode2')
    if version == 'v4':
        memset, log, params = 0x4073c0, 0x406dd0, 0x4897a4
    else:
        memset, log, params = 0x8b9c40, 0x8ba020, 0x4e8e80
        m.handlers[symbols['uac_wserv_send_working_chnl_by_ap_id'][0]] = lambda: called('ssid_working_channels')
    m.handlers[memset] = lambda: (m.u.mem_write(m.arg(0), bytes([m.arg(1)&255])*m.arg(2)), m.ret(m.arg(0)))
    m.handlers[log] = lambda: m.ret(0)
    m.handlers[params] = lambda: called('57')
    for at in m.calls - m.handlers.keys():
        def trap(at=at):
            raise AssertionError(('unreviewed roam master callee', hex(at)))
        m.handlers[at] = trap
    result = m.run(root[0], 1)
    expected = ['working_channels'] + (['ssid_working_channels'] if version == 'v6' else [])
    if configured == 1 or configured == 0 and actual == 1:
        expected += ['rf_info', '9d']
    expected += ['57']
    assert result == 0 and trace == expected, (version, configured, actual, trace)
    return dict(version=version, configured=configured, actual=actual, trace=trace,
                sends9d='9d' in trace, result=result)


def main():
    rows, anchors = [], []
    for version in ('v4', 'v6'):
        path, digest = IMAGES[version]
        elf = ELF32BE(ROOT/path, digest)
        sym = SYM if version == 'v4' else {f[3]:(int(f[0],16),int(f[1],16)) for line in (ROOT/'.local/ac100/rootfs/usr/sbin/uac_symbol_fun').read_text().splitlines() if len(f:=line.split())==4}
        at, size = sym['_wsta_intelligent_roam_ctl_pkt_send_cb']
        anchors.append(dict(version=version,binary_sha256=digest,name='_wsta_intelligent_roam_ctl_pkt_send_cb',address=hex(at),size=size,sha256=hashlib.sha256(elf.read(at,size)).hexdigest()))
        rows += [run(elf,sym,version,configured,actual) for configured in (0,1,2) for actual in (1,2)]
    print(json.dumps(dict(scope=__doc__,anchors=anchors,rows=rows),indent=2))


if __name__ == '__main__':
    main()
