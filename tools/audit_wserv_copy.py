#!/usr/bin/env python3
"""Execute bounded V4 WLAN inheritance/copy callbacks and ordinary slot sync.

Original MIPS owns branches, slot comparisons, frequency mapping and call order.
Model/radio lookup, allocation, locks, binding mutation, notifications and child
iteration are explicit synthetic services. No SQLite, firmware service or AP runs.
"""
import hashlib
import json
from pathlib import Path
from unicorn.mips_const import UC_MIPS_REG_A3
from audit_hdap_paths import SYM, execute, vm
from audit_mesh_paths import arg
from audit_four_round_paths import IMAGES
from audit_mobility_firmware import ELF32BE

ROOT = Path(__file__).resolve().parents[1]


def slot(service, vlan, number):
    return bytes([int(service >= 0), number]) + (service & 0xffff).to_bytes(2, 'big') + (vlan & 0xffff).to_bytes(2, 'big')


def ordinary_slots(elf, role5=False):
    rows = []
    for parent in ([(0,10),(1,20),(2,30),(-1,0)], [(0,10),(-1,0),(2,30),(1,20)]):
        for original_old in ([(3,40),(1,20),(2,99),(4,50)], [(0,10),(1,20),(2,30),(4,50)]):
            old = [(0,77),*original_old[1:]] if role5 else original_old
            for src_count,dst_count in ((1,4),(4,2),(2,4),(4,4),(0,4)):
                for enabled in (0,1):
                    m=vm(elf,['wserv_db_rd_entry_sync'])
                    table,services,src,dst=0x110000,0x130000,0x120000,0x121000
                    m.word(0x7cbf04,table);m.word(0x7cbefc,services)
                    m.word(table+12+8,src);m.word(table+24+8,dst)
                    for i,(sid,vlan) in enumerate(parent):m.u.mem_write(src+i*6,slot(sid,vlan,i+1))
                    for i,(sid,vlan) in enumerate(old):m.u.mem_write(dst+i*6,slot(sid,vlan,i+1))
                    for sid in range(5):m.word(services+sid*0x21c+299,enabled if sid==1 else 1)
                    for name,fn in {
                        'rdmngr_db_rd_entry_max_ssid_get':lambda:m.ret(src_count if m.arg(0)==0x11 else dst_count),
                        'rdmngr_db_generate_rd_idx_by_rd_id':lambda:m.ret(1 if m.arg(0)==0x11 else 2),
                        'rdmngr_profile_get_max_wlan_per_rd':lambda:m.ret(4),
                    }.items():m.handlers[SYM[name][0]]=fn
                    m.handlers[0x408450]=lambda:m.ret(0x140000)
                    m.handlers[0x407df0]=lambda:m.ret(0)
                    changes=[]
                    def unbind():
                        sid=m.arg(1)
                        for i in range(dst_count):
                            if int.from_bytes(m.u.mem_read(dst+i*6+2,2),'big')==sid:
                                changes.append(['unbind',i+1,sid]);m.u.mem_write(dst+i*6,slot(-1,0,i+1))
                        m.ret(0)
                    def bind():
                        n,sid,vlan=m.arg(1),m.arg(2),arg(m,3)
                        changes.append(['bind',n,sid,vlan]);m.u.mem_write(dst+(n-1)*6,slot(sid,vlan,n));m.ret(0)
                    m.handlers[SYM['wserv_db_rd_unbind'][0]]=unbind
                    m.handlers[SYM['wserv_db_rd_bind_with_wlan_id'][0]]=bind
                    m.handlers[SYM['wserv_sqlite_notify'][0]]=lambda:m.ret(0)
                    # Alternate-role callees are reviewed but unreachable here.
                    def unbind_slot():
                        n,sid=m.arg(1),m.arg(2)
                        changes.append(['unbind',n,sid]);m.u.mem_write(dst+(n-1)*6,slot(-1,0,n));m.ret(0)
                    m.handlers[SYM['wserv_db_rd_unbind_with_wlan_id'][0]]=unbind_slot
                    m.u.reg_write(UC_MIPS_REG_A3,0)
                    for n in range(4,7):m.word(0x1f0000+n*4,0)
                    if role5:
                        m.word(0x1f0014,0x150000);m.word(0x150000,0);m.word(0x1f0018,1)
                    assert execute(m,'wserv_db_rd_entry_sync',0x11,0x21,int(role5))==0
                    expected=list(old)
                    if role5:
                        suffix=[p for p in parent[:src_count] if p[0]>=0 and p[0]!=0 and (p[0]!=1 or enabled==1)]
                        for i in range(1,dst_count):expected[i]=suffix[i-1] if i-1<len(suffix) else (-1,0)
                    else:
                        for i in range(src_count,dst_count):expected[i]=(-1,0)
                        for i in range(min(src_count,dst_count,4)):
                            sid,vlan=parent[i]
                            if parent[i]==old[i]:continue
                            expected[i]=(sid,vlan) if sid>=0 and (sid!=1 or enabled==1) else (-1,0)
                    actual=[(int.from_bytes(m.u.mem_read(dst+i*6+2,2),'big',signed=True),int.from_bytes(m.u.mem_read(dst+i*6+4,2),'big')) for i in range(4)]
                    assert actual==expected,(parent,old,src_count,dst_count,enabled,actual,expected)
                    rows.append(dict(role5=role5,common=[0] if role5 else [],parent=parent,old=old,parent_capacity=src_count,target_capacity=dst_count,service1_enabled=enabled,result=actual,changes=changes))
    return rows


