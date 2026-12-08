#!/usr/bin/env python3
"""Execute V4 proxy master gate, startup DB, JSON producer and TDCP worker.

The master/proxy/set/get/request-wrapper/TDCP enqueue/send-task/packet sender
and a5 serializer execute original instructions. AP/AC capacity/DB, JSON-C,
libc/allocator/locks, intrusive queue plumbing, element append/assembly and
primitive byte writers are explicit substitutes. The send task processes one
job and stops at its next idle wait; no real thread is created. Its current
recipient selection occurs after the master callback, with explicit cap75
receiver input. No AP, socket, ACK or firmware main executes.
"""
import hashlib
import json
from unicorn.mips_const import UC_MIPS_REG_A3,UC_MIPS_REG_SP,UC_MIPS_REG_PC
from audit_management_services import setup,ROOT,IMAGES,SYM,ELF32BE
from audit_native_config_checksum import OBJECTS

NAMES=['apmngr_multilink_switch_to_master','apmngr_proxy_url_info_pkt_send',
       'apmngr_suy_proxy_info_set','apmngr_suy_proxy_info_get',
       'tdcp_send_request_to_ap_by_id','tdcp_send_to_ap','tdcpSendTask','_tdcp_send_pkt_to_ap',
       'cw_priv_two_way_passthrough_general_info_request_assemble']


