#!/usr/bin/env python3
"""Execute the original ordinary RF JCS submission coordinator.

JSON, retained DB/model lookup, native DB setters, checksum update, sender,
linked modification and RD callback dispatch are terminal substitutes. The
original coordinator owns order, failure branches and call counts; no ACK is
injected into it, because the native sender accepts a queue submission. Actual
negative response/FIFO progress is independently covered by ACK queue evidence.
No complete controller, driver, SQLite worker or wireless AP executes.
"""
import hashlib
import json
from pathlib import Path
from audit_four_round_paths import IMAGES
from audit_hdap_paths import SYM, execute, vm
from audit_mobility_firmware import ELF32BE

ROOT=Path(__file__).resolve().parents[1]
NAME='_uac_rdmngr_jcs_modify'


def scenario(elf,fault):
    m=vm(elf,[NAME])
    for kind,_,va,_,size,_,_,_ in elf.segments:
        if kind==1:m.u.mem_write(va,elf.read(va,size))
    trace=[]
    values={'rf_id':17,'freq_band':0,'mode':6,'bandwidth':0,'channel':6,'power_level':10,'max_usr':64,'antenna':0,'frag_thr':2346,'bcn_intvl':100,'manage_frame_rate':1,'rts_thr':2346,'dtim_prd':1,'rf_chnl_reselect':0}
    nodes={0x110000+i*16:v for i,v in enumerate(values.values())}
    pointers={k:0x110000+i*16 for i,k in enumerate(values)}
    def text(at):return bytes(m.u.mem_read(at,256)).split(b'\0',1)[0].decode()
    m.handlers[0x407ab0]=lambda:m.ret(pointers.get(text(m.arg(1)),0))
    for node,value in nodes.items():
        if isinstance(value,str):m.u.mem_write(node+0x10000,value.encode()+b'\0')
    m.handlers[0x406ff0]=lambda:m.ret(6 if isinstance(nodes[m.arg(0)],str) else 3)
    m.handlers[0x407190]=lambda:m.ret(m.arg(0)+0x10000)
    m.handlers[0x407d10]=lambda:m.ret((text(m.arg(0))>text(m.arg(1)))-(text(m.arg(0))<text(m.arg(1))))
    m.handlers[0x407440]=lambda:m.ret(nodes[m.arg(0)])
    m.handlers[0x4074d0]=lambda:m.ret(0x180000)
    m.handlers[0x4075e0]=lambda:m.ret(0)
    def old():
        b=bytearray(84);b[:4]=(17).to_bytes(4,'big');b[4:8]=(17).to_bytes(4,'big');b[8]=0;b[9]=6;b[12:14]=(6).to_bytes(2,'big');b[72]=1
        m.u.mem_write(m.arg(1),bytes(b));m.ret(0)
    m.handlers[SYM['rdmngr_db_rd_entry_get'][0]]=old
    m.handlers[SYM['rdmngr_db_generate_ap_id'][0]]=lambda:m.ret(1)
    m.handlers[SYM['apmngr_db_entry_get_by_id'][0]]=lambda:(m.word(m.arg(1)+0x40,333),m.ret(0))
    m.handlers[SYM['apdb_is_hdap_by_id'][0]]=lambda:m.ret(0)
    m.handlers[SYM['rdmngr_profile_support_rssi_kick'][0]]=lambda:m.ret(1)
    m.handlers[SYM['_uac_rdmngr_check_rd_chnl'][0]]=lambda:m.ret(1)
    m.handlers[SYM['rdmngr_db_rd_entry_set'][0]]=lambda:(trace.append(['db_set']),m.ret(0))
    m.handlers[SYM['rdmngr_callback_proc'][0]]=lambda:(trace.append(['callback',m.arg(0)]),m.ret(0))
    m.handlers[SYM['rdmngr_db_update_reinit_state'][0]]=lambda:(trace.append(['reinit']),m.ret(-1 if fault=='reinit' else 0))
    m.handlers[SYM['apmngr_checksum_update'][0]]=lambda:(trace.append(['checksum',m.arg(1)]),m.ret(-1 if fault=='checksum' else 0))
    sent=[]
    def send():
        n=len(sent)+1;sent.append(n);trace.append(['send',n]);m.ret(-1 if fault==f'send{n}' else 0)
    m.handlers[SYM['rdmngr_wtp_pkt_send'][0]]=send
    m.handlers[0x6270b4]=lambda:(trace.append(['linked']),m.ret(0))
    # Explicitly trap every other direct callee, including unexpected parser,
    # multi-band, FP and one-shot paths. No unknown function defaults to success.
    for at in m.calls:
        if not any(p<=at<p+n for p,n in m.ranges):
            def trap(at=at):raise AssertionError(('unreviewed RF JCS callee',hex(at)))
            m.handlers.setdefault(at,trap)
    execute(m,NAME,0x100000,0x101000)
    sends=[x for x in trace if x[0]=='send']
    assert len(sends)==(0 if fault in ('reinit','checksum') else 1 if fault=='send1' else 2),trace
    callbacks=[x[1] for x in trace if x[0]=='callback' and x[1] in (0,1)]
    assert callbacks==([] if fault in ('reinit','checksum','send1') else [0] if fault=='send2' else [0,1]),trace
    return dict(fault=fault,trace=trace)


def main():
    path,digest=IMAGES['v4'];elf=ELF32BE(ROOT/path,digest)
    rows=[scenario(elf,fault) for fault in ('none','reinit','checksum','send1','send2')]
    anchor=dict(name=NAME,address=hex(SYM[NAME][0]),size=SYM[NAME][1],sha256=hashlib.sha256(elf.read(*SYM[NAME])).hexdigest())
    print(json.dumps(dict(scope=__doc__,binary_sha256=digest,anchors=[anchor],rows=rows),indent=2))

if __name__=='__main__':main()
