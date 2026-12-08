#!/usr/bin/env python3
"""Execute V4 AP-log DB/sender and telnet master sender with original serializers.

DB setters/getters, AP-log sender, telnet wrappers, address conversion and
element serializers execute original code. AP/capability/address lookup,
allocation/libc, packet append/assembly and primitive byte writers are explicit
substitutes. Native structs are captured at append and serialized after the
producer returns. No actual AP, thread, ACK, network or firmware main runs.
"""
import hashlib
import ipaddress
import json
from unicorn.mips_const import UC_MIPS_REG_SP, UC_MIPS_REG_A3
from audit_four_round_paths import IMAGES, Machine
from audit_hdap_paths import SYM
from audit_mobility_firmware import ELF32BE
from audit_native_config_checksum import OBJECTS
from audit_rate_projection import ROOT

NAMES=['apmngr_aplog_config_set','apmngr_aplog_config_get','apmngr_pkt_aplog_config_pkt_send',
       'apmngr_pkt_telnet_config_pkt_send','apmngr_telnet_config_send','apmngr_pkt_telnet_config_send',
       'cw_common_ip_to_protocol_ip','cw_protocol_restore_ip','cw_priv_ap_log_report_para_assemble',
       'cw_priv_telnet_config_assemble']


def setup(elf,recipient,failure,local=True,extra=()):
    m=Machine(elf,[SYM[n] for n in NAMES+list(extra)]);captured=[];queries=[];wire=bytearray()
    def out(data):
        wire.extend(data);m.u.mem_write(0x115004,len(wire).to_bytes(2,'big'));m.ret(len(data))
    def entry():
        m.u.mem_write(m.arg(1),bytes(728));m.u.mem_write(m.arg(1)+0x206,bytes([int(local)]));m.ret(0)
    def addresses():
        sp=m.u.reg_read(UC_MIPS_REG_SP)
        queries.append([m.word(sp+16),m.word(sp+24)])
        m.word(m.arg(1)+8,int(recipient));m.ret(0)
    def add():
        sp=m.u.reg_read(UC_MIPS_REG_SP);kind=m.word(sp+16);data=m.word(sp+20)
        captured.append((kind,bytes(m.u.mem_read(data,28 if kind==0x60 else 4))))
        m.ret(0)
    for n in ('serv_wtp_address_arg_init','serv_wtp_address_arg_destroy','cw_parsed_pkt_destroy','cw_pkt_buf_destroy','capwap_packet_assemble'):
        m.handlers[SYM[n][0]]=lambda:m.ret(0)
    m.handlers[0x4073c0]=lambda:(m.u.mem_write(m.arg(0),bytes(m.arg(2))),m.ret(m.arg(0)))
    m.handlers[0x407230]=lambda:(m.u.mem_write(m.arg(0),bytes(m.u.mem_read(m.arg(1),m.arg(2)))),m.ret(m.arg(0)))
    m.handlers[0x51ad88]=lambda:m.ret(0)
    m.handlers[SYM['apmngr_db_entry_get_by_id'][0]]=entry
    m.handlers[SYM['apmngr_db_get_addr_by_capacity'][0]]=addresses
    m.handlers[SYM['cw_pkt_buf_create'][0]]=lambda:m.ret(0x110000)
    m.handlers[SYM['cw_parsed_pkt_create'][0]]=lambda:m.ret(0x111000)
    m.handlers[SYM['cw_service_msg_add'][0]]=add
    m.handlers[SYM['serv_packet_send'][0]]=lambda:m.ret(-1 if failure else 0)
    m.handlers[SYM['cw_protocol_restore8'][0]]=lambda:out(bytes([m.arg(1)&255]))
    m.handlers[SYM['cw_protocol_restore16'][0]]=lambda:out((m.arg(1)&65535).to_bytes(2,'big'))
    m.handlers[SYM['cw_protocol_restore32'][0]]=lambda:out(m.arg(1).to_bytes(4,'big'))
    m.handlers[SYM['cw_protocol_restore_raw_bytes'][0]]=lambda:out(bytes(m.u.mem_read(m.arg(1),m.arg(2))))
    for at in m.calls-m.handlers.keys():
        if any(a<=at<a+n for a,n in m.ranges):continue
        def trap(at=at):raise AssertionError(('unreviewed management service callee',hex(at)))
        m.handlers[at]=trap
    return m,captured,queries,wire


