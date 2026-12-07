#!/usr/bin/env python3
"""Execute bounded V4 WLAN refresh removal and coordinator ordering.

Original MIPS owns VLAN/frequency decisions, bitmap/count updates and wrapper
call order. Hash/list snapshots, radio lookup, DB mutation, callbacks and SQLite
notification are explicit substitutes. No firmware service, AP or network runs.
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


def removal(elf):
    rows=[]
    for band in (-1,0,1,2):
        for ordinal in (0,1,2):
            for vlan in (20,30):
                for mask in (0,1,256,257):
                    for lookup_error in (False,True):
                        m=vm(elf,['wserv_db_rd_unbind_with_freq_vlan'])
                        node,services,bitmap,count=0x100000,0x110000,0x160000,0x161000
                        m.word(0x7cbefc,services);m.word(services+3*0x21c+0x218,0x150000)
                        m.word(node+0x214,0x11);m.u.mem_write(node+0x218,b'\2')
                        m.handlers[0x51ad88]=lambda:m.ret(0)
                        m.handlers[0x408570]=lambda:m.ret(0) # hash->list snapshot supplied above
                        m.handlers[0x4081b0]=lambda:m.ret(node)
                        m.handlers[0x408680]=lambda:m.ret(0)
                        m.handlers[0x407df0]=lambda:m.ret(0)
                        m.handlers[SYM['rdmngr_db_generate_ap_id'][0]]=lambda:m.ret(1)
                        def freq():
                            m.word(m.arg(1),band&0xffffffff);m.word(m.arg(2),ordinal);m.ret(-1 if lookup_error else 0)
                        m.handlers[SYM['rdmngr_db_get_freq_band_idx'][0]]=freq
                        m.handlers[SYM['wserv_db_rd_get_bind_vlan_by_wlan_id'][0]]=lambda:(m.u.mem_write(m.arg(2),vlan.to_bytes(2,'big')),m.ret(0))
                        removed=[]
                        m.handlers[SYM['wserv_db_rd_unbind'][0]]=lambda:(removed.append([m.arg(0),m.arg(1),m.arg(2)]),m.ret(0))
                        notices=[]
                        m.handlers[SYM['wserv_sqlite_notify'][0]]=lambda:(notices.append([m.arg(0),m.word(m.arg(1)),m.u.mem_read(m.arg(1)+4,1)[0]]),m.ret(0))
                        m.u.reg_write(UC_MIPS_REG_A3,SYM['_uac_wserv_del_cb'][0]);m.word(0x1f0010,bitmap);m.word(0x1f0014,count)
                        result=execute(m,'wserv_db_rd_unbind_with_freq_vlan',3,20,mask)
                        bit=1<<((ordinal-1)&31)
                        if band==1:bit=(bit&255)<<8
                        unbind=not lookup_error and band!=-1 and bool((bit&65535)&~mask or vlan!=20)
                        assert removed==([[0x11,3,SYM['_uac_wserv_del_cb'][0]]] if unbind else [])
                        assert notices==([[3,0x11,2]] if unbind else [])
                        assert m.word(bitmap)==(2 if unbind else 0) and m.word(count)==int(unbind) and result==0
                        rows.append(dict(band=band,ordinal=ordinal,vlan=vlan,default_vlan=20,mask=mask,lookup_error=lookup_error,unbind=unbind,bitmap=m.word(bitmap),count=m.word(count),result=result))
    return rows


def coordinators(elf):
    rows=[]
    for failure in ('none','unbind','roots','children'):
        m=vm(elf,['uac_wservice_refresh_bind_list'])
        trace=[]
        m.handlers[SYM['wserv_db_rd_unbind_with_freq_vlan'][0]]=lambda:(trace.append(['unbind',*[arg(m,i) for i in range(6)]]),m.ret(-1 if failure=='unbind' else 0))
        m.handlers[SYM['apmngr_db_foreach_proc'][0]]=lambda:(trace.append(['roots',m.arg(0),m.arg(1),m.word(m.arg(2))]),m.ret(-1 if failure=='roots' else 0))
        m.handlers[SYM['uac_wservice_sync_all_wlan_to_re'][0]]=lambda:(trace.append(['children']),m.ret(-1 if failure=='children' else 0))
        m.u.reg_write(UC_MIPS_REG_A3,0x160000);m.word(0x1f0010,0x161000)
        result=execute(m,'uac_wservice_refresh_bind_list',3,20,257)
        assert trace==[['unbind',3,20,257,SYM['_uac_wserv_del_cb'][0],0x160000,0x161000],['roots',0xf0000,SYM['_bind_ap_to_wserv'][0],3],['children']]
        assert result==0
        rows.append(dict(kind='refresh',failure=failure,trace=trace,result=result))
    m=vm(elf,['uac_wservice_sync_all_wlan_to_re']);trace=[]
    m.handlers[SYM['apmngr_db_foreach_proc'][0]]=lambda:(trace.append([m.arg(0),m.arg(1),m.arg(2)]),m.ret(0))
    assert execute(m,'uac_wservice_sync_all_wlan_to_re')==0
    assert trace==[[0xe0000,SYM['_uac_wserv_sync_wlan_to_re'][0],0]]
    rows.append(dict(kind='sync_all',trace=trace))
    return rows


def main():
    path,digest=IMAGES['v4'];elf=ELF32BE(ROOT/path,digest)
    names=['wserv_db_rd_unbind_with_freq_vlan','uac_wservice_refresh_bind_list','uac_wservice_sync_all_wlan_to_re','_bind_ap_to_wserv','_uac_wserv_sync_wlan_to_re','rdmngr_db_get_freq_band_idx','_uac_wserv_jcs_modify','_uac_wserv_rd_change','_uac_wserv_ap_cap_change_cb','_uac_wserv_ap_model_update_cb','apmngr_db_foreach_proc_by_group']
    anchors=[dict(name=n,address=hex(SYM[n][0]),size=SYM[n][1],sha256=hashlib.sha256(elf.read(*SYM[n])).hexdigest()) for n in names]
    print(json.dumps(dict(scope=__doc__,binary_sha256=digest,anchors=anchors,removal=removal(elf),coordinators=coordinators(elf)),indent=2))
if __name__=='__main__':main()
