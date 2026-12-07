#!/usr/bin/env python3
"""Execute V4 checksum sender selection and its actual packet/timer callees.

Original MIPS owns cap4 -> cap51 fallback, no-recipient success, message7 /
private41 construction, ACK mode and timer stop/reset ordering. Address lookup,
clock, packet containers/assembly and network send are explicit substitutes.
No actual controller, timer worker, socket or AP runs.
"""
import hashlib
import itertools
import json
from pathlib import Path
from audit_four_round_paths import IMAGES
from audit_hdap_paths import SYM, vm, execute
from audit_mesh_paths import arg
from audit_mobility_firmware import ELF32BE

ROOT = Path(__file__).resolve().parents[1]
NAMES=['apmngr_pkt_checksum_pkt_send_by_id','apmngr_pkt_checksum_pkt_send','_apmngr_ap_entry_timer_send_md5_handler']


def rows(elf):
    output=[]
    checksum=bytes.fromhex('00112233445566778899aabbccddeeff')
    for timer,caps,master,lookup4,lookup51,send_error in itertools.product((False,True),range(4),(False,True),(False,True),(False,True),(False,True)):
        m=vm(elf,NAMES)
        trace=[];at=0x100000;data=0x101000
        m.u.mem_write(at,(3).to_bytes(2,'big')+checksum);m.u.mem_write(data,checksum)
        m.handlers[0x407e70]=lambda:m.ret(12345)
        def initialize():m.u.mem_write(m.arg(0),bytes(16));m.ret(0)
        m.handlers[SYM['serv_wtp_address_arg_init'][0]]=initialize
        def address():
            cap=arg(m,6);assert cap in (4,51)
            trace.append(['lookup',cap]);error=lookup4 if cap==4 else lookup51
            count=bool(master and caps&(1 if cap==4 else 2))
            m.word(m.arg(1)+8,int(count));m.ret(-1 if error else 0)
        m.handlers[SYM['apmngr_db_get_addr_by_capacity'][0]]=address
        m.handlers[SYM['serv_wtp_address_arg_destroy'][0]]=lambda:(trace.append(['destroy_address']),m.ret(0))
        m.handlers[SYM['cw_pkt_buf_create'][0]]=lambda:m.ret(0x120000)
        def parsed():assert m.arg(0)==7;trace.append(['message',7]);m.ret(0x121000)
        m.handlers[SYM['cw_parsed_pkt_create'][0]]=parsed
        m.handlers[0x51ad88]=lambda:m.ret(0)
        def add():
            assert m.arg(1)==0x25 and arg(m,3)==1 and arg(m,4)==0x41
            value=bytes(m.u.mem_read(arg(m,5),16));assert value==checksum
            trace.append(['private',65,value.hex()]);m.ret(0)
        m.handlers[SYM['cw_service_msg_add'][0]]=add
        m.handlers[SYM['capwap_packet_assemble'][0]]=lambda:m.ret(0)
        m.handlers[SYM['cw_parsed_pkt_destroy'][0]]=lambda:m.ret(0)
        m.handlers[SYM['cw_pkt_buf_destroy'][0]]=lambda:m.ret(0)
        m.handlers[SYM['capwap_parsed_packet_dump'][0]]=lambda:m.ret(0)
        def send():trace.append(['send',m.arg(2)]);m.ret(-1 if send_error else 0)
        m.handlers[SYM['serv_packet_send'][0]]=send
        m.handlers[SYM['apmngr_db_ap_entry_timer_stop'][0]]=lambda:(trace.append(['stop_timer',m.arg(0),m.arg(1)]),m.ret(0))
        m.handlers[SYM['apmngr_db_ap_entry_timer_time_set'][0]]=lambda:(trace.append(['reset_timer_time',m.arg(0),m.arg(1),m.arg(2)]),m.ret(0))
        name=NAMES[2] if timer else NAMES[0]
        result=execute(m,name,at if timer else 3,data)
        expected=[['lookup',4]];error=lookup4;have=bool(master and caps&1)
        if not error and not have:
            expected.append(['lookup',51]);error=lookup51;have=bool(master and caps&2)
        if not error and have:expected += [['message',7],['private',65,checksum.hex()],['send',1]]
        expected.append(['destroy_address'])
        if timer:expected += [['stop_timer',3,1],['reset_timer_time',3,1,0]]
        assert trace==expected,(timer,caps,master,lookup4,lookup51,trace,expected)
        if not timer:assert result==(0xffffffff if error or have and send_error else 0)
        output.append(dict(timer=timer,cap4=bool(caps&1),cap51=bool(caps&2),master=master,lookup4_error=lookup4,lookup51_error=lookup51,send_error=send_error,trace=trace,result=result))
    return output


def main():
    path,digest=IMAGES['v4'];elf=ELF32BE(ROOT/path,digest)
    anchors=[dict(name=n,address=hex(SYM[n][0]),size=SYM[n][1],sha256=hashlib.sha256(elf.read(*SYM[n])).hexdigest()) for n in NAMES]
    print(json.dumps(dict(scope=__doc__,binary_sha256=digest,anchors=anchors,rows=rows(elf)),indent=2))


if __name__=='__main__':main()