def serialize(m,kind,raw,wire):
    wire.clear();m.u.mem_write(0x114000,raw);m.word(0x116010,0x114000)
    size=(25 if raw[4]==2 else 13) if kind==0x60 else 3
    m.u.mem_write(0x11600e,size.to_bytes(2,'big'));m.u.mem_write(0x115004,b'\0\0')
    name='cw_priv_ap_log_report_para_assemble' if kind==0x60 else 'cw_priv_telnet_config_assemble'
    assert m.run(SYM[name][0],0x115000,0x116000)==0
    return wire.hex()


def log(elf,enabled,remote,ip,recipient,failure):
    m,captured,queries,wire=setup(elf,recipient,failure)
    addr=ipaddress.ip_address(ip)
    native=bytes([1 if addr.version==4 else 2])+bytes(3)+addr.packed
    # o32 args4..10 are the by-value common IP, interval, and live flag.
    m.u.mem_write(0x1f0010,native.ljust(20,b'\0'))
    m.word(0x1f0024,37);m.word(0x1f0028,0)
    m.u.reg_write(UC_MIPS_REG_A3,6)
    assert m.run(SYM['apmngr_aplog_config_set'][0],int(enabled),2,int(remote))==0
    result=m.run(SYM['apmngr_pkt_aplog_config_pkt_send'][0],1)
    assert result==(0xffffffff if recipient and failure else 0)
    assert queries==[[0x15f0000,29]],queries
    expected_ip=addr if remote else ipaddress.ip_address('0.0.0.0')
    expected=(bytes([int(enabled),2 if enabled else 4,int(remote),6 if remote else 4,1 if expected_ip.version==4 else 2])+expected_ip.packed+(37 if remote else 20).to_bytes(4,'big')).hex()
    values=[serialize(m,k,b,wire) for k,b in captured]
    assert values==([expected] if recipient else []),values
    return dict(enabled=enabled,remote=remote,ip=ip,recipient=recipient,submission_failed=failure,result=result,wire=values)


def telnet(elf,enabled,local,recipient,failure):
    m,captured,queries,wire=setup(elf,recipient,failure,local)
    m.handlers[SYM['apmngr_db_telnet_enable_get'][0]]=lambda:(m.word(m.arg(0),int(enabled)),m.ret(0))
    m.handlers[SYM['apmngr_db_telnet_port_get'][0]]=lambda:(m.u.mem_write(m.arg(0),(2323).to_bytes(2,'big')),m.ret(0))
    result=m.run(SYM['apmngr_pkt_telnet_config_pkt_send'][0],1)
    # The globally disabled branch discards the lower sender result.
    assert result==(0xffffffff if enabled and recipient and failure else 0)
    assert queries==[[0x15f0000,69]],queries
    values=[serialize(m,k,b,wire) for k,b in captured]
    expected=bytes([int(enabled and local)])+(2323).to_bytes(2,'big')
    # With global OFF the lower sender still creates a packet for an empty
    # address set. It does not imply any physical AP received that packet.
    assert values==([expected.hex()] if recipient or not enabled else []),values
    return dict(enabled=enabled,local=local,recipient=recipient,submission_failed=failure,result=result,wire=values)


def main():
    path,digest=IMAGES['v4'];elf=ELF32BE(ROOT/path,digest)
    logs=[log(elf,e,r,ip,p,f) for e in (False,True) for r in (False,True) for ip in ('10.2.3.4','2001:db8::2') for p in (False,True) for f in (False,True)]
    telnets=[telnet(elf,e,l,p,f) for e in (False,True) for l in (False,True) for p in (False,True) for f in (False,True)]
    anchors=[dict(name=n,address=hex(SYM[n][0]),size=SYM[n][1],sha256=hashlib.sha256(elf.read(*SYM[n])).hexdigest())for n in NAMES]
    port=int.from_bytes(elf.read(OBJECTS['g_apmngr_telnet_port'],2),'big')
    assert port==0
    print(json.dumps(dict(scope=__doc__,binary_sha256=digest,anchors=anchors,logs=logs,telnets=telnets,startup_telnet_port_before_restore=port),indent=2))


if __name__=='__main__':main()
