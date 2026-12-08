#!/usr/bin/env python3
"""Execute V4 WLAN JCS add/modify with nonzero old records and stack bytes.

Original instructions parse typed JSON services, build/copy the517-byte entry,
clear security unions and call native change/binding callbacks. JSON/libc,
allocation and final DB/callback services are explicit substitutes. Captured
records then enter the original checksum/MD5 harness with a fixed native RF,
rate and single binding. No SQL writer, worker, packet sender, driver or AP runs.
"""
import hashlib
import itertools
import json
from pathlib import Path

from audit_four_round_paths import IMAGES
from audit_hdap_paths import SYM, execute, vm
from audit_mobility_firmware import ELF32BE
from audit_native_config_checksum import Checksum
from audit_wserv_projection import base, restore

ROOT = Path(__file__).resolve().parents[1]


class Digests:
    def __init__(self, elf):
        self.harnesses = []
        for igmp, disabled, mlo in itertools.product((False,True), repeat=3):
            check = Checksum(elf, cap43=igmp, cap63=disabled, mlo=mlo, mask=1)
            check.m.u.mem_write(0x119000, bytes(1024))
            check.m.u.mem_write(0x114000, bytes.fromhex('0100000000c8')+bytes(6))
            self.harnesses.append((check, check.next))
        self.radio = self.harnesses[0][0].radios[0].hex()
        self.rates = self.harnesses[0][0].rates.hex()

    def run(self, record):
        rows = []
        for check, heap in self.harnesses:
            check.m.u.mem_write(0x115000+16, bytes.fromhex(record))
            check.next = heap
            result = check.run()
            rows.append(dict(igmp=check.cap43,disabled=check.cap63,mlo=check.mlo,
                             md5=result['md5']))
        return rows


def lifecycle(elf, op, encryption, seed, enabled, mlo, interval):
    name = '_uac_wserv_jcs_'+op
    m = vm(elf, [name])
    for kind, offset, va, _, size, _, _, _ in elf.segments:
        if kind == 1:
            m.u.mem_write(va, elf.read(va, size))
    m.u.mem_write(0x1e0000, bytes([seed])*0x10000)
    before = bytearray.fromhex(restore(elf, base())['records'][0])
    before[353] = 0xa5
    before[442:494] = bytes((i*7+31)&255 for i in range(52))
    values = dict(base(), serv_id=7, encryption=encryption, auth=3 if encryption == 4 else 2,
                  enable='on' if enabled else 'off', mlo_switch=mlo,
                  ssid='After-WiFi', igmp_query_interval=interval)
    text_keys = {'enable', 'auto_bind', 'ssid', 'desc', 'key', 'radius_ip', 'radius_pwd',
                 'igmp_snooping_enable', 'igmp_snooping_switch', 'igmp_query_switch', 'ssid_id', 'priv_key'}
    values = {k:(v if k in text_keys else int(v)) for k,v in values.items()}
    # Original references to the broadcast key can use a DAT symbol.
    asked, nodes, pointers = [], {}, {}
    for i, (key, value) in enumerate(values.items()):
        node, string = 0x110000+i*16, 0x120000+i*256
        nodes[node] = value; pointers[key] = node
        if isinstance(value, str):
            m.u.mem_write(string, value.encode()+b'\0')
            nodes[node] = (value, string)
    def text(at):
        return bytes(m.u.mem_read(at, 1024)).split(b'\0', 1)[0]
    def get():
        key = text(m.arg(1)).decode(); asked.append(key); m.ret(pointers.get(key, 0))
    def compare(n=None):
        a,b = text(m.arg(0)),text(m.arg(1))
        if n is not None:a,b=a[:n],b[:n]
        m.ret((a>b)-(a<b))
    m.handlers[0x407ab0] = get
    m.handlers[0x406ff0] = lambda:m.ret(6 if isinstance(nodes[m.arg(0)],tuple) else 3)
    m.handlers[0x407190] = lambda:m.ret(nodes[m.arg(0)][1])
    m.handlers[0x407440] = lambda:m.ret(nodes[m.arg(0)])
    m.handlers[0x407580] = lambda:m.ret(int(bool(nodes[m.arg(0)])))
    output = {}
    m.handlers[0x4074d0] = lambda:(output.update(value=m.arg(0)),m.ret(0x140000))
    m.handlers[0x4075e0] = lambda:m.ret(0)
    m.handlers[0x407d10] = compare
    m.handlers[0x407010] = lambda:compare(m.arg(2))
    m.handlers[0x407920] = lambda:(m.u.mem_write(m.arg(0),(text(m.arg(1))+bytes(m.arg(2)))[:m.arg(2)]),m.ret(m.arg(0)))
    m.handlers[0x4082a0] = lambda:(m.u.mem_write(0x150000, bytes(m.arg(0)*m.arg(1))),m.ret(0x150000))
    m.handlers[0x407df0] = lambda:m.ret(0)
    for at in (0x407150, 0x4078a0, 0x407c30):
        def unexpected(at=at):raise AssertionError(('unexpected floating JSON branch',hex(at)))
        m.handlers[at] = unexpected
    trace, captured = [], []
    m.handlers[SYM['apmngr_db_get_ap_max'][0]] = lambda:m.ret(32)
    def capture(tag):
        if tag == 'add':m.word(m.arg(0)+128,7)
        captured.append(bytes(m.u.mem_read(m.arg(0),517)).hex());trace.append([tag])
        m.ret(7 if tag == 'add' else 0)
    m.handlers[SYM['wserv_db_entry_add'][0]] = lambda:capture('add')
    if op == 'modify':
        m.handlers[SYM['wserv_db_get_entry_by_id'][0]] = lambda:(m.u.mem_write(m.arg(1),bytes(before)),m.ret(0))
        m.handlers[SYM['wserv_db_entry_modify'][0]] = lambda:capture('modify')
    for called, tag in [('uac_wservice_callback_proc','callback'),('uac_wservice_refresh_bind_list','rebind'),
                        ('wserv_db_entry_get_binded_ap_id_bm','bound'),('_uac_wserv_update_aps_md5','md5'),
                        ('wserv_db_entry_enable','enable'),('wserv_db_entry_disable','disable'),
                        ('uac_wservice_sync_all_wlan_to_re','sync_re')]:
        if SYM[called][0] in m.calls:
            m.handlers[SYM[called][0]] = lambda tag=tag:(trace.append([tag,m.arg(0)]),m.ret(0))
    reviewed = {0x406dd0,0x406ff0,0x407010,0x407150,0x407190,0x407230,0x4073c0,
                0x407440,0x4074d0,0x407580,0x4075e0,0x4078a0,0x407920,0x407ab0,
                0x407c30,0x407d10,0x407df0,0x4082a0,0x541aa4,0x589da8,
                0x5d7f18,0x5db5ec,0x5e1188,0x5ed6ec}
    reviewed |= {0x5ec620} if op == 'add' else {0x407930,0x5daf4c,0x5ebe20,0x5ecd64,0x5eceec,0x5ed080}
    assert m.calls == reviewed, [hex(a) for a in m.calls ^ reviewed]
    execute(m, name, 0x100000, 0x101000)
    assert len(captured) == 1, (op, values, asked, trace, output)
    assert output['value'] == 7, (op,output)
    return dict(op=op,encryption=encryption,seed=seed,enabled=enabled,mlo=mlo,interval=interval,
                input=values,before=before.hex(),after=captured[0],trace=trace)


