#!/usr/bin/env python3
"""Execute V4 RF common reset on nonzero retained checksum records.

The original init_comPara owns all record writes/preserved bytes. AP/model
lookup, profile, HDAP query, locks and debug are explicit substitutes. Model
management-rate inputs are1 for each band and default power0. Each result also
enters the original checksum callback/MD5 harness with no WLAN bindings and a
fixed native rate record. Separate actual peer transform cases distinguish
native channel0 from signed16 -1. No service, SQLite worker, network, driver or
physical AP executes.
"""
import hashlib
import itertools
import json
from pathlib import Path
from unicorn.mips_const import UC_MIPS_REG_A3

from audit_four_round_paths import IMAGES
from audit_hdap_paths import SYM, execute, vm
from audit_mesh_paths import arg
from audit_mobility_firmware import ELF32BE
from audit_native_config_checksum import Checksum

ROOT=Path(__file__).resolve().parents[1]


def common(elf):
    rows=[]
    checksum=Checksum(elf)
    heap=checksum.next
    checksum.m.u.mem_write(0x111000+0x100+72,b'\0')
    checksum.m.u.mem_write(0x113000,b'\0')
    checksum.m.u.mem_write(0x113000+12,b'\0')
    for band,features,enabled,width,hdap,rssi in itertools.product((0,1),((0,0,0),(1,0,0),(1,1,0),(1,1,1)),(0,1),(-1,0,2),(0,1),range(4)):
        ac,ax,be=features
        m=vm(elf,['rdmngr_db_init_comPara'])
        record=0x100000
        before=bytearray((i*17+85+rssi*31)%256 for i in range(84))
        before[:4]=(17).to_bytes(4,'big');before[4:8]=(17).to_bytes(4,'big')
        before[43:47]=bytes([rssi&1,(-63-rssi*4)&255,(rssi>>1)&1,(-80-rssi*2)&255])
        m.u.mem_write(record,bytes(before))
        m.word(0x7cc640,1);m.word(0x7cc644,1)
        m.handlers[SYM['apmngr_db_entry_get_by_id'][0]]=lambda:m.ret(0)
        def model():
            at=arg(m,3)
            m.u.mem_write(at,bytes(0x114))
            m.word(at+4,ac);m.word(at+8,ax);m.word(at+0x14,be)
            m.u.mem_write(at+0x1e,(64).to_bytes(2,'big'))
            m.word(at+0x30,width&0xffffffff);m.ret(0)
        m.handlers[SYM['apdb_get_radio_by_id'][0]]=model
        m.handlers[SYM['apdb_is_hdap_by_id'][0]]=lambda:m.ret(hdap)
        for at in (0x407810,0x407690,0x407350,0x407a20,0x407ba0,0x407c30):
            def unexpected(at=at):raise AssertionError(('unexpected FP helper',hex(at)))
            m.handlers[at]=unexpected
        m.u.reg_write(UC_MIPS_REG_A3,enabled)
        assert execute(m,'rdmngr_db_init_comPara',333,record+4,band)==0
        after=bytes(m.u.mem_read(record,84))
        assert after[43:47]==before[43:47]
        assert after[11]==before[11] and after[29]==before[29]
        assert after[15]==before[15] and after[20:22]==b'\0\0'
        checksum.m.u.mem_write(0x111000,after)
        checksum.mask,checksum.support_ac=enabled,bool(ac)
        checksum.next=heap  # Reuse explicitly freed synthetic callback buffers.
        digest=checksum.run()
        rows.append(dict(band=band,ac=ac,ax=ax,be=be,enabled=enabled,width=width,hdap=hdap,
                         before=before.hex(),after=after.hex(),rates=checksum.rates.hex(),
                         chunks=digest['chunks'],md5=digest['md5']))
    return rows


def peer(elf):
    rows=[]
    for channel,flag in itertools.product((0,65535), (0,65535)):
        m=vm(elf,['rdmngr_db_do_relativity'])
        source,peer=0x100000,0x101000
        m.u.mem_write(source,bytes(72));m.u.mem_write(peer,bytes(72))
        m.u.mem_write(source+8,channel.to_bytes(2,'big'))
        m.u.mem_write(peer+8,(36).to_bytes(2,'big'))
        result=execute(m,'rdmngr_db_do_relativity',source,peer,flag)
        actual=int.from_bytes(m.u.mem_read(peer+8,2),'big')
        assert actual==(65535 if channel==65535 else 149 if flag==65535 else 36)
        rows.append(dict(channel=channel,flag=flag,peer_channel=actual,result=result))
    return rows


def main():
    path,digest=IMAGES['v4'];elf=ELF32BE(ROOT/path,digest)
    anchors=[dict(name=n,address=hex(SYM[n][0]),size=SYM[n][1],sha256=hashlib.sha256(elf.read(*SYM[n])).hexdigest()) for n in ['rdmngr_db_init_comPara','rdmngr_db_do_relativity']]
    print(json.dumps(dict(scope=__doc__,binary_sha256=digest,anchors=anchors,common=common(elf),peer=peer(elf)),indent=2))


if __name__=='__main__':main()
