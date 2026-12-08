#!/usr/bin/env python3
"""Execute original V4 base option order and V6 USB registration/master/sender.

V4 reuses the complete original master/base/element bodies and password
encoder. USB executes registration, master callback and packet producer.
USB DB input/status persistence, address selection, allocation, libc and
packet append/assembly/submission are substitutes. Its native TLV structure
is captured, not assembled by the original serializer. No AP or network runs.
"""
import hashlib
import json
from unicorn.mips_const import UC_MIPS_REG_SP
from audit_four_round_paths import IMAGES, Machine
from audit_management_master import master, trap_unknown
from audit_mobility_firmware import ELF32BE
from audit_rate_projection import ROOT

def usb(elf, sym, capability, recipient, enabled, failure):
    names=['apmngr_usb_register_multilink_callbacks','_usb_multilink_callback_usb_wtp_add','apmngr_usb_wtp_packet_send']
    m=Machine(elf,[sym[n] for n in names]);trace=[];packets=[];priority=[]
    def entry():
        out=m.arg(1);m.u.mem_write(out,bytes(984));m.u.mem_write(out+0x10,b'\0\1')
        m.word(out+0x290,0x10 if capability else 0);m.ret(0)
    def add():
        sp=m.u.reg_read(UC_MIPS_REG_SP)
        assert m.word(sp+16)==0xd7
        data=m.word(sp+20);assert bytes(m.u.mem_read(data,2))==b'\0\1'
        tlv=m.word(data+4);head=bytes(m.u.mem_read(tlv,4));assert head==b'\0\2\0\1'
        value=bytes(m.u.mem_read(m.word(tlv+4),1))
        packets.append((b'\0\1'+head+value).hex());trace.append('packet');m.ret(0)
    def addresses():
        sp=m.u.reg_read(UC_MIPS_REG_SP)
        assert m.word(sp+16)==0x15f0000
        trace.append('addresses');m.word(m.arg(1)+8,int(recipient));m.ret(0)
    def config():
        trace.append('config');m.word(m.arg(0),int(enabled));m.ret(0)
    def submit():
        trace.append('submit');m.ret(-1 if failure else 0)
    m.handlers[0x8b9c40]=lambda:(m.u.mem_write(m.arg(0),bytes(m.arg(2))),m.ret(m.arg(0)))
    for n in ['serv_wtp_address_arg_init','serv_wtp_address_arg_destroy','cw_pkt_buf_destroy','cw_parsed_pkt_destroy','capwap_packet_assemble','usb_config_init','usb_config_uninit']:
        m.handlers[sym[n][0]]=lambda:m.ret(0)
    m.handlers[sym['multi_link_reg'][0]]=lambda:(priority.append(m.u.mem_read(m.arg(0)+4,1)[0]),m.ret(0))
    m.handlers[sym['apmngr_usb_db_usb_status_entry_add_or_update'][0]]=lambda:(trace.append('status'),m.ret(0))
    m.handlers[sym['apmngr_usb_db_ap_usb_config_get'][0]]=config
    m.handlers[sym['apmngr_db_entry_get_by_id'][0]]=entry
    m.handlers[sym['apmngr_db_get_addr_by_capacity'][0]]=addresses
    m.handlers[sym['cw_pkt_buf_create'][0]]=lambda:m.ret(0x110000)
    m.handlers[sym['cw_parsed_pkt_create'][0]]=lambda:m.ret(0x111000)
    m.handlers[sym['cw_service_msg_add'][0]]=add
    m.handlers[sym['serv_packet_send'][0]]=submit
    m.handlers[0x59a448]=lambda:m.ret(0)
    trap_unknown(m)
    assert m.run(sym[names[0]][0])==0 and priority==[123]
    result=m.run(sym[names[1]][0],1)
    assert result==(0xffffffff if capability and recipient and failure else 0),(trace,result)
    assert packets==([(b'\0\1\0\2\0\1'+bytes([int(enabled)])).hex()] if capability and recipient else []),packets
    return dict(capability100=capability,recipient=recipient,enabled=enabled,submission_failed=failure,priority=priority[0],result=result,packets=packets,trace=trace)

def main():
    f,d=IMAGES['v4'];v4=ELF32BE(ROOT/f,d)
    base=[master(v4,'none',0,account,True) for account in (False,True)]
    f,d=IMAGES['v6'];v6=ELF32BE(ROOT/f,d)
    sym={f[3]:(int(f[0],16),int(f[1],16)) for line in (ROOT/'.local/ac100/rootfs/usr/sbin/uac_symbol_fun').read_text().splitlines() if len(f:=line.split())==4}
    names=['apmngr_usb_register_multilink_callbacks','_usb_multilink_callback_usb_wtp_add','apmngr_usb_wtp_packet_send']
    anchors=[dict(name=n,address=hex(sym[n][0]),size=sym[n][1],sha256=hashlib.sha256(v6.read(*sym[n])).hexdigest()) for n in names]
    rows=[usb(v6,sym,c,r,e,f) for c in (False,True) for r in (False,True) for e in (False,True) for f in (False,True)]
    print(json.dumps(dict(scope=__doc__,base=base,usb=rows,usb_binary_sha256=d,usb_anchors=anchors),indent=2))

if __name__=='__main__':main()
