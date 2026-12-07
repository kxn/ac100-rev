#!/usr/bin/env python3
"""Execute V4 WLAN creation inheritance, firm routing and automatic binding.

Original MIPS owns the row copy, RF mask/count/role gates and slot selection.
Indexes, capacity/model queries, hashes, allocators, notifications and callback
bodies are synthetic. No SQLite engine, driver, socket or firmware service runs.
"""
import hashlib
import json
from pathlib import Path
from unicorn.mips_const import UC_MIPS_REG_A3
from audit_hdap_paths import SYM,execute,vm
from audit_mesh_paths import arg
from audit_four_round_paths import IMAGES
from audit_mobility_firmware import ELF32BE

ROOT=Path(__file__).resolve().parents[1]


def setup_rows(m,count=4):
    table,services,parent,child=0x110000,0x120000,0x130000,0x131000
    m.word(0x7cbf04,table);m.word(0x7cbefc,services)
    for idx,ptr in ((1,parent),(2,child)):
        m.u.mem_write(table+idx*12,b'\1\1');m.word(table+idx*12+8,ptr)
    for name,value in [('apmngr_db_get_ap_max',16),('apmngr_db_get_template_max',4),('apmngr_db_get_sensor_max',2),('rdmngr_profile_get_max_rd_per_ap',4),('rdmngr_profile_get_max_wlan_per_rd',count)]:
        m.handlers[SYM[name][0]]=lambda value=value:m.ret(value)
    m.handlers[SYM['rdmngr_db_generate_rd_idx_by_rd_id'][0]]=lambda:m.ret(1 if m.arg(0)==0x11 else 2)
    return table,services,parent,child


