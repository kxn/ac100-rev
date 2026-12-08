#!/usr/bin/env python3
"""Execute original V4 region editor, RF coordinator and RRST region leaves.

The editor owns write/linkage/address/send/child/checksum order. Its RF linkage
is separately executed with DB, model leaves, RF sender and callback substitutes.
RRST leaves execute on explicit raw model rows. No whole service, SQL daemon,
driver, AP or network runs. Cross-module callback dispatch is not proved here.
"""
import hashlib
import itertools
import json
from pathlib import Path
from unicorn.mips_const import UC_MIPS_REG_A0, UC_MIPS_REG_A1, UC_MIPS_REG_A2, UC_MIPS_REG_A3, UC_MIPS_REG_RA, UC_MIPS_REG_SP, UC_MIPS_REG_PC, UC_MIPS_REG_V0
from audit_four_round_paths import IMAGES
from audit_hdap_paths import SYM,vm
from audit_mobility_firmware import ELF32BE

ROOT=Path(__file__).resolve().parents[1]
EDITOR='apmngr_set_ap_cur_using_region_code'
RF='rdmngr_rf_region_code_linkage'
LEAF='apmngr_get_linkage_chnl_bwMode'
WIDE='apmngr_get_linkage_support_160m'

def execute(m,name,*args):
    for at in m.handlers:
        if not any(p<=at<p+n for p,n in m.ranges):
            m.u.mem_write(at,bytes.fromhex('03e0000800000000'));m.calls.add(at)
    for reg,value in zip((UC_MIPS_REG_A0,UC_MIPS_REG_A1,UC_MIPS_REG_A2),args):m.u.reg_write(reg,value)
    m.u.reg_write(UC_MIPS_REG_RA,0x1ffff0);m.u.reg_write(UC_MIPS_REG_SP,0x1f0000)
    # The original recursive editor copies whole AP entries byte by byte.
    m.u.emu_start(SYM[name][0],0x1ffff0,count=200000)
    assert m.u.reg_read(UC_MIPS_REG_PC)==0x1ffff0,(name,hex(m.u.reg_read(UC_MIPS_REG_PC)))
    return m.u.reg_read(UC_MIPS_REG_V0)

def arg(m,i):
    return m.arg(i) if i<3 else m.u.reg_read(UC_MIPS_REG_A3) if i==3 else m.word(m.u.reg_read(UC_MIPS_REG_SP)+i*4)

def fixture(elf,names):
    m=vm(elf,names)
    for kind,_,va,_,size,_,_,_ in elf.segments:
        if kind==1:m.u.mem_write(va,elf.read(va,size))
    return m

def trap(m):
    for at in m.calls:
        if not any(p<=at<p+n for p,n in m.ranges):
            def fail(at=at):raise AssertionError(('unreviewed region callee',hex(at)))
            m.handlers.setdefault(at,fail)

def leaves(elf):
    result=[]
    for region,channel in itertools.product((0,7,8,255),(0,36,149,-1)):
        m=fixture(elf,[LEAF,WIDE]);model,rows=0x140000,0x141000
        def entry():
            out=m.arg(1);m.u.mem_write(out,bytes(728));m.word(out+0x40,1);m.ret(0)
        def lookup():m.word(m.arg(2)+0x164,model);m.ret(0)
        m.word(model+4,2);m.word(model+0x34,rows)
        for i,(reg,ch,radio,bw) in enumerate(((7,36,1,1),(8,149,3,32))):
            at=rows+i*0x1fc;m.word(at+4,1);m.u.mem_write(at+8,b'\1');m.u.mem_write(at+9+reg,b'\1')
            m.u.mem_write(at+0x32,ch.to_bytes(2,'big'));m.u.mem_write(at+0x98,bytes([radio,bw]))
        m.handlers[SYM['apmngr_db_entry_get_by_id'][0]]=entry
        m.handlers[SYM['apdb_hwver_exist_by_id'][0]]=lambda:m.ret(1)
        m.handlers[SYM['apdb_get_ap_by_id'][0]]=lookup
        m.handlers[SYM['rdmngr_db_generate_rd_id'][0]]=lambda:m.ret((m.arg(0)<<4)|m.arg(1))
        trap(m)
        for radio in (1,3):
            m.u.reg_write(UC_MIPS_REG_A3,channel&0xffffffff);m.word(0x1f0000+16,0x142000);m.word(0x1f0000+20,0x142010)
            status=execute(m,LEAF,1,16+radio,region)
            ch=int.from_bytes(m.u.mem_read(0x142000,2),'big',signed=True);bw=m.u.mem_read(0x142010,1)[0]
            result.append(dict(region=region,channel=channel,radio=radio,result=status,next_channel=ch,next_bandwidth=bw,support160=execute(m,WIDE,1,region)==0))
    return result

