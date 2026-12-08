#!/usr/bin/env python3
"""Execute the V4 WLAN SQLite row callback and capture its packed record.

Original instructions parse synthetic column/value arrays and construct all
517 record bytes. SQLite iteration, libc string/integer/memory operations and
the final DB entry-load service are explicit substitutes. No SQLite engine,
AP, complete controller, packet serialization or checksum callback executes.
"""
import hashlib
import itertools
import json
import re
from pathlib import Path
from unicorn.mips_const import UC_MIPS_REG_A3

from audit_four_round_paths import IMAGES
from audit_hdap_paths import SYM, execute, vm
from audit_mobility_firmware import ELF32BE

ROOT = Path(__file__).resolve().parents[1]


def restore(elf, columns, fail_load=False):
    m = vm(elf, ['_wserv_for_each_cb'])
    for kind, offset, va, _, size, _, _, _ in elf.segments:
        if kind == 1:
            m.u.mem_write(va, elf.read(va, size))
    values, names = 0x102000, 0x103000
    for i, (key, value) in enumerate(columns.items()):
        kp, vp = 0x110000+i*512, 0x130000+i*512
        m.u.mem_write(kp, key.encode()+b'\0'); m.word(names+i*4, kp)
        m.word(values+i*4, 0 if value is None else vp)
        if value is not None:
            m.u.mem_write(vp, value.encode()+b'\0')
    def text(at):
        return bytes(m.u.mem_read(at, 1024)).split(b'\0', 1)[0]
    def compare(n=None):
        a, b = text(m.arg(0)), text(m.arg(1))
        if n is not None:
            a, b = a[:n], b[:n]
        m.ret((a>b)-(a<b))
    def atoi():
        match = re.match(rb'\s*([+-]?\d+)', text(m.arg(0)))
        m.ret(int(match[1]) if match else 0)
    m.handlers[0x407d10] = compare
    m.handlers[0x407010] = lambda: compare(m.arg(2))
    m.handlers[0x4076d0] = atoi
    m.handlers[0x407920] = lambda: (m.u.mem_write(m.arg(0), (text(m.arg(1))+bytes(m.arg(2)))[:m.arg(2)]), m.ret(m.arg(0)))
    records = []
    m.handlers[SYM['wserv_db_entry_load'][0]] = lambda: (records.append(bytes(m.u.mem_read(m.arg(0), 517)).hex()), m.ret(-1 if fail_load else 0))
    reviewed = {0x406dd0, 0x407010, 0x407230, 0x4073c0, 0x4076d0,
                0x407920, 0x407d10, 0x589da8, SYM['wserv_db_entry_load'][0]}
    assert m.calls == reviewed, [hex(a) for a in m.calls ^ reviewed]
    m.u.reg_write(UC_MIPS_REG_A3, names)
    result = execute(m, '_wserv_for_each_cb', 0, len(columns), values)
    return dict(columns=columns, fail_load=fail_load, result=result, records=records)


def base():
    return dict(serv_id='7', enable='on', auto_bind='on', default_bind_vlan='200',
                default_bind_freq='257', ssid='NativeWiFi', ssid_code_type='1',
                desc='Synthetic WLAN record', isolate='0', ssidbrd='1', encryption='1',
                auth='2', cipher='2', radius_ip='192.0.2.1', radius_port='1812',
                radius_acct_port='1813', radius_pwd='synthetic-radius-key',
                key_update_intv='86400', key='synthetic-test-key', bw_ctrl_enable='1',
                bw_ctrl_mode='1', up_limit='1250', down_limit='2500',
                igmp_snooping_enable='on', igmp_drop_unknown='1', igmp_2g_rate='6',
                igmp_5g_rate='24', igmp_query_interval='125', igmp_max_resp_time='10',
                igmp_snooping_switch='on', igmp_query_switch='off', ssid_id='synthetic-ssid-id',
                mlo_switch='0', priv_key='unused')


def main():
    path, digest = IMAGES['v4']; elf = ELF32BE(ROOT/path, digest)
    rows = []
    for encryption, enabled, broadcast in itertools.product((0, 1, 4), ('on', 'off'), ('0', '1')):
        c = dict(base(), encryption=str(encryption), enable=enabled, ssidbrd=broadcast,
                 auth='3' if encryption == 4 else '2')
        rows.append(dict(kind='normal', **restore(elf, c)))
    for key in ('enable', 'auto_bind', 'igmp_snooping_enable', 'igmp_snooping_switch', 'igmp_query_switch'):
        for value in ('on', 'off', '1', 'true', 'ON'):
            c = dict(base()); c[key] = value
            rows.append(dict(kind='text_flag', changed=key, **restore(elf, c)))
    for key in ('isolate', 'ssidbrd', 'bw_ctrl_enable', 'mlo_switch'):
        for value in ('0', '1', 'on', 'true'):
            c = dict(base()); c[key] = value
            rows.append(dict(kind='integer_flag', changed=key, **restore(elf, c)))
    for key in ('igmp_2g_rate', 'igmp_5g_rate', 'igmp_query_interval'):
        for value in ('255', '256', '257', '65535'):
            c = dict(base()); c[key] = value
            rows.append(dict(kind='byte_in_short', changed=key, **restore(elf, c)))
    for key in base():
        c = dict(base()); c[key] = None
        rows.append(dict(kind='null_column', changed=key, **restore(elf, c)))
    rows.append(dict(kind='load_failure', **restore(elf, base(), True)))
    rows.append(dict(kind='unknown_column', **restore(elf, dict(base(), unknown_field='1'))))
    for row in rows:
        failed = row['kind'] in ('null_column', 'load_failure', 'unknown_column')
        assert row['result'] == int(failed), row
        assert len(row['records']) == int(not failed or row['fail_load']), row
    at, size = SYM['_wserv_for_each_cb']
    print(json.dumps(dict(scope=__doc__, binary_sha256=digest,
                         anchors=[dict(name='_wserv_for_each_cb', address=hex(at), size=size,
                                       sha256=hashlib.sha256(elf.read(at, size)).hexdigest())], rows=rows), indent=2))


if __name__ == '__main__':
    main()