def inheritance(elf):
    rows=[]
    for count in (1,4,16):
        for fault in ('none','parent_unused','child_unused','malloc','hash','vlan'):
            m=vm(elf,['wserv_db_rd_inherit']);table,services,parent,child=setup_rows(m,count)
            source=b''.join(bytes([1 if i%2==0 else 0,i+1])+(i//2).to_bytes(2,'big')+(20+i).to_bytes(2,'big') for i in range(count))
            m.u.mem_write(parent,source);m.u.mem_write(child,bytes([0x55])*len(source))
            if fault=='parent_unused':m.u.mem_write(table+12,b'\0')
            if fault=='child_unused':m.u.mem_write(table+24,b'\0')
            m.handlers[SYM['wserv_malloc'][0]]=lambda:m.ret(0 if fault=='malloc' else 0x140000)
            inserts=[]
            def insert():
                at=m.arg(1);inserts.append([m.word(at),m.u.mem_read(at+4,1)[0]]);m.ret(-1 if fault=='hash' else 0)
            m.handlers[0x408380]=insert
            vlans=[]
            m.handlers[SYM['_wserv_db_vlan_ap_hash_op'][0]]=lambda:(vlans.append([arg(m,n) for n in range(4)]),m.ret(-1 if fault=='vlan' else 0))
            result=execute(m,'wserv_db_rd_inherit',0x11,0x21)
            copied=fault not in ('parent_unused','child_unused')
            assert bytes(m.u.mem_read(child,len(source)))==(source if copied else bytes([0x55])*len(source))
            assert result==(0 if fault=='none' else 0xffffffff)
            assert inserts==([] if fault in ('parent_unused','child_unused','malloc') else [[0x21,i+1] for i in range(0,count,2)][:1 if fault in ('hash','vlan') else count])
            rows.append(dict(count=count,fault=fault,copied=copied,hash_inserts=inserts,vlan_updates=vlans,result=result))
    return rows


def firm_callbacks(elf):
    rows=[]
    for role in range(9):
        for failure in ('none','model','firm','sync'):
            m=vm(elf,['_uac_wserv_ap_firm_cb']);ap=0x100000
            m.u.mem_write(ap+0x10,b'\0\2');m.u.mem_write(ap+0x18,b'\0\1');m.word(ap+0x14,role)
            m.handlers[SYM['uac_wservice_get_ap_radio_cnt'][0]]=lambda:m.ret(-1 if failure=='model' else 2)
            trace=[]
            m.handlers[SYM['wserv_db_ap_firm'][0]]=lambda:(trace.append(['firm',m.arg(0),m.arg(1)]),m.ret(-1 if failure=='firm' else 0))
            m.handlers[SYM['wserv_db_ap_sync_bind_list'][0]]=lambda:(trace.append(['sync',m.arg(0),m.arg(1)]),m.ret(-1 if failure=='sync' else 0))
            m.handlers[SYM['wserv_db_entry_for_each'][0]]=lambda:(trace.append(['auto',m.arg(0),m.word(m.arg(1)),m.word(m.arg(1)+4)]),m.ret(0))
            result=execute(m,'_uac_wserv_ap_firm_cb',ap)
            expected=[] if failure=='model' else [['firm',2,2]]
            if failure not in ('model','firm'):
                expected += [['sync',1,2]] if role in (4,5,6,8) else [['auto',SYM['_wserv_db_entry_auto_bind'][0],ap,0]]
            assert trace==expected and result==(0xffffffff if failure in ('model','firm') else 0),(role,failure,trace,result)
            rows.append(dict(role=role,failure=failure,trace=trace,result=result))
    return rows


def auto_masks(elf):
    rows=[]
    for bands in ([0,1],[0,1,1],[0,0,1],[2,0,1],[0,2,1]):
        for mask in (1,256,257,513):
            for enabled in (0,1):
                for full in (False,True):
                    m=vm(elf,['_wserv_db_entry_auto_bind']);service,ap,ctx=0x100000,0x101000,0x102000
                    m.word(service+0x11f,1);m.word(service+0x11b,enabled);m.word(service+0x80,3)
                    m.u.mem_write(service+0x123,(200).to_bytes(2,'big')+mask.to_bytes(2,'big'));m.word(ctx,ap)
                    m.u.mem_write(ap+0x10,b'\0\2')
                    m.handlers[SYM['uac_wservice_get_ap_radio_cnt'][0]]=lambda:m.ret(len(bands))
                    m.handlers[SYM['rdmngr_db_generate_rd_id'][0]]=lambda:m.ret((m.arg(0)<<4)|m.arg(1))
                    m.handlers[SYM['rdmngr_db_get_rd_freq_band'][0]]=lambda:m.ret(bands[(m.arg(0)&15)-1])
                    m.handlers[SYM['rdmngr_db_rd_entry_max_ssid_get'][0]]=lambda:m.ret(4)
                    m.handlers[SYM['wserv_db_rd_wlan_binded_other_num'][0]]=lambda:m.ret(4 if full else 3)
                    binds=[]
                    m.handlers[SYM['wserv_db_rd_bind'][0]]=lambda:(binds.append([arg(m,n) for n in range(4)]),m.ret(0))
                    m.handlers[SYM['wserv_db_wlanid_get_by_wservid'][0]]=lambda:m.ret(2)
                    m.handlers[SYM['wserv_sqlite_notify'][0]]=lambda:m.ret(0)
                    result=execute(m,'_wserv_db_entry_auto_bind',service,ctx)
                    counters={0:0,1:0};bit=1;selected=[]
                    for i,band in enumerate(bands):
                        if band==0:bit=1<<counters[0];counters[0]+=1
                        if band==1:bit=1<<(8+counters[1]);counters[1]+=1
                        if mask&bit:selected.append(i+1)
                    expected=[] if full else [[0x20+i,3,200,0] for i in selected]
                    assert binds==expected and result==0,(bands,mask,enabled,full,binds)
                    rows.append(dict(bands=bands,mask=mask,enabled=enabled,full=full,selected=selected,binds=binds,result=result))
    return rows


def bind_slots(elf):
    objects={s[3]:int(s[0],16) for line in (ROOT/'firmware/usr/sbin/uac_symbol_obj').read_text().splitlines() if len(s:=line.split())==4}
    rows=[]
    for scenario in ('empty','gap','same','vlan_change','full','service_unused','unfirm'):
        m=vm(elf,['wserv_db_rd_bind']);table,services,parent,child=setup_rows(m)
        m.word(objects['l_wserv_profile'],8);m.word(services+3*0x21c+12,0 if scenario=='service_unused' else 1)
        initial=[(-1,0)]*4
        if scenario=='gap':initial=[(0,10),(-1,0),(1,20),(-1,0)]
        if scenario in ('same','vlan_change'):initial=[(-1,0),(-1,0),(3,77),(-1,0)]
        if scenario=='full':initial=[(0,10),(1,20),(2,30),(4,40)]
        for i,(sid,vlan) in enumerate(initial):
            m.u.mem_write(child+i*6,bytes([int(sid>=0),i+1])+(sid&65535).to_bytes(2,'big')+vlan.to_bytes(2,'big'))
        if scenario=='unfirm':m.u.mem_write(table+25,b'\0')
        m.handlers[SYM['wserv_malloc'][0]]=lambda:m.ret(0x140000)
        m.handlers[0x408380]=lambda:m.ret(0)
        m.handlers[0x51ad88]=lambda:m.ret(0)
        for name in ('_wserv_add_wlan_db_info_collect','_wserv_db_vlan_ap_hash_op','_wserv_do_bind_event','_wserv_do_status_event','_wserv_db_do_evt'):
            m.handlers[SYM[name][0]]=lambda:m.ret(0)
        m.u.reg_write(UC_MIPS_REG_A3,0)
        vlan=77 if scenario=='same' else 200
        result=execute(m,'wserv_db_rd_bind',0x21,3,vlan)
        actual=[(int.from_bytes(m.u.mem_read(child+i*6+2,2),'big',signed=True),int.from_bytes(m.u.mem_read(child+i*6+4,2),'big')) for i in range(4)]
        expected=list(initial);idx={'empty':0,'gap':1,'same':2,'vlan_change':2}.get(scenario)
        if idx is not None:expected[idx]=(3,vlan)
        assert actual==expected and result==(0 if idx is not None else 0xffffffff),(scenario,actual,result)
        rows.append(dict(scenario=scenario,initial=initial,service=3,vlan=vlan,result_slots=actual,result=result))
    return rows


def main():
    path,digest=IMAGES['v4'];elf=ELF32BE(ROOT/path,digest)
    names=['wserv_db_rd_inherit','_uac_wserv_ap_firm_cb','_uac_wserv_ap_connect_cb','_wserv_db_entry_auto_bind','wserv_db_rd_bind','wserv_db_ap_connect','wserv_db_ap_firm','_wserv_rd_add','apmngr_ap_firm','wserv_db_entry_for_each','_wserv_sqlite_do_bind','wserv_sqlite_load_rd']
    anchors=[dict(name=n,address=hex(SYM[n][0]),size=SYM[n][1],sha256=hashlib.sha256(elf.read(*SYM[n])).hexdigest()) for n in names]
    print(json.dumps(dict(scope=__doc__,binary_sha256=digest,anchors=anchors,inheritance=inheritance(elf),firm_callbacks=firm_callbacks(elf),auto_masks=auto_masks(elf),bind_slots=bind_slots(elf)),indent=2))


if __name__=='__main__':main()
