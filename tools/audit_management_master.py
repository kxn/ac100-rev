#!/usr/bin/env python3
"""Execute original management master/base and echo event bodies offline.

V4 master coordinator, base sender/element producer, timer helper, LAG sender
and creator execute original instructions. DB/CAP/address/list/libc helpers,
allocation, append/assembly, final packet submission, AP-log/LAG-edit/telnet/
region/proxy coordinator entries and timer enqueue are explicit substitutes.
LAG sender is also executed independently, including its ignored send failure.
V4/V6 setup, timer manager event and echo setter execute with memcpy/log stubs.
Captured values are inputs to element serialization, not on-AP execution. No
threads, real queues, sockets, ACKs or firmware main run. Unknown callees trap.
"""
import hashlib
import json
from unicorn.mips_const import UC_MIPS_REG_SP, UC_MIPS_REG_A1, UC_MIPS_REG_A3
from audit_four_round_paths import IMAGES, Machine
from audit_hdap_paths import SYM
from audit_mobility_firmware import ELF32BE
from audit_rate_projection import ROOT

NAMES = ['apmngr_multilink_switch_to_master', 'apmngr_pkt_config_update_request_pkt_send',
         '_apmngr_pkt_element_encap', '_apmngr_pkt_set_arg_timer',
         'apmngr_pkt_lag_config_update_pkt_send', '_apmngr_pkt_lag_config_update_pkt_create']
TIMERS = ['cw_fsm_ac_setup', 'cw_ac_data_manager_timer_event_process', 'cw_fsm_ac_echo_interval_set']


def trap_unknown(m):
    for at in m.calls - m.handlers.keys():
        if any(a <= at < a+n for a,n in m.ranges): continue
        def trap(at=at): raise AssertionError(('unreviewed management callee', hex(at)))
        m.handlers[at] = trap


