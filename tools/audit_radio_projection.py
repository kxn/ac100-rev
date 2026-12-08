#!/usr/bin/env python3
"""Execute V4 RF SQLite restore and capture its checksum-relevant bytes.

The original row callback owns field parsing, null sentinels and record writes.
SQLite row enumeration, atoi/strcmp/memory, AP lookup, profile sizing/indexing
and allocation are explicit substitutes. No SQLite engine or live AP runs.
"""
import hashlib
import json
from pathlib import Path
from unicorn.mips_const import UC_MIPS_REG_A3
from audit_four_round_paths import IMAGES
from audit_hdap_paths import SYM, vm, execute
from audit_mobility_firmware import ELF32BE

ROOT=Path(__file__).resolve().parents[1]


def restore(elf,columns,kick=True):
    m=vm(elf,['rdmngr_db_sqlite_cb'])
    for kind,offset,va,_,size,_,_,_ in elf.segments:
        if kind==1:
            # The literal "null" is at0x67b354, below the old partial
            # rodata cutoff. Load every original segment so strcmp never
            # compares against an accidentally zero-filled constant.
            start=va
            if start<va+size:m.u.mem_write(start,elf.read(start,va+size-start))
    table,record,values,names=0x100000,0x101000,0x102000,0x103000
    m.word(table,1);m.word(table+4,record);m.u.mem_write(record,bytes([0x55])*84)
    for i,(key,value) in enumerate(columns.items()):
        kp,vp=0x110000+i*256,0x120000+i*256
        m.u.mem_write(kp,key.encode()+b'\0');m.word(names+i*4,kp)
        m.word(values+i*4,0 if value is None else vp)
        if value is not None:m.u.mem_write(vp,value.encode()+b'\0')
    def text(at):return bytes(m.u.mem_read(at,256)).split(b'\0',1)[0]
    assert text(0x67b354)==b'null', 'Original AX null literal is missing from the VM'
    m.handlers[0x407d10]=lambda:m.ret((text(m.arg(0))>text(m.arg(1)))-(text(m.arg(0))<text(m.arg(1))))
    m.handlers[0x4076d0]=lambda:m.ret(int(text(m.arg(0)) or b'0'))
    m.handlers[SYM['apmngr_db_entry_get_by_id'][0]]=lambda:m.ret(0)
    m.handlers[SYM['rdmngr_db_generate_rd_idx_by_rd_id'][0]]=lambda:m.ret(0)
    for name,value in [('apmngr_db_get_ap_max',16),('apmngr_db_get_template_max',4),('apmngr_db_get_sensor_max',2)]:m.handlers[SYM[name][0]]=lambda value=value:m.ret(value)
    m.word(0x7cc65c,8);m.word(0x7cc660,int(kick))
    for at in m.calls-m.handlers.keys():
        if not any(a<=at<a+n for a,n in m.ranges):
            def unexpected(at=at):raise AssertionError(('unreviewed RF restore callee',hex(at)))
            m.handlers[at]=unexpected
    m.u.reg_write(UC_MIPS_REG_A3,names)
    result=execute(m,'rdmngr_db_sqlite_cb',table,len(columns),values)
    return dict(columns=columns,kick_support=kick,result=result,record=bytes(m.u.mem_read(record,84)).hex())


def fixtures():
    rows=[]
    for i in range(16):
        on=lambda bit:'on' if i&(1<<bit) else 'off'
        band=i%2
        c=dict(rf_id='17',rf_name='ignored',freq_band=str(band),mode=str(9 if band else 6),bandwidth=str(0 if i%3 else 2),channel=str(-1 if i%4==0 else 149 if band else 6),power_level=str(1+i%10),max_usr=str(64+i*8),antenna='0',frag_thr=str(512+i*50),bcn_intvl=str(100+i*10),manage_frame_rate=str(12 if band else 11),rts_thr=str(600+i*30),dtim_prd=str(1+i%3),wmm='on',brd_probe=on(1),short_gi=on(0),rssi_restrict=on(0),rssi_restrict_val=str(-70+i),rssi_kick=on(1),rssi_kick_val=str(-80+i),airtime=on(2),rf_chnl_dcs=str(i%3),rf_chnl_reselect='on',rf_online_switch=on(3),rf_check_circle=str(3+i),rf_chnl_occup_threshold=str(20+i),rf_chnl_tolerance=str(10+i),chErrFrameRatio=str(50+i),reject_enable=on(2),reject_limit=str(-60+i),reject_diff=str(4+i%5),downlink_mumimo=on(0),uplink_mumimo=on(1),downlink_ofdma=on(2),uplink_ofdma=on(3),twt=on(0),gi_mode=str(i%4-1),enable_6g=on(1),enable_6g_psc=on(2),rf_state=on(0))
        rows.append(c)
    return rows


def main():
    path,digest=IMAGES['v4'];elf=ELF32BE(ROOT/path,digest)
    rows=[restore(elf,c,kick) for c in fixtures() for kick in (False,True)]
    extra=[];base=fixtures()[1]
    for channel in ('-1','65535','0','6','149'):
        c=dict(base,channel=channel);extra.append(dict(kind='channel',**restore(elf,c)))
    for key in ['rf_chnl_reselect','chErrFrameRatio']:
        for value in ['0','1','on','77',None]:
            c=dict(base);c[key]=value;extra.append(dict(kind='ignored_or_null',changed=key,**restore(elf,c)))
    for key in ['downlink_mumimo','uplink_mumimo','downlink_ofdma','uplink_ofdma','twt','enable_6g','enable_6g_psc']:
        for value in ['null','on','off',None]:
            c=dict(base);c[key]=value;extra.append(dict(kind='ax_sentinel',changed=key,**restore(elf,c)))
    for key in ['rf_state','wmm','brd_probe','short_gi','rssi_restrict','rssi_kick','airtime','rf_online_switch','reject_enable']:
        for value in ['on','off','1','true']:
            c=dict(base);c[key]=value;extra.append(dict(kind='text_boolean',changed=key,**restore(elf,c)))
    anchors=[dict(name=n,address=hex(SYM[n][0]),size=SYM[n][1],sha256=hashlib.sha256(elf.read(*SYM[n])).hexdigest()) for n in ['rdmngr_db_sqlite_cb','rdmngr_db_sqlite_rd_cfg_update','rdmngr_db_init_comPara','rdmngr_db_init_11ax_feature','rdmngr_db_check_11ax_feature']]
    assert all(r['result']==0 for r in rows)
    for r in extra:
        assert r['result']==int(any(v is None for v in r['columns'].values()))
    print(json.dumps(dict(scope=__doc__,binary_sha256=digest,anchors=anchors,rows=rows,edge_rows=extra),indent=2))


if __name__=='__main__':main()