def rf(elf,fault):
    m=fixture(elf,[RF]);trace=[];rows={17:bytearray(84),18:bytearray(84)}
    for rid,row in rows.items():row[:4]=rid.to_bytes(4,'big');row[8]=1;row[10]=3;row[12:14]=(36).to_bytes(2,'big');row[72]=1
    def entry():m.u.mem_write(m.arg(1),bytes(728));m.word(m.arg(1)+0x40,1);m.ret(0)
    def read():
        rid=m.arg(0);trace.append(['get',rid]);m.u.mem_write(m.arg(1),bytes(rows[rid]));m.ret(0)
    def leaf():
        rid=m.arg(1);m.u.mem_write(arg(m,4),(36 if rid==17 else 149).to_bytes(2,'big'));m.u.mem_write(arg(m,5),b'\2');m.ret(0)
    def reinit():trace.append(['reinit',m.arg(0)]);m.ret(-1 if fault=='reinit' else 0)
    sends=0
    def send():
        nonlocal sends
        sends+=1;rid=m.word(m.arg(1));trace.append(['send',rid,sends]);m.ret(-1 if fault==f'send{sends}' else 0)
    def update():
        rid=m.arg(0);rows[rid][12:14]=(m.arg(1)&0xffff).to_bytes(2,'big');rows[rid][10]=arg(m,2);trace.append(['rf_db',rid,m.arg(1),arg(m,2)]);m.ret(0)
    for name,handler in {
        'apmngr_db_entry_get_by_id':entry,'rdmngr_db_get_ap_radio_cnt':lambda:m.ret(2),
        'rdmngr_db_generate_rd_id':lambda:m.ret(16+m.arg(1)),'rdmngr_db_rd_entry_get':read,
        LEAF:leaf,'rdmngr_db_update_reinit_state':reinit,'rdmngr_wtp_pkt_send':send,
        'rdmngr_db_generate_ap_id':lambda:m.ret(1),'rdmngr_callback_proc':lambda:(trace.append(['event',m.arg(0),m.arg(1)]),m.ret(0)),
        'rdmngr_db_rd_entry_region_code_linkage':update,WIDE:lambda:m.ret(0),
        'apdb_set_supprt_160m_to_radio':lambda:(trace.append(['support160',arg(m,2),arg(m,3),arg(m,4)]),m.ret(0)),
    }.items():m.handlers[SYM[name][0]]=handler
    trap(m);status=execute(m,RF,1,7)
    assert status==0,(fault,trace,status)
    return dict(fault=fault,result=status,trace=trace)

def editor(elf,fault,role=1):
    m=fixture(elf,[EDITOR]);trace=[];regions={1:3,2:3,3:3,4:3}
    def entry():
        apid,out=m.arg(0),m.arg(1);m.u.mem_write(out,bytes(728));m.u.mem_write(out+16,apid.to_bytes(2,'big'));m.word(out+20,role if apid==1 else 4)
        m.word(out+0x40,apid);m.word(out+0x258,2 if apid!=4 else 0);m.u.mem_write(out+0x2d1,bytes([regions[apid]]));m.ret(0)
    def write():regions[m.arg(1)]=m.arg(0);trace.append(['region_db',m.arg(1),m.arg(0)]);m.ret(-1 if fault=='sql' else 0)
    def address():
        apid,out=m.arg(0),m.arg(1);assert arg(m,4)==0xffffffff and arg(m,5)==1 and arg(m,6)==65
        m.word(out,apid);trace.append(['addresses',apid]);m.ret(-1 if fault=='address' and apid==1 else 0)
    def send():
        apid=m.word(m.arg(0));trace.append(['region_send',apid,m.arg(1)]);m.ret(-1 if fault==f'send{apid}' else 0)
    def children():
        m.word(m.arg(1),3);m.u.mem_write(0x143000,b'\0\2\0\3\0\4');m.ret(0x143000)
    def support():m.ret(int(m.word(m.u.reg_read(UC_MIPS_REG_SP)+0x40)!=3))
    def checksum():trace.append(['checksum',int.from_bytes(m.u.mem_read(m.arg(0)+16,2),'big')]);m.ret(-1 if fault=='checksum' else 0)
    for name,handler in {
        'serv_wtp_address_arg_init':lambda:m.ret(0),'serv_wtp_address_arg_destroy':lambda:m.ret(0),
        'apmngr_db_entry_get_by_id':entry,'apmngr_db_set_cur_using_region_code':write,
        RF:lambda:(trace.append(['linkage',m.arg(0),m.arg(1)]),m.ret(-1 if fault=='linkage' else 0)),
        'apmngr_db_get_addr_by_capacity':address,'apmngr_pkt_region_code_pkt_send':send,
        'mesh_db_child_list_get_by_cap_id':children,'is_support_region_code':support,
        'apmngr_checksum_update':checksum,'apmngr_db_timer_md5_send_interval_default_get':lambda:m.ret(5),
        'apmngr_entry_timer_start':lambda:(trace.append(['timer',m.arg(0),m.arg(1),m.arg(2)]),m.ret(-1 if fault=='timer' else 0)),
    }.items():m.handlers[SYM[name][0]]=handler
    trap(m);status=execute(m,EDITOR,1,3 if fault=='unchanged' else 7)
    return dict(fault=fault,role=role,result=status,regions=regions,trace=trace)