def master(elf, fault, role, account=False, optional=False, edit=False, web_password="audit-password"):
    m = Machine(elf, [SYM[n] for n in NAMES]+[SYM['apmngr_encrypt_alg_md5_v2']])
    m.u.mem_write(0x6d0000,elf.read(0x6d0000,0x10000))
    trace, elements = [], []

    def entry():
        out = m.arg(1)
        m.u.mem_write(out, bytes(728))
        m.u.mem_write(out+16, b'\0\1')
        m.word(out+20, role)
        m.u.mem_write(out+0xe8, b'\x13\0\0\x1e') # echo19, keep30
        m.word(out+0xec, 3600); m.word(out+0xf0, 1)
        m.u.mem_write(out+0x132,b'audit-user\0');m.u.mem_write(out+0x173,web_password.encode()+b'\0')
        m.u.mem_write(out+0xf4,b'legacy-user\0');m.u.mem_write(out+0x114,b'legacy-password\0')
        if account:m.word(out+0x258,0x8000)
        if optional:
            m.word(out+0x250,0x1000);m.word(out+0x254,0x400)
            m.word(out+0x258,m.word(out+0x258)|0x2000|0x200)
            m.u.mem_write(out+0x128,(100).to_bytes(2,'big'))
            m.word(out+0x124,1)
            m.u.mem_write(out+0x130,b'\1\1');m.u.mem_write(out+0x1b4,b'\1')
        m.ret(0)

    def add():
        typ = m.arg(1)
        sp = m.u.reg_read(UC_MIPS_REG_SP)
        kind = m.word(sp+16) if typ==0x25 else typ
        data = m.word(sp+20) if typ==0x25 else m.arg(2)
        if kind==0xa9:
            head=bytes(m.u.mem_read(data,4))
            value=head+bytes(m.u.mem_read(m.word(data+4),head[2]))+bytes(m.u.mem_read(m.word(data+8),head[3]))
        else:
            size = {5:8,0x3c:24,0xc:2,0x17:4,0x30:4,0x3d:128,0x44:4,0x6f:4,0xa7:4,0xa4:4}[kind]
            value=bytes(m.u.mem_read(data,size))
        elements.append(dict(type=typ,kind=kind,value=value.hex()))
        m.ret(0)

    def submit():
        trace.append('config')
        m.ret(-1 if fault=='config' else 0)

    def timer():
        assert m.arg(1)==1 and m.arg(2)==19
        trace.append('echo_interval')
        m.ret(-1 if fault=='echo_interval' else 0)

    def stage(name):
        def called():
            trace.append(name); m.ret(-1 if fault==name else 0)
        return called

    m.handlers[0x4073c0] = lambda: (m.u.mem_write(m.arg(0), bytes(m.arg(2))), m.ret(m.arg(0)))
    def string(ptr):
        out=bytearray()
        while (c:=m.u.mem_read(ptr+len(out),1)[0])!=0:out.append(c)
        return bytes(out)
    m.handlers[0x407b90]=lambda:m.ret(len(string(m.arg(0))))
    m.handlers[0x407920]=lambda:(m.u.mem_write(m.arg(0),string(m.arg(1))[:m.arg(2)].ljust(m.arg(2),b'\0')),m.ret(m.arg(0)))
    def snprintf():
        assert string(m.arg(2))==b'%c'
        char=m.u.reg_read(UC_MIPS_REG_A3)&255
        if m.arg(1)>0:m.u.mem_write(m.arg(0),(bytes([char])+b'\0')[:m.arg(1)])
        m.ret(1)
    m.handlers[0x4077b0]=snprintf
    m.handlers[0x408450]=lambda:m.ret(0x150000)
    m.handlers[0x407df0]=lambda:m.ret(0)
    for at in (0x51ad88,0x408190): m.handlers[at] = lambda:m.ret(0)
    m.handlers[SYM['apmngr_db_entry_get_by_id'][0]] = entry
    m.handlers[SYM['apmngr_db_get_addr_by_capacity'][0]] = lambda:(m.word(m.arg(1)+8,1),m.ret(0))
    m.handlers[SYM['apdb_get_ext_wire_phy_by_id'][0]] = lambda:(m.word(m.arg(2),int(optional)),m.ret(0))
    m.handlers[SYM['apmngr_db_get_echo_timeout'][0]] = lambda:m.ret(9)
    for n in ('serv_wtp_address_arg_init','serv_wtp_address_arg_destroy','serv_wtp_address_arg_add',
              'cw_parsed_pkt_destroy','cw_pkt_buf_destroy','capwap_packet_assemble','apmngr_is_support_capacity'):
        m.handlers[SYM[n][0]] = lambda:m.ret(0)
    m.handlers[SYM['cw_pkt_buf_create'][0]] = lambda:m.ret(0x110000)
    m.handlers[SYM['cw_parsed_pkt_create'][0]] = lambda:m.ret(0x111000)
    m.handlers[SYM['cw_service_msg_add'][0]] = add
    m.handlers[SYM['serv_packet_send'][0]] = submit
    m.handlers[SYM['serv_timer_set'][0]] = timer
    for n,label in [('apmngr_pkt_aplog_config_pkt_send','log'),('apmngr_lag_config_edit','lag'),
                    ('apmngr_pkt_telnet_config_pkt_send','telnet'),('apmngr_region_code_send','region'),
                    ('remove_standby_ap','remove_standby')]:m.handlers[SYM[n][0]]=stage(label)
    trap_unknown(m)
    if edit:
        m.u.reg_write(UC_MIPS_REG_A1,0x140000);entry()
        result=m.run(SYM['apmngr_pkt_config_update_request_pkt_send'][0],0x140000,1)
        expected=[] if role==5 else ['config']+([] if fault=='config' else ['echo_interval'])
        assert trace==expected,(trace,result,elements)
        assert result==(0xffffffff if fault in ('config','echo_interval') and role!=5 else 0)
        assert [e['kind'] for e in elements]==([] if role==5 else [5,0x3c,0xc,0x17]+([0x30] if optional else [])+[0x3d]+([0x44,0x6f,0xa7] if optional else [])+([0xa9] if account else [])+([0xa4] if optional else [])),elements
        return dict(role=role,fault=fault,result=result,trace=trace,elements=elements,account_capability=account,edit_flag=1,web_password=web_password)
    result = m.run(SYM[NAMES[0]][0],1)
    expected = ([] if role==5 else ['config','echo_interval']) + ['log','lag','telnet','region','remove_standby']
    effective_fault = fault if fault in expected else 'none'
    if effective_fault!='none':expected=expected[:expected.index(fault)+1]
    assert trace==expected and result==(0xffffffff if effective_fault!='none' else 0),(role,fault,trace,result)
    assert [e['kind'] for e in elements] == ([] if role==5 else [5,0x3c,0xc,0x17]+([0x30,0x44,0x6f,0xa7] if optional else [])+([0xa9] if account else [])+([0xa4] if optional else [])),elements
    return dict(role=role,fault=fault,result=result,trace=trace,elements=elements,account_capability=account)


