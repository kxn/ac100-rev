#!/usr/bin/env python3
"""Execute the native normal user-defined continuation block at 0x58b720.

The selected block starts with an already response-requiring packet count;
original allocation coordination, event type3/producer writes, the real PLT
trampoline and real linked-list init/tail insertion execute. Allocator and
memset are explicit terminal substitutes. An existing control node must stay
before the type3 continuation in the resulting native linked list. The saved frame and root/producer references
are synthetic. This does not execute a full executor entry, ACK, event loop,
transport or driver. Full ADD/cursor execution is recorded independently.
"""
import hashlib
import json
from pathlib import Path
from unicorn.mips_const import UC_MIPS_REG_S2, UC_MIPS_REG_S6, UC_MIPS_REG_T9
from audit_four_round_paths import IMAGES
from audit_hdap_paths import SYM, vm, execute
from audit_mobility_firmware import ELF32BE

ROOT=Path(__file__).resolve().parents[1]
NAME='cw_ac_data_manager_user_packet_event_process'
LIST_NAMES=['uac_list_init','uac_list_insert_last','uac_list_size']

def scenario(elf,count):
    m=vm(elf,[NAME]+LIST_NAMES)
    # PLT stub 4086b0 really jumps to uac_list_insert_last@51b02c.
    m.ranges.append((0x4086b0,16))
    m.u.mem_write(0x4086b0,elf.read(0x4086b0,16))
    for at in m.calls:
        if not any(a<=at<a+n for a,n in m.ranges):
            def trap(at=at):raise AssertionError(f'unselected external {at:#x}')
            m.handlers.setdefault(at,trap)
    event,producer,root=0x110000,0x120000,0x130000
    control=0x140000
    def alloc():
        assert m.arg(0)==24
        m.ret(event)
    m.handlers[0x408450]=alloc
    for at in m.handlers:
        if not any(a<=at<a+n for a,n in m.ranges):m.u.mem_write(at,bytes.fromhex('03e0000800000000'));m.calls.add(at)
    m.u.reg_write(UC_MIPS_REG_T9,SYM['uac_list_init'][0])
    execute(m,'uac_list_init',root)
    m.u.mem_write(control+12,b'\2')
    m.u.reg_write(UC_MIPS_REG_T9,SYM['uac_list_insert_last'][0])
    execute(m,'uac_list_insert_last',root,control)
    m.word(0x1f0000+0xa8,count)
    m.word(0x1f0000+0xe4,0x1ffff0)
    m.u.reg_write(UC_MIPS_REG_S2,producer)
    m.u.reg_write(UC_MIPS_REG_S6,root)
    m.run(0x58b720)
    order=[]
    node=m.word(root)
    while node!=root:
        order.append(dict(type=m.u.mem_read(node+12,1)[0],producer=m.word(node+20)))
        node=m.word(node)
        assert len(order)<4
    m.u.reg_write(UC_MIPS_REG_T9,SYM['uac_list_size'][0])
    assert execute(m,'uac_list_size',root)==2
    assert order==[dict(type=2,producer=0),dict(type=3,producer=producer)],order
    return dict(response_requiring_count=count,root_queue=hex(root),order=order)


def main():
    path,digest=IMAGES['v4'];elf=ELF32BE(ROOT/path,digest)
    address,size=SYM[NAME]
    print(json.dumps(dict(scope=__doc__,binary_sha256=digest,anchor=dict(name=NAME,address=hex(address),size=size,sha256=hashlib.sha256(elf.read(address,size)).hexdigest()),list_anchors=[dict(name=n,address=hex(SYM[n][0]),size=SYM[n][1],sha256=hashlib.sha256(elf.read(*SYM[n])).hexdigest())for n in LIST_NAMES],block_start='0x58b720',rows=[scenario(elf,n)for n in (1,3,16)]),indent=2))

if __name__=='__main__':main()