def model160(elf,kind,enabled):
    name='apdb_set_supprt_160m_to_radio';m=fixture(elf,[name]);model,radios,alternate=0x150000,0x151000,0x152000
    m.word(model+0x10,2 if kind=='short' else 3);m.word(model+0x28,radios)
    target=radios+2*0x114;m.word(target,1 if kind in ('direct','short') else 0)
    if kind=='alternate':m.word(target+0x110,alternate);m.word(alternate,1)
    m.handlers[SYM['apdb_get_model_by_id'][0]]=lambda:(m.word(m.arg(2),model),m.ret(0))
    trap(m);m.u.reg_write(UC_MIPS_REG_A3,1);m.word(0x1f0000+16,int(enabled))
    status=execute(m,name,1,0x153000,3)
    value=m.word((alternate if kind=='alternate' else target)+12)
    assert status==(0 if kind in ('direct','alternate') else 0xffffffff) and value==int(enabled and kind in ('direct','alternate'))
    return dict(kind=kind,enabled=enabled,result=status,value=value)

def common_write(elf,kind):
    name='rdmngr_db_rd_entry_region_code_linkage';m=fixture(elf,[name])
    slots,row=0x155000,0x156000
    before=bytes(range(84));m.u.mem_write(row,before)
    m.word(0x7cc65c,1);m.word(0x7cc650,slots);m.word(slots+4,0 if kind=='missing' else row)
    for n in ('apmngr_db_get_ap_max','apmngr_db_get_template_max','apmngr_db_get_sensor_max'):
        m.handlers[SYM[n][0]]=lambda:m.ret(1)
    m.handlers[SYM['rdmngr_db_generate_rd_idx_by_rd_id'][0]]=lambda:m.ret(-1 if kind=='invalid' else 0)
    trap(m);channel=-1 if kind=='auto' else 149;bw=2
    status=execute(m,name,17,channel,bw)
    after=bytes(m.u.mem_read(row,84));changed=[i for i,(a,b) in enumerate(zip(before,after)) if a!=b]
    assert status==(0 if kind in ('auto','fixed') else 0xffffffff)
    assert changed==([10,12,13] if kind in ('auto','fixed') else []),(kind,changed)
    return dict(kind=kind,result=status,changed_offsets=changed,after=after.hex(),sql_notifications=0)

def main():
    path,digest=IMAGES['v4'];elf=ELF32BE(ROOT/path,digest)
    names=[EDITOR,RF,LEAF,WIDE,'rdmngr_db_rd_entry_region_code_linkage','_mesh_db_foreach_add_child','apdb_set_supprt_160m_to_radio',
           'apmngr_ap_edit_region_code','apmngr_db_set_cur_using_region_code','rdmngr_rf_state_set',
           'rdmngr_db_rd_status_update','rdmngr_db_sqlite_rd_status_update','mesh_cb_for_rd_op',
           '_mesh_cb_child_rd_op','mesh_db_init','_uac_wserv_add_cb']
    anchors=[dict(name=n,address=hex(SYM[n][0]),size=SYM[n][1],sha256=hashlib.sha256(elf.read(*SYM[n])).hexdigest()) for n in names]
    print(json.dumps(dict(scope=__doc__,binary_sha256=digest,anchors=anchors,leaves=leaves(elf),rf=[rf(elf,f) for f in ('none','reinit','send1','send2')],editor=[editor(elf,f) for f in ('none','unchanged','sql','linkage','address','send1','send2','checksum','timer')]+[editor(elf,'none',4)],model160=[model160(elf,k,e) for k,e in (('direct',False),('direct',True),('alternate',True),('missing',True),('short',True))],common_write=[common_write(elf,k) for k in ('auto','fixed','missing','invalid')]),indent=2))

if __name__=='__main__':main()