def main():
    path,digest = IMAGES['v4']; elf = ELF32BE(ROOT/path,digest)
    rows = [lifecycle(elf,*args) for args in itertools.product(('add','modify'),(0,1,4),(0,0x5a,0xa5),(0,1),(0,1),(125,257))]
    digests = Digests(elf)
    for row in rows:
        row['digests'] = digests.run(row['after'])
        columns = {k:str(v) for k,v in row['input'].items()}
        restored = restore(elf, columns);assert restored['result'] == 0
        row['restored'] = restored['records'][0]
        row['restored_digests'] = digests.run(row['restored'])
    sql = []
    existing = json.loads((ROOT/'docs/native-wserv-projection-evidence.json').read_text())
    for row in existing['rows']:
        if row['kind'] in ('normal','text_flag','integer_flag','byte_in_short'):
            result = restore(elf, row['columns'])
            assert result['result'] == 0
            record = result['records'][0]
            assert record == row['records'][0]
            sql.append(dict(columns=row['columns'],record=record,digests=digests.run(record)))
    for key in ('bw_ctrl_enable','igmp_drop_unknown'):
        for value in ('257','-1'):
            columns = dict(base());columns[key] = value
            result = restore(elf, columns);assert result['result'] == 0
            record = result['records'][0]
            sql.append(dict(columns=columns,record=record,digests=digests.run(record)))
    for encoding in ('0','1'):
        columns = dict(base(),ssid='中文WiFi',ssid_code_type=encoding)
        result = restore(elf, columns);assert result['result'] == 0
        record = result['records'][0]
        sql.append(dict(columns=columns,record=record,digests=digests.run(record)))
    names = ['_uac_wserv_jcs_add','_uac_wserv_jcs_modify']
    anchors = [dict(name=n,address=hex(SYM[n][0]),size=SYM[n][1],sha256=hashlib.sha256(elf.read(*SYM[n])).hexdigest()) for n in names]
    print(json.dumps(dict(scope=__doc__,binary_sha256=digest,anchors=anchors,
                         fixture=dict(radio=digests.radio,rates=digests.rates,vlan=200),
                         rows=rows,sql=sql),indent=2))


if __name__ == '__main__':main()