def scenario(elf,cap76,cap84,platform84,recipient=True,failure=False):
    m,captured,queries,wire=setup(elf,True,False,extra=NAMES)
    for kind,_,va,_,size,_,_,_ in elf.segments:
        if kind==1:
            start=max(va,0x680000);end=min(va+size,0x750000)
            if start<end:m.u.mem_write(start,elf.read(start,end-start))
    objects={};counter=[0];queues={};worker_queries=[];a5=[];root=OBJECTS['g_tdcp_to_ap_list']
    def cstring(ptr):
        out=bytearray()
        while (c:=m.u.mem_read(ptr+len(out),1)[0]):out.append(c)
        return out.decode()
    def alloc():
        counter[0]+=1;m.ret(0x150000+counter[0]*0x2000)
    def new(value):
        ptr=0x120000+len(objects)*32;objects[ptr]=value;m.ret(ptr)
    def entry():
        ptr=m.arg(1);m.u.mem_write(ptr,bytes(728));m.u.mem_write(ptr+16,b'\0\1')
        m.word(ptr+0x258,(1<<20 if cap84 else 0)|(1<<12 if cap76 else 0)|(1<<11));m.ret(0)
    def address():
        sp=m.u.reg_read(UC_MIPS_REG_SP);cap=m.word(sp+24)
        if cap==75:
            worker_queries.append([m.word(sp+16),cap]);count=int(recipient)
        else:count=0
        m.word(m.arg(1)+8,count);m.ret(0)
    m.handlers[SYM['apmngr_db_entry_get_by_id'][0]]=entry
    m.handlers[SYM['apmngr_db_get_addr_by_capacity'][0]]=address
    m.handlers[SYM['apmngr_is_support_capacity'][0]]=lambda:m.ret(int(platform84))
    m.handlers[SYM['is_target_debug_ap'][0]]=lambda:m.ret(0)
    m.handlers[0x406dd0]=lambda:m.ret(0)
    for n in ('apmngr_pkt_config_update_request_pkt_send','apmngr_lag_config_edit','apmngr_region_code_send','remove_standby_ap'):
        m.handlers[SYM[n][0]]=lambda:m.ret(0)
    m.handlers[SYM['apmngr_db_telnet_enable_get'][0]]=lambda:(m.word(m.arg(0),1),m.ret(0))
    m.handlers[SYM['apmngr_db_telnet_port_get'][0]]=lambda:(m.u.mem_write(m.arg(0),(23).to_bytes(2,'big')),m.ret(0))
    m.handlers[0x408450]=alloc;m.handlers[0x407df0]=lambda:m.ret(0)
    m.handlers[0x407b90]=lambda:m.ret(len(cstring(m.arg(0))))
    m.handlers[0x407920]=lambda:(m.u.mem_write(m.arg(0),cstring(m.arg(1)).encode()[:m.arg(2)].ljust(m.arg(2),b'\0')),m.ret(m.arg(0)))
    def snprintf():
        assert cstring(m.arg(2))=='%d'
        value=str(m.u.reg_read(UC_MIPS_REG_A3)).encode();m.u.mem_write(m.arg(0),(value+b'\0')[:m.arg(1)]);m.ret(len(value))
    m.handlers[0x4077b0]=snprintf
    m.handlers[0x4071e0]=lambda:new({})
    m.handlers[0x4070b0]=lambda:new(cstring(m.arg(0)))
    def add_json():objects[m.arg(0)][cstring(m.arg(1))]=objects[m.arg(2)];m.ret(0)
    m.handlers[0x4075e0]=add_json
    bodies=[]
    def stringify():
        value=objects[m.arg(0)];bodies.append(value)
        m.u.mem_write(0x145000,json.dumps(value,separators=(',',':')).encode()+b'\0');m.ret(0x145000)
    m.handlers[0x407400]=stringify
    m.handlers[0x407cc0]=lambda:m.ret(0)
    m.handlers[0x51ad88]=lambda:(queues.__setitem__(m.arg(0),[]),m.ret(0))
    def insert():queues.setdefault(m.arg(0),[]).append(m.arg(1));m.ret(0)
    def splice():queues[m.arg(0)]=queues.get(m.arg(1),[]);queues[m.arg(1)]=[];m.ret(0)
    def remove():
        for q in queues.values():
            if m.arg(0) in q:q.remove(m.arg(0));break
        m.ret(0)
    m.handlers[0x4086b0]=insert;m.handlers[0x4082c0]=splice;m.handlers[0x408500]=remove
    m.handlers[0x4081b0]=lambda:m.ret(next(iter(queues.get(m.arg(0),[])),0))
    for at in (0x4082d0,0x407f30,0x4084b0):m.handlers[at]=lambda:m.ret(0)
    m.handlers[0x4086c0]=lambda:m.u.emu_stop()
    old_add=m.handlers[SYM['cw_service_msg_add'][0]]
    def add():
        sp=m.u.reg_read(UC_MIPS_REG_SP)
        if m.word(sp+16)!=0xa5:return old_add()
        ptr=m.word(sp+20);head=bytes(m.u.mem_read(ptr,12));data=bytes(m.u.mem_read(m.word(ptr+12),m.word(ptr+8)))
        a5.append((head,data));m.ret(0)
    m.handlers[SYM['cw_service_msg_add'][0]]=add
    m.handlers[SYM['serv_packet_send'][0]]=lambda:m.ret(-1 if failure else 0)
    m.u.mem_write(0x140000,b'/proxy/audit\0');m.u.mem_write(0x141000,b'http\0')
    m.u.reg_write(UC_MIPS_REG_A3,0x140000);m.word(0x1f0010,0x141000)
    assert m.run(SYM['apmngr_suy_proxy_info_set'][0],1,1025,11080)==0
    queues[root]=[]
    assert m.run(SYM['apmngr_multilink_switch_to_master'][0],1)==0
    eligible=cap76 and not(platform84 and cap84)
    expected={'method':'do','cloud_status':{'notify_proxy_url_info':{'proxy_protocol':'http','proxy_url_port':'11080','proxy_url_uri':'/proxy/audit'}}}
    assert bodies==([expected] if eligible else []),bodies
    assert len(queues[root])==int(eligible)
    values=[]
    if eligible:
        # It is the original worker which decodes the enqueued job, selects
        # cap75 and calls the original packet sender before reaching idle.
        m.u.reg_write(UC_MIPS_REG_SP,0x1f0000)
        m.u.emu_start(SYM['tdcpSendTask'][0],0x1ffff0,count=20000)
        assert m.u.reg_read(UC_MIPS_REG_PC)==0x4086c0
        assert worker_queries==[[0x15f0000,75]],worker_queries
        assert len(a5)==int(recipient)
        for head,data in a5:
            assert head[:8]==bytes([0,1,0,0,0,0,0,0]),head.hex()
            assert json.loads(data)==expected
            # The C payload's data pointer is restored after its fixed fields.
            m.u.mem_write(0x114000,head);m.u.mem_write(0x142000,data);m.word(0x11400c,0x142000)
            m.word(0x116010,0x114000);m.u.mem_write(0x11600e,(12+len(data)).to_bytes(2,'big'));m.u.mem_write(0x115004,b'\0\0');wire.clear()
            assert m.run(SYM[NAMES[-1]][0],0x115000,0x116000)==0
            values.append(wire.hex())
    return dict(cap76=cap76,cap84=cap84,platform84=platform84,recipient=recipient,submission_failed=failure,bodies=bodies,wire=values)


def main():
    path,digest=IMAGES['v4'];elf=ELF32BE(ROOT/path,digest)
    rows=[scenario(elf,a,b,c)for a in(False,True)for b in(False,True)for c in(False,True)]
    rows += [scenario(elf,True,False,False,p,f) for p in(False,True)for f in(False,True)]
    anchors=[dict(name=n,address=hex(SYM[n][0]),size=SYM[n][1],sha256=hashlib.sha256(elf.read(*SYM[n])).hexdigest())for n in NAMES]
    print(json.dumps(dict(scope=__doc__,binary_sha256=digest,anchors=anchors,rows=rows),indent=2))


if __name__=='__main__':main()
