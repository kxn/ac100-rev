#!/usr/bin/env python3
"""Execute V4 telnet action, AP DB setters and its queued SQL consumer.

The original action decides send eligibility and whether to enqueue SQL.
The original in-memory setters and SQL consumer execute. AP lookup, locks,
telnet sender entry, notify queue, libc/formatter and SQL execution are explicit
substitutes. Captured SQL identifies the actual table, not one inferred from
the runtime field written. No AP, database server, thread or socket runs.
"""
import hashlib,json
from unicorn.mips_const import UC_MIPS_REG_A3,UC_MIPS_REG_SP
from audit_four_round_paths import IMAGES,Machine
from audit_hdap_paths import SYM
from audit_native_config_checksum import OBJECTS
from audit_rate_projection import ROOT
from audit_mobility_firmware import ELF32BE

NAMES=['apmngr_ap_telnet_status_update','apmngr_db_entry_telnet_set','apmngr_db_telnet_status_update','apmngr_db_telnet_port_get','_apmngr_db_sqlite_ap_telnet_update']

def scenario(elf,enabled,state,master,failure):
    m=Machine(elf,[SYM[n] for n in NAMES]);row=0x120000+728;ids=0x110000;messages=[];sql=[];sends=[]
    m.word(OBJECTS['apmngr_ap_num_max'],32);m.word(OBJECTS['g_apmngr_entry_array'],0x120000)
    m.u.mem_write(OBJECTS['g_apmngr_telnet_port'],(2323).to_bytes(2,'big'))
    m.word(row+0x1c,1);m.word(row+0x2ac,state);m.u.mem_write(row+16,b'\0\1');m.u.mem_write(ids,b'\0\1')
    def entry():m.u.mem_write(m.arg(1),bytes(m.u.mem_read(row,728)));m.ret(0)
    def send():sends.append([m.arg(0),m.arg(1),m.arg(2)]);m.ret(-1 if failure else 0)
    def notify():
        assert m.arg(0)==0x14 and m.arg(2)==4
        messages.append(bytes(m.u.mem_read(m.arg(1),4)));m.ret(0)
    def string(ptr):
        if ptr>=0x400000:return elf.read(ptr,160).split(b'\0',1)[0].decode()
        out=bytearray()
        while (c:=m.u.mem_read(ptr+len(out),1)[0]):out.append(c)
        return out.decode()
    def snprintf():
        sp=m.u.reg_read(UC_MIPS_REG_SP)
        result=string(m.arg(2))%(string(m.u.reg_read(UC_MIPS_REG_A3)),m.word(sp+16),m.word(sp+20))
        m.u.mem_write(m.arg(0),(result.encode()+b'\0')[:m.arg(1)]);m.ret(len(result))
    m.handlers[SYM['apmngr_db_entry_get_by_id'][0]]=entry
    m.handlers[SYM['multi_link_status_get'][0]]=lambda:m.ret(int(master))
    m.handlers[SYM['apmngr_telnet_config_send'][0]]=send
    m.handlers[SYM['apmngr_db_sqlite_notify_msg'][0]]=notify
    m.handlers[0x4073c0]=lambda:(m.u.mem_write(m.arg(0),bytes(m.arg(2))),m.ret(m.arg(0)))
    for at in (0x4082d0,0x407f30):m.handlers[at]=lambda:m.ret(0)
    m.handlers[0x4077b0]=snprintf
    m.handlers[0x407d60]=lambda:(sql.append(string(m.arg(1))),m.ret(0))
    for at in m.calls-m.handlers.keys():
        if any(a<=at<a+n for a,n in m.ranges):continue
        def trap(at=at):raise AssertionError(('unreviewed telnet action callee',hex(at)))
        m.handlers[at]=trap
    result=m.run(SYM[NAMES[0]][0],ids,1,int(enabled))
    active=state in (2,3) and master
    assert result==(0xffffffff if active and failure else 0)
    assert m.u.mem_read(row+0x206,1)[0]==int(enabled)
    assert sends==([[1,int(enabled),2323]] if active else [])
    assert len(messages)==int(active and not failure)
    for message in messages:
        m.u.mem_write(0x112000,message)
        assert m.run(SYM[NAMES[-1]][0],0x112000)==0
    assert sql==([f'UPDATE ApEntryCfg_table SET telnet_status = {int(enabled)} WHERE entry_id = 1;'] if active and not failure else []),sql
    return dict(enabled=enabled,state=state,master=master,submission_failed=failure,result=result,volatile_flag=int(enabled),sql=sql,sends=sends)

def main():
    path,digest=IMAGES['v4'];elf=ELF32BE(ROOT/path,digest)
    rows=[scenario(elf,e,s,m,f)for e in(False,True)for s in(0,2,3)for m in(False,True)for f in(False,True)]
    anchors=[dict(name=n,address=hex(SYM[n][0]),size=SYM[n][1],sha256=hashlib.sha256(elf.read(*SYM[n])).hexdigest())for n in NAMES]
    print(json.dumps(dict(scope=__doc__,binary_sha256=digest,anchors=anchors,rows=rows),indent=2))

if __name__=='__main__':main()
