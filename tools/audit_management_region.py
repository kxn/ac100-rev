#!/usr/bin/env python3
"""Run original V4 region master coordinator and model-membership routine.

Original instructions select parent roles, perform by-value model checks,
choose the DB write and select the byte passed to the real packet producer.
AP/CAP/model lookup, DB persistence, address filtering and final submission
are explicit substitutes. This does not run the live editor, RF linkage,
SQLite daemon, controller service, callbacks in other modules, ACKs or APs.
"""
import hashlib
import json
from unicorn.mips_const import UC_MIPS_REG_SP
from audit_four_round_paths import IMAGES
from audit_hdap_paths import SYM, vm, execute
from audit_mobility_firmware import ELF32BE
from audit_rate_projection import ROOT

NAMES = ['apmngr_region_code_send', 'is_support_region_code', 'apmngr_pkt_region_code_pkt_send']

def region(elf, role, recipient, parent_cap, supported, missing_parent, failure, write_failure=False):
    m = vm(elf, NAMES)
    trace, packets, writes = [], [], []
    def entry():
        apid, out = m.arg(0), m.arg(1)
        trace.append(['entry', apid])
        if apid == 2 and missing_parent:
            m.ret(-1); return
        m.u.mem_write(out, bytes(728))
        m.u.mem_write(out+0x10, apid.to_bytes(2, 'big'))
        m.word(out+0x14, role if apid==1 else 1)
        m.u.mem_write(out+0x18, (2).to_bytes(2, 'big'))
        m.word(out+0x40, 0x58723401)
        m.u.mem_write(out+0x46, bytes([1, 0]))
        m.word(out+0x258, 2 if apid==1 or parent_cap else 0)
        m.u.mem_write(out+0x2d1, bytes([3 if apid==1 else 7]))
        m.ret(0)
    def addresses():
        sp=m.u.reg_read(UC_MIPS_REG_SP)
        trace.append(['addresses', m.word(sp+16), m.word(sp+24)])
        m.word(m.arg(1)+8, int(recipient)); m.ret(0)
    def model():
        trace.append(['model', m.arg(0)])
        m.word(m.arg(2)+0x164, 0x120000)
        m.u.mem_write(0x120015, bytes([1]))
        m.word(0x120030, 0x121000)
        m.u.mem_write(0x121000, bytes([7 if supported else 8])+bytes(194))
        m.ret(0)
    def write():
        writes.append(m.arg(0)); trace.append(['write', m.arg(1), m.arg(0)]); m.ret(-1 if write_failure else 0)
    def add():
        sp=m.u.reg_read(UC_MIPS_REG_SP)
        assert m.word(sp+16)==0x98
        value=m.u.mem_read(m.word(sp+20),1)[0]
        packets.append(value); trace.append(['packet', value]); m.ret(0)
    m.handlers[SYM['apmngr_db_entry_get_by_id'][0]]=entry
    m.handlers[SYM['apmngr_db_get_addr_by_capacity'][0]]=addresses
    m.handlers[SYM['apdb_hwver_exist_by_id'][0]]=lambda:m.ret(1)
    m.handlers[SYM['apdb_get_ap_by_id'][0]]=model
    m.handlers[SYM['apmngr_db_set_cur_using_region_code'][0]]=write
    for name in ['serv_wtp_address_arg_init','serv_wtp_address_arg_destroy','cw_parsed_pkt_destroy','cw_pkt_buf_destroy','capwap_packet_assemble','capwap_parsed_packet_dump']:
        m.handlers[SYM[name][0]]=lambda:m.ret(0)
    m.handlers[0x51ad88]=lambda:m.ret(0)
    m.handlers[SYM['cw_pkt_buf_create'][0]]=lambda:m.ret(0x110000)
    m.handlers[SYM['cw_parsed_pkt_create'][0]]=lambda:m.ret(0x111000)
    m.handlers[SYM['cw_service_msg_add'][0]]=add
    m.handlers[SYM['serv_packet_send'][0]]=lambda:m.ret(-1 if failure else 0)
    result=execute(m, NAMES[0], 1, 9)
    child=role in (4,5,6,8)
    assert writes==([7 if supported else 0] if recipient and child and parent_cap and not missing_parent else []), writes
    expected=[] if not recipient or child and missing_parent else [3 if child and parent_cap else 9]
    assert packets==expected,(role,packets,expected)
    assert result==(0xffffffff if recipient and (child and missing_parent or failure) else 0),(role,trace,result)
    return dict(role=role,recipient=recipient,parent_capability65=parent_cap,supported=supported,missing_parent=missing_parent,submission_failed=failure,write_failed=write_failure,result=result,writes=writes,packets=packets,trace=trace)

def main():
    path,digest=IMAGES['v4'];elf=ELF32BE(ROOT/path,digest)
    rows=[region(elf,role,p,c,s,False,f) for role in (0,1,4,5,6,7,8) for p in (False,True) for c in (False,True) for s in (False,True) for f in (False,True)]
    rows += [region(elf,r,True,True,True,True,False) for r in (4,5,6,8)]
    rows += [region(elf,r,True,True,True,False,False,True) for r in (4,5,6,8)]
    anchors=[dict(name=n,address=hex(SYM[n][0]),size=SYM[n][1],sha256=hashlib.sha256(elf.read(*SYM[n])).hexdigest()) for n in NAMES]
    print(json.dumps(dict(scope=__doc__,binary_sha256=digest,anchors=anchors,rows=rows),indent=2))

if __name__=='__main__':main()
