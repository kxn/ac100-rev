#!/usr/bin/env python3
"""Execute native V4 rate projection and full radio packet rate getters.

The original rate DB -> MD5 projection, position table, radio packet builder,
all reached rate getters and native byte copy execute. AP/model/capabilities,
locks, packet services, power lookup and terminal assembly are substitutes.
No socket, driver, controller process or firmware threads are started.
"""
import hashlib
import json
from pathlib import Path
from capstone import Cs, CS_ARCH_MIPS, CS_MODE_MIPS32, CS_MODE_BIG_ENDIAN
from audit_four_round_paths import IMAGES
from audit_hdap_paths import SYM, vm, execute
from audit_mesh_paths import arg
from audit_mobility_firmware import ELF32BE

ROOT = Path(__file__).resolve().parents[1]
OBJECTS = {f[3]:int(f[0],16) for l in (ROOT/'firmware/usr/sbin/uac_symbol_obj').read_text().splitlines() if len(f:=l.split())==4}


def functions(elf):
    names={'rdmngr_packet_create','transfer_rate_db_to_rate_md5','rate_position_get','_rdmngr_db_priv_ap_rate_set'}
    by_addr={at:name for name,(at,size) in SYM.items()}
    cs=Cs(CS_ARCH_MIPS,CS_MODE_MIPS32|CS_MODE_BIG_ENDIAN)
    while True:
        before=set(names)
        for name in before:
            at,size=SYM[name]
            for ins in cs.disasm(elf.read(at,size),at):
                if ins.mnemonic in ('jal','j','b'):
                    child=by_addr.get(int(ins.op_str,16),'')
                    if child.startswith(('rate_db_','rrc_')):names.add(child)
        if before==names:return sorted(names)


def fixtures():
    default={'enabled':True,'aps':[],'groups':[],
             '11a':{'basic_mbps':[6,12,24],'supported_mbps':[9,18,36,48,54],'multicast_mbps':-1},
             '11b':{'basic_mbps':[1,2],'supported_mbps':[5.5,11],'multicast_mbps':-1},
             '11g':{'basic_mbps':[1,2,5.5,11],'supported_mbps':[6,9,12,18,24,36,48,54],'multicast_mbps':-1},
             '11n':{'basic':-1,'supported':23,'multicast':-1},
             '11ac':{'basic':-1,'supported':11,'multicast':-1},
             '11ax':{'basic':-1,'supported':23,'multicast':-1}}
    rows=[default]
    for i in range(12):
        p=json.loads(json.dumps(default))
        for family,allowed in [('11a',[6,9,12,18,24,36,48,54]),('11b',[1,2,5.5,11]),('11g',[1,2,5.5,6,9,11,12,18,24,36,48,54])]:
            rotated=allowed[i%len(allowed):]+allowed[:i%len(allowed)]
            p[family]={'basic_mbps':rotated[:1+i%2],'supported_mbps':rotated[1+i%2:],'multicast_mbps':rotated[i%len(rotated)] if i%3 else -1}
        for family,limit in [('11n',31),('11ac',11),('11ax',23)]:
            p[family]={'basic':-1 if i%3==0 else i%limit,'supported':(i*3)%limit,'multicast':-1 if i%2==0 else i%limit}
        rows.append(p)
    return rows


def raw_database(p):
    b=bytearray(0x1b4)
    for family,start in [('11a',4),('11b',0x88),('11g',0x10c)]:
        for key,offset in [('basic_mbps',start),('supported_mbps',start+64)]:
            for i,value in enumerate(p[family][key]):b[offset+i*4:offset+i*4+4]=int(value*2).to_bytes(4,'big')
        value=p[family]['multicast_mbps'];value=-1 if value<0 else int(value*2)
        b[start+128:start+132]=(value&0xffffffff).to_bytes(4,'big')
    for family,start in [('11n',400),('11ac',412),('11ax',424)]:
        for i,key in enumerate(('basic','supported','multicast')):b[start+i*4:start+i*4+4]=(p[family][key]&0xffffffff).to_bytes(4,'big')
    return bytes(b)