def callbacks(elf):
    rows=[]
    for count in (0,1,2,3):
        for mask in range(1<<count):
            for fail in (False,True):
                m=vm(elf,['_uac_wserv_ap_inherit'])
                child,parent=0x100000,0x101000
                m.word(child+0x40,123);m.word(parent+0x40,123)
                m.u.mem_write(child+0x10,b'\0\2');m.u.mem_write(parent+0x10,b'\0\1')
                m.handlers[SYM['uac_wservice_get_ap_radio_cnt'][0]]=lambda:m.ret(count)
                m.handlers[SYM['rdmngr_db_generate_rd_id'][0]]=lambda:m.ret((m.arg(0)<<4)|m.arg(1))
                m.handlers[SYM['rdmngr_db_get_rd_status'][0]]=lambda:m.ret(int(bool(mask & (1<<((m.arg(0)&15)-1)))))
                trace=[]
                m.handlers[SYM['wserv_db_rd_inherit'][0]]=lambda:(trace.append([m.arg(0),m.arg(1)]),m.ret(-1 if fail else 0))
                result=execute(m,'_uac_wserv_ap_inherit',child,parent)
                expected=[[0x10+i,0x20+i] for i in range(1,count+1) if mask & (1<<(i-1))]
                if fail:expected=expected[:1]
                assert trace==expected and result==(0xffffffff if fail and expected else 0)
                rows.append(dict(kind='inherit',count=count,enabled_mask=mask,callee_failure=fail,trace=trace,result=result))
    for fail in (False,True):
        m=vm(elf,['_uac_wserv_ap_copy'])
        child,parent=0x100000,0x101000
        m.u.mem_write(child+0x10,b'\0\2');m.u.mem_write(parent+0x10,b'\0\1')
        trace=[]
        m.handlers[SYM['wserv_db_ap_sync_bind_list'][0]]=lambda:(trace.append(['sync',*[arg(m,i) for i in range(6)]]),m.ret(-1 if fail else 0))
        m.handlers[SYM['wserv_db_sync_wlan_to_re'][0]]=lambda:(trace.append(['children',int.from_bytes(m.u.mem_read(m.arg(0),2),'big')]),m.ret(0))
        result=execute(m,'_uac_wserv_ap_copy',child,parent)
        assert trace==([['sync',1,2,0,0,0,0]]+([] if fail else [['children',2]]))
        assert result==(0xffffffff if fail else 0)
        rows.append(dict(kind='copy',callee_failure=fail,trace=trace,result=result))
    return rows


