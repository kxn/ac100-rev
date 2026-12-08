#!/usr/bin/env python3
"""Run original RF connect -> common initialization -> state initialization.

Model/AP queries, model default rates/power, index mapping, locks and libc are
explicit substitutes. Fresh input records start dirty with the native free
sentinel; reconnect records contain nonzero source bytes. The original code
owns zeroing and every common/state write. The reload cases also execute the original common-field SQL writer and row
loader; SQL query/execute and formatting are explicit substitutes. No SQLite
engine, full Join, driver or AP hardware executes. Default power is zero; FP power conversion is not covered.
"""
import hashlib
import itertools
import json
import re
from pathlib import Path

from audit_four_round_paths import IMAGES
from audit_hdap_paths import SYM, execute, vm
from audit_mesh_paths import arg
from audit_mobility_firmware import ELF32BE
from audit_radio_projection import restore

ROOT = Path(__file__).resolve().parents[1]
NAMES = ['rdmngr_db_ap_connect', 'rdmngr_db_init_comPara', 'rdmngr_db_init_state']


def connect(elf, features, width, hdap, fresh):
    m = vm(elf, NAMES)
    entry, table, records = 0x100000, 0x110000, 0x120000
    m.u.mem_write(entry + 0x10, b'\0\1')
    m.word(entry + 0x14, 0)
    m.word(0x7cc650, table)
    m.word(0x7cc65c, 8)
    m.word(0x7cc640, 1)
    m.word(0x7cc644, 1)
    before = []
    for i in range(2):
        at = records + i*0x100
        raw = bytearray((n*17+85+i*13)&255 for n in range(84))
        raw[:4] = (0xffffffff if fresh else 17+i).to_bytes(4, 'big')
        raw[4:8] = (17+i).to_bytes(4, 'big')
        raw[72] = 1
        before.append(raw.hex())
        m.u.mem_write(at, bytes(raw))
        m.word(table+i*8, 1)
        m.word(table+i*8+4, at)
    m.handlers[SYM['rdmngr_db_generate_rd_idx'][0]] = lambda: m.ret(m.arg(1)-1)
    m.handlers[SYM['apdb_get_dft_radio_freq_by_id'][0]] = lambda: m.ret(m.arg(2)-1)
    m.handlers[SYM['apmngr_db_entry_get_by_id'][0]] = lambda: m.ret(0)
    for name, value in [('apmngr_db_get_ap_max',16), ('apmngr_db_get_template_max',4), ('apmngr_db_get_sensor_max',2)]:
        m.handlers[SYM[name][0]] = lambda value=value: m.ret(value)
    def model():
        at = arg(m,3)
        m.u.mem_write(at,bytes(0x114))
        for off,value in zip((4,8,0x14),features): m.word(at+off,value)
        m.u.mem_write(at+0x1e,(64).to_bytes(2,'big'))
        m.word(at+0x30,width&0xffffffff)
        m.ret(0)
    m.handlers[SYM['apdb_get_radio_by_id'][0]] = model
    m.handlers[SYM['apdb_is_hdap_by_id'][0]] = lambda: m.ret(hdap)
    def unexpected(): raise AssertionError('unexpected parent/allocation/FP branch')
    for name in ['rdmngr_db_get_radio_list_by_ap_id','rdmngr_db_generate_rd_idx_by_rd_id']:
        m.handlers[SYM[name][0]] = unexpected
    for at in (0x4082a0,0x407810,0x407690,0x407350,0x407a20,0x407ba0,0x407c30):
        m.handlers[at]=unexpected
    result = execute(m,'rdmngr_db_ap_connect',entry,2,333)
    after = [bytes(m.u.mem_read(records+i*0x100,84)).hex() for i in range(2)]
    assert result == 0
    for b,a in zip(before,after):
        b,a=bytes.fromhex(b),bytes.fromhex(a)
        if fresh:
            assert a[11]==a[15]==a[29]==0 and a[20:22]==bytes(2) and a[43:47]==bytes(4)
            assert a[12:14]==b'\xff\xff' and a[50:58]==bytes([255])*8
        else: assert a[8:58]==b[8:58]
    return dict(ac=features[0],ax=features[1],be=features[2],width=width,hdap=hdap,fresh=fresh,before=before,after=after)


def reload(elf, before):
    name = 'rdmngr_db_sqlite_rd_cfg_update'
    m = vm(elf, [name])
    for kind,_,va,_,size,_,_,_ in elf.segments:
        if kind == 1: m.u.mem_write(va,elf.read(va,size))
    at=0x101000
    m.u.mem_write(at,before)
    m.word(0x7cc66c,1)
    sql=[]
    def text(at): return bytes(m.u.mem_read(at,4096)).split(b'\0',1)[0].decode()
    def snprintf():
        values=iter(range(3,200))
        def field(match):
            value=arg(m,next(values))
            if match[0]=='%s': return text(value)
            return str(value-(1<<32) if match[0]=='%d' and value>=1<<31 else value)
        value=re.sub(r'%[sdu]',field,text(m.arg(2)))
        m.u.mem_write(m.arg(0),value.encode()[:m.arg(1)-1]+b'\0')
        m.ret(len(value))
    m.handlers[0x4077b0]=snprintf
    m.handlers[0x407fb0]=lambda:(m.word(arg(m,3),1),m.ret(0))
    m.handlers[0x407d60]=lambda:(sql.append(text(m.arg(1))),m.ret(0))
    m.handlers[0x407df0]=lambda:m.ret(0)
    m.handlers[0x408410]=lambda:m.ret(0)
    assert execute(m,name,at)==0 and len(sql)==1
    columns=dict(re.findall(r"(\w+) = '([^']*)'",sql[0]))
    # rf_id/enable are retained by this common-field UPDATE, not invented
    # SQL SET assignments. Supply their existing values to the row loader.
    columns.pop('key',None)
    columns=dict(rf_id=str(int.from_bytes(before[:4],'big')),rf_state='on' if before[72] else 'off',**columns)
    loaded=restore(elf,columns)
    assert loaded['result']==0
    after=bytes.fromhex(loaded['record'])
    for n in (11,15,20,21,29): assert after[n]==0
    assert after[73]==0
    return dict(before=before.hex(),columns=columns,after=after.hex())


def main():
    path,digest=IMAGES['v4'];elf=ELF32BE(ROOT/path,digest)
    rows=[connect(elf,*args) for args in itertools.product(((0,0,0),(1,0,0),(1,1,0),(1,1,1)),(-1,0,2),(0,1),(False,True))]
    reloads=[]
    for row in rows:
        if not row['fresh'] or row['width']!=-1 or row['hdap']: continue
        for raw,channel,pad in itertools.product(row['after'],(0,-1,36),(0x5a,0xa5)):
            source=bytearray.fromhex(raw)
            source[12:14]=(channel&65535).to_bytes(2,'big')
            for n in (11,15,29): source[n]=pad
            source[20:22]=b'\x12\x34'
            source[50:58]=bytes([2,255,1,0,2,255,2,255])
            reloads.append(reload(elf,bytes(source)))
    anchors=[dict(name=n,address=hex(SYM[n][0]),size=SYM[n][1],sha256=hashlib.sha256(elf.read(*SYM[n])).hexdigest()) for n in NAMES+['rdmngr_db_sqlite_rd_cfg_update','rdmngr_db_sqlite_cb']]
    print(json.dumps(dict(scope=__doc__,binary_sha256=digest,anchors=anchors,rows=rows,reloads=reloads),indent=2))

if __name__=='__main__': main()