def run(elf,names,policy,band,ac,ax,multicast=None,cap43=False):
    m=vm(elf,names + (['rdmngr_set_multi_rate'] if multicast is not None else []))
    # Original data used by the rate position table and packet builder.
    for kind,offset,va,_,size,_,_,_ in elf.segments:
        if kind==1:
            start=max(va,0x680000)
            if start<va+size:m.u.mem_write(start,elf.read(start,va+size-start))
    for at in m.calls - m.handlers.keys():
        if not any(a<=at<a+n for a,n in m.ranges):
            def unexpected(at=at):raise AssertionError(('unreviewed rate callee',hex(at)))
            m.handlers[at]=unexpected
    m.word(OBJECTS['rate_cfg'],0x110000);m.u.mem_write(0x110000,raw_database(policy))
    if multicast is not None:execute(m,'rdmngr_set_multi_rate',*multicast)
    execute(m,'transfer_rate_db_to_rate_md5',0x110000,0x111000) # void function
    digest_record=bytes(m.u.mem_read(0x111000,72))
    core,operation=0x100000,0x101000
    m.u.mem_write(core,bytes(72));m.word(core,0x11);m.u.mem_write(core+4,bytes([band]));m.u.mem_write(core+5,bytes([6 if band==0 else 7]));m.u.mem_write(operation+2,b'\x01')
    def lookup():m.u.mem_write(m.arg(1),bytes(728));m.word(m.arg(1)+0xc,1);m.word(m.arg(1)+0x254,(1<<11) if cap43 else 0);m.ret(0)
    m.handlers[SYM['apmngr_db_entry_get_by_id'][0]]=lookup
    m.handlers[SYM['rdmngr_db_generate_ap_id'][0]]=lambda:m.ret(1)
    def model():m.u.mem_write(arg(m,3),bytes(0x114));m.word(arg(m,3)+4,int(ac));m.ret(0)
    m.handlers[SYM['apdb_get_radio_by_id'][0]]=model
    m.handlers[SYM['apdb_support_11ac_by_id'][0]]=lambda:m.ret(int(ac))
    m.handlers[SYM['apdb_get_radio_extend_capability'][0]]=lambda:(m.u.mem_write(arg(m,4),bytes(16)),m.ret(0))
    m.handlers[SYM['apmngr_db_capacity_support'][0]]=lambda:m.ret(int(m.arg(2)==70 and ax))
    m.handlers[SYM['rdmngr_db_get_pwr_by_level'][0]]=lambda:m.ret(20)
    m.handlers[SYM['rdmngr_ele_set_adm_state'][0]]=lambda:m.ret(0)
    m.handlers[SYM['rdmngr_profile_get_max_wlan_per_rd'][0]]=lambda:m.ret(8)
    m.handlers[SYM['cw_parsed_pkt_create'][0]]=lambda:m.ret(0x120000)
    m.handlers[0x51ad88]=lambda:m.ret(0)
    m.handlers[SYM['cw_parsed_pkt_destroy'][0]]=lambda:m.ret(0)
    m.handlers[SYM['capwap_packet_assemble'][0]]=lambda:m.ret(0)
    m.handlers[SYM['capwap_parsed_packet_dump'][0]]=lambda:m.ret(0)
    m.handlers[SYM['rdmngr_pkt_dump'][0]]=lambda:m.ret(0)
    m.handlers[SYM['rdmngr_pkt_dump_one'][0]]=lambda:m.ret(0)
    m.word(0x7598ec,0x140000);m.u.mem_write(0x1417a4,b'CN \0')
    rows=[]
    def add():
        if m.arg(1)==0x25:
            typ=arg(m,4)
            if typ in (0xa,0x2b,0xa0):rows.append([typ,bytes(m.u.mem_read(arg(m,5),55 if typ==0xa else 4)).hex()])
        m.ret(0)
    m.handlers[SYM['cw_service_msg_add'][0]]=add
    result=execute(m,'rdmngr_packet_create',core,operation,0x121000)
    assert result==0 and len(rows)==1+int(band==1 and ac)+int(ax),(result,rows)
    out=dict(policy=policy,band=band,ac=ac,ax=ax,native_rate_record=digest_record.hex(),wire=rows)
    if multicast is not None:
        out.update(multicast=list(multicast),cap43=cap43)
        assert bytes(m.u.mem_read(0x110000,0x1b4))==raw_database(policy), 'packet cache mutated rate_cfg'
    return out


def main():
    path,digest=IMAGES['v4'];elf=ELF32BE(ROOT/path,digest);names=functions(elf)
    rows=[run(elf,names,p,band,ac,ax) for p in fixtures() for band,ac,ax in [(0,False,False),(1,False,False),(1,True,False),(1,True,True)]]
    anchors=[dict(name=n,address=hex(SYM[n][0]),size=SYM[n][1],sha256=hashlib.sha256(elf.read(*SYM[n])).hexdigest()) for n in names]
    print(json.dumps(dict(scope=__doc__,binary_sha256=digest,anchors=anchors,rows=rows),indent=2))


if __name__=='__main__':main()