def ap_mapping(elf):
    objects={s[3]:int(s[0],16) for line in (ROOT/'firmware/usr/sbin/uac_symbol_obj').read_text().splitlines() if len(s:=line.split())==4}
    rows=[]
    for source_bands in ([0,1],[0,1,1],[0,0,1],[1]):
        for role in (0,5):
            for common_enabled in (0,1):
                target_bands=[0,1,1,2]
                m=vm(elf,['wserv_db_ap_sync_bind_list'])
                table,services=0x110000,0x120000
                m.word(0x7cbf04,table);m.word(0x7cbefc,services);m.word(objects['l_wserv_profile'],5)
                for sid in range(5):
                    m.word(services+sid*0x21c+12,1)
                    m.word(services+sid*0x21c+0x90,sid)
                    m.word(services+sid*0x21c+299,common_enabled if sid==0 else 1)
                for ap,bands in ((1,source_bands),(2,target_bands)):
                    for i,_ in enumerate(bands):
                        rid=(ap<<4)|i+1;ptr=0x140000+rid*0x100;m.word(table+rid*12+8,ptr)
                        data=[(i+1,20+i),(0,10),(-1,0),(-1,0)] if ap==1 else [(0 if i%2 else 4,77),(4,88),(-1,0),(-1,0)]
                        for n,(sid,vlan) in enumerate(data):m.u.mem_write(ptr+n*6,slot(sid,vlan,n+1))
                def entry():
                    out=m.arg(1);m.u.mem_write(out,bytes(728));m.word(out+0x40,123)
                    m.word(out+0x14,role if m.arg(0)==2 else 0);m.ret(0)
                m.handlers[SYM['apmngr_db_entry_get_by_id'][0]]=entry
                def counts():
                    m.word(m.arg(1),source_bands.count(0));m.word(m.arg(2),source_bands.count(1));m.ret(len(source_bands))
                m.handlers[SYM['rdmngr_db_get_radio_cnt_by_ap_id'][0]]=counts
                m.handlers[SYM['apdb_radio_count_by_id'][0]]=lambda:m.ret(len(target_bands))
                m.handlers[SYM['rdmngr_db_generate_rd_id'][0]]=lambda:m.ret((m.arg(0)<<4)|m.arg(1))
                m.handlers[SYM['rdmngr_db_generate_rd_idx_by_rd_id'][0]]=lambda:m.ret(m.arg(0))
                m.handlers[SYM['rdmngr_db_rd_entry_max_ssid_get'][0]]=lambda:m.ret(4)
                m.handlers[SYM['rdmngr_db_get_rd_freq_band'][0]]=lambda:m.ret(target_bands[(m.arg(0)&15)-1])
                def by_band():
                    candidates=[i+1 for i,b in enumerate(source_bands) if b==m.arg(1)]
                    m.ret(0x10|candidates[m.arg(2)-1])
                m.handlers[SYM['rdmngr_db_get_freq_band_rd_id'][0]]=by_band
                m.handlers[SYM['wserv_db_rd_unbind_with_wlan_id'][0]]=lambda:m.ret(0)
                def bind():
                    rid,n,sid=m.arg(0),m.arg(1),m.arg(2);ptr=0x140000+rid*0x100
                    m.u.mem_write(ptr+(n-1)*6,slot(sid,arg(m,3),n));m.ret(0)
                m.handlers[SYM['wserv_db_rd_bind_with_wlan_id'][0]]=bind
                m.handlers[SYM['wserv_sqlite_notify'][0]]=lambda:m.ret(0)
                calls=[]
                def sync():
                    common=[m.word(arg(m,5)+i*4) for i in range(arg(m,6))]
                    prefix=[(int.from_bytes(m.u.mem_read(0x140000+m.arg(1)*0x100+i*6+2,2),'big',signed=True),int.from_bytes(m.u.mem_read(0x140000+m.arg(1)*0x100+i*6+4,2),'big')) for i in range(len(common))]
                    calls.append(dict(parent=m.arg(0),child=m.arg(1),role5=m.arg(2),common=common,prefix=prefix));m.ret(0)
                m.handlers[SYM['wserv_db_rd_entry_sync'][0]]=sync
                m.u.reg_write(UC_MIPS_REG_A3,0)
                m.word(0x1f0010,0);m.word(0x1f0014,0)
                assert execute(m,'wserv_db_ap_sync_bind_list',1,2,0)==0
                expected=[];ordinals={0:0,1:0}
                for i,band in enumerate(target_bands):
                    candidates=[n+1 for n,b in enumerate(source_bands) if b==band]
                    if band in ordinals:ordinals[band]+=1
                    parent=0xffffffff if not candidates or band not in ordinals else 0x10|candidates[min(ordinals[band],len(candidates))-1]
                    common=(([1] if len(source_bands)==1 else [])+([0] if common_enabled else [])) if role==5 else []
                    prefix=[(sid,77 if n==0 and sid==0 and i%2 else 0) for n,sid in enumerate(common)]
                    expected.append(dict(parent=parent,child=0x21+i,role5=int(role==5),common=common,prefix=prefix))
                assert calls==expected,(source_bands,role,common_enabled,calls,expected)
                rows.append(dict(source_bands=source_bands,target_bands=target_bands,role=role,common_enabled=common_enabled,calls=calls))
    return rows


def main():
    path,digest=IMAGES['v4'];elf=ELF32BE(ROOT/path,digest)
    names=['wserv_db_rd_entry_sync','_uac_wserv_ap_inherit','_uac_wserv_ap_copy','wserv_db_rd_inherit','wserv_db_ap_sync_bind_list','wserv_db_sync_wlan_to_re','_wserv_db_ap_sync','mesh_db_ap_entry_child_foreach_proc','_mesh_db_foreach_add_child']
    anchors=[dict(name=n,address=hex(SYM[n][0]),size=SYM[n][1],sha256=hashlib.sha256(elf.read(*SYM[n])).hexdigest()) for n in names]
    print(json.dumps(dict(scope=__doc__,binary_sha256=digest,anchors=anchors,ordinary_slots=ordinary_slots(elf),role5_slots=ordinary_slots(elf,True),callbacks=callbacks(elf),ap_mapping=ap_mapping(elf)),indent=2))


if __name__=='__main__':main()