def echo_event(elf, sym, version, interval):
    m = Machine(elf,[sym[n] for n in TIMERS])
    memcpy, log = (0x407230,0x406dd0) if version=='v4' else (0x8b92e0,0x8ba020)
    m.handlers[memcpy] = lambda:(m.u.mem_write(m.arg(0),bytes(m.u.mem_read(m.arg(1),m.arg(2)))),m.ret(m.arg(0)))
    m.handlers[log] = lambda:m.ret(0)
    trap_unknown(m)
    session,basic,event=0x100000,0x101000,0x102000
    assert m.run(sym[TIMERS[0]][0],session)==0
    limit=m.word(session+0xcc)
    assert limit==5,limit
    m.word(session+0xc,basic);m.word(session+0xc8,4);m.word(session+0xd0,30)
    m.word(event,1);m.word(event+4,interval)
    before=bytes(m.u.mem_read(session,0x200))
    m.run(sym[TIMERS[1]][0],session,event)
    expected=bytearray(before);expected[0xd0:0xd4]=interval.to_bytes(4,'big')
    assert bytes(m.u.mem_read(session,0x200))==expected
    return dict(version=version,interval=interval,miss_limit=limit,missed_before=4,missed_after=m.word(session+0xc8),only_session_interval_changed=True)


def lag(elf, send_failure, ports):
    m=Machine(elf,[SYM[n] for n in NAMES[-2:]])
    captured=[]
    def clone():
        data=elf.read(m.arg(0),m.arg(1)) if m.arg(0)>=0x400000 else bytes(m.u.mem_read(m.arg(0),m.arg(1)))
        m.u.mem_write(0x112000,data);m.ret(0x112000)
    def add():
        sp=m.u.reg_read(UC_MIPS_REG_SP);ptr=m.word(sp+20)
        assert m.word(sp+16)==0xa3
        head=bytes(m.u.mem_read(ptr,3));data=bytes(m.u.mem_read(m.word(ptr+4),head[2]))
        captured.append((head+data).hex());m.ret(0)
    for n in ('serv_wtp_address_arg_init','serv_wtp_address_arg_destroy','cw_pkt_buf_destroy','cw_parsed_pkt_destroy','capwap_packet_assemble'):
        m.handlers[SYM[n][0]]=lambda:m.ret(0)
    m.handlers[SYM['cw_protocol_clone'][0]]=clone
    m.handlers[SYM['apmngr_db_get_addr_by_capacity'][0]]=lambda:(m.word(m.arg(1)+8,1),m.ret(0))
    m.handlers[SYM['cw_pkt_buf_create'][0]]=lambda:m.ret(0x110000)
    m.handlers[SYM['cw_parsed_pkt_create'][0]]=lambda:m.ret(0x111000)
    m.handlers[SYM['cw_service_msg_add'][0]]=add
    m.handlers[SYM['serv_packet_send'][0]]=lambda:m.ret(-1 if send_failure else 0)
    for at in (0x51ad88,0x407df0):m.handlers[at]=lambda:m.ret(0)
    trap_unknown(m)
    m.u.mem_write(0x113000,bytes(ports))
    # Machine.run initializes only a0..a2; initialize a3 and its stack args.
    m.u.reg_write(UC_MIPS_REG_A3,len(ports));m.word(0x1f0000+16,0x113000)
    result=m.run(SYM[NAMES[-2]][0],1,int(bool(ports)),1)
    assert result==0 and captured==[(bytes([int(bool(ports)),1,len(ports) or 1])+bytes(ports or [48])).hex()],(result,captured)
    return dict(send_failure=send_failure,ports=ports,result=result,values=captured)


def main():
    path,digest=IMAGES['v4'];elf=ELF32BE(ROOT/path,digest)
    rows=[master(elf,fault,role) for role in (0,5) for fault in ('none','config','echo_interval','log','lag','telnet','region')]
    timers=[];anchors=[]
    for version in ('v4','v6'):
        path,digest2=IMAGES[version];image=ELF32BE(ROOT/path,digest2)
        sym=SYM if version=='v4' else {f[3]:(int(f[0],16),int(f[1],16)) for line in (ROOT/'.local/ac100/rootfs/usr/sbin/uac_symbol_fun').read_text().splitlines() if len(f:=line.split())==4}
        timers += [echo_event(image,sym,version,i) for i in (0,19,37)]
        for n in TIMERS:
            at,size=sym[n];anchors.append(dict(version=version,binary_sha256=digest2,name=n,address=hex(at),size=size,sha256=hashlib.sha256(image.read(at,size)).hexdigest()))
    anchors += [dict(version='v4',binary_sha256=digest,name=n,address=hex(SYM[n][0]),size=SYM[n][1],sha256=hashlib.sha256(elf.read(*SYM[n])).hexdigest()) for n in NAMES+['apmngr_encrypt_alg_md5_v2']]
    print(json.dumps(dict(scope=__doc__,binary_sha256=digest,anchors=anchors,rows=rows,timers=timers,account=[master(elf,'none',0,cap) for cap in (False,True)],lag=[lag(elf,f,p) for f in (False,True) for p in ([],[1,2],[103,104])]),indent=2))


if __name__=='__main__':main()
