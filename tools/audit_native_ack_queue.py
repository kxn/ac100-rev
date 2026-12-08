#!/usr/bin/env python3
"""Execute V4 response dispatch and the dependent packet/producer wait-list.

Original ac_msg_handle, service manager lookup/dispatch, real list bodies and
PLT stubs execute. Input is an already-parsed synthetic response. A terminal
listener reports the selected result/failure; packet I/O, FSM, clock, timers,
destructors, child routing and the resumed producer body are substitutes.
No parser, real service listener, socket, retry worker or driver executes.
"""
import hashlib
import json
from unicorn.mips_const import UC_MIPS_REG_T9, UC_MIPS_REG_V1
from capstone import Cs, CS_ARCH_MIPS, CS_MODE_MIPS32, CS_MODE_BIG_ENDIAN
from audit_callback_dispatch import ROUTINES
from audit_four_round_paths import IMAGES
from audit_hdap_paths import SYM, vm, execute
from audit_mobility_firmware import ELF32BE
from audit_native_config_checksum import OBJECTS
from pathlib import Path

ROOT=Path(__file__).resolve().parents[1]
NAMES=['cw_ac_data_manager_user_packet_event_process','ac_msg_handle','serv_mngr_handle','serv_msg_mngr_get','cw_user_send_pkt_node_destroy','uac_list_init',
       'uac_list_first','uac_list_next','uac_list_insert_last','uac_list_insert_before','uac_list_remove','uac_list_size']

def scenario(elf,code,listener_failure,fault,typ,produce_one=False,producer_yield=False):
    m=vm(elf,NAMES)
    cs=Cs(CS_ARCH_MIPS,CS_MODE_MIPS32|CS_MODE_BIG_ENDIAN)
    for at,size in [r for r in ROUTINES if r[0]<0x500000]+[(0x407fe0,16),(0x51ad88,8)]:
        m.ranges.append((at,size));data=elf.read(at,size);m.u.mem_write(at,data)
        m.calls.update(int(i.op_str,16) for i in cs.disasm(data,at) if i.mnemonic=='jal')
    for kind,_,va,_,size,_,_,_ in elf.segments:
        if kind==1:
            start=max(va,0x680000)
            if start<va+size:m.u.mem_write(start,elf.read(start,va+size-start))
    for at in m.calls:
        if not any(a<=at<a+n for a,n in m.ranges):
            def trap(at=at):raise AssertionError(f'unreviewed ACK callee {at:#x}')
            m.handlers.setdefault(at,trap)
    trace=[]
    session,parsed,basic,manager=0x100000,0x101000,0x102000,0x103000
    head,dependent,continuation,later=0x104000,0x104100,0x104200,0x104300
    packet1,packet2,header,producer,listener=0x105000,0x106000,0x107000,0x108000,0x109000
    callback,produce=0x180000,0x180020
    def run(name,*args):
        m.u.reg_write(UC_MIPS_REG_T9,SYM[name][0]);return execute(m,name,*args)
    run('uac_list_init',session+0xf8);run('uac_list_init',manager+4)
    for node in (head,dependent,continuation,later):run('uac_list_insert_last',session+0xf8,node)
    m.word(head+16,packet1);m.word(dependent+16,packet2)
    m.u.mem_write(continuation+12,b'\3');m.word(continuation+20,producer)
    m.word(producer,1);m.word(producer+4,produce)
    m.word(packet1,1);m.word(packet2,1);m.word(packet2+4,3);m.word(packet2+16,header);m.word(header,7)
    m.word(packet1+16,header+0x100);m.word(header+0x100,7)
    packet3=packet2+0x100
    m.word(later+16,packet3);m.word(packet3,1);m.word(packet3+4,3);m.word(packet3+16,header+0x200);m.word(header+0x200,7)
    m.word(header+4,2);m.word(header+0x204,3)
    m.word(session+12,basic);m.u.mem_write(session+0xa4,b'\x22');m.u.mem_write(session+0xa8,b'\x22')
    m.word(parsed+16,typ);m.word(parsed+0x100,code)
    m.u.mem_write(parsed+20,b'\x23' if fault=='sequence' else b'\x22')
    table,index=('g_serv_msg_mngr',typ-1) if typ<27 else ('g_serv_ie_msg_mngr',typ-0x33dd01)
    m.word(OBJECTS[table]+4*index,0 if fault=='manager' else manager)
    run('uac_list_insert_last',manager+4,listener);m.word(listener+16,callback)
    def handler(name,fn):m.handlers[SYM[name][0]]=fn
    handler('ac_packet_is_request',lambda:m.ret(0))
    handler('is_store_snapshot',lambda:m.ret(0))
    handler('serv_mngr_handle_for_child',lambda:m.ret(0))
    handler('cw_ac_session_get_ip',lambda:m.ret(0))
    handler('cw_ac_session_get_port',lambda:m.ret(0))
    handler('cw_ac_retransmit_timer_stop',lambda:(trace.append(['timer_stop']),m.ret(0)))
    handler('cw_ac_retransmit_timer_start',lambda:(trace.append(['timer_start']),m.ret(0)))
    handler('cw_ac_pkt_retransmit_para_fixed',lambda:m.ret(0))
    handler('cw_fsm_ac_process_event',lambda:(trace.append(['fsm',m.word(m.arg(1)),m.word(m.arg(1)+4)]),m.ret(0)))
    handler('ac_send_packet_response_need',lambda:m.ret(1))
    handler('cw_control_header_msg_type_get',lambda:m.ret(m.word(m.arg(0))))
    handler('cw_control_header_seq_num_set',lambda:m.ret(0))
    handler('ac_packet_buf_send',lambda:(trace.append(['send',m.word(m.word(m.arg(1))),m.word(m.word(m.arg(1))+4)]),m.ret(0)))
    handler('cw_send_pkt_destroy',lambda:(trace.append(['destroy_packet']),m.ret(0)))
    handler('cw_user_defined_send_pkt_destroy',lambda:(trace.append(['destroy_producer']),m.ret(0)))
    m.handlers[0x407df0]=lambda:m.ret(0)
    m.handlers[0x408190]=lambda:m.ret(0) # Diagnostic IP formatter on unmatched replies.
    m.handlers[0x524078]=lambda:(m.ret(0),m.u.reg_write(UC_MIPS_REG_V1,100))
    for at in (callback,produce):m.calls.add(at);m.u.mem_write(at,bytes.fromhex('03e0000800000000'))
    m.handlers[callback]=lambda:(trace.append(['listener',m.word(parsed+0x100),listener_failure]),m.ret(-1 if listener_failure else 0))
    handler('cw_ac_manager_data_create',lambda:(trace.append(['manager_create']),m.ret(0x170000)))
    handler('cw_ac_manager_data_add',lambda:m.ret(0))
    handler('ip_to_ac_data',lambda:m.ret(0x171000))
    handler('cw_ac_manager_event_add',lambda:(trace.append(['manager_enqueue']),m.ret(0)))
    allocations=[]
    def alloc():
        ptr=0x140000+len(allocations)*0x100;allocations.append(ptr);m.ret(ptr)
    m.handlers[0x408450]=alloc
    produced=[]
    yielded=[]
    def producer_callback():
        trace.append(['producer'])
        if producer_yield and not yielded:
            yielded.append(True);m.ret(3);return
        if not produce_one or produced:m.ret(1);return
        produced.append(True)
        root=m.arg(1);node=0x150000;packet=0x150100;buf=0x150200
        # Terminal producer supplies one intrusive node. Original generic
        # list insertion/transport/continuation processing still execute.
        m.word(node,root);m.word(node+4,root);m.word(node+8,root);m.word(node+12,packet)
        m.word(root,node);m.word(root+4,node);m.word(root+8,1)
        m.word(packet,1);m.word(packet+4,3);m.word(packet+16,buf);m.word(buf,7);m.word(buf+4,4)
        m.ret(2)
    m.handlers[produce]=producer_callback
    first=run('ac_msg_handle',basic,session,parsed)
    if fault=='none':
        assert first==0 and ['send',7,2] in trace and ['timer_stop'] in trace,(first,trace)
        m.u.mem_write(parsed+20,bytes(m.u.mem_read(session+0xa8,1)))
        second=run('ac_msg_handle',basic,session,parsed)
        assert second==0 and ['producer'] in trace,(second,trace)
        if producer_yield:
            assert ['manager_enqueue'] in trace and ['send',7,3] in trace and ['destroy_producer'] not in trace,trace
            m.u.mem_write(parsed+20,bytes(m.u.mem_read(session+0xa8,1)))
            assert run('ac_msg_handle',basic,session,parsed)==0
            assert run('uac_list_size',session+0xf8)==0
            # Dispatch the posted producer only after existing session work.
            run('cw_ac_data_manager_user_packet_event_process',session,producer)
        if produce_one:
            assert ['send',7,4] in trace and (producer_yield or ['send',7,3] not in trace),trace
            m.u.mem_write(parsed+20,bytes(m.u.mem_read(session+0xa8,1)))
            assert run('ac_msg_handle',basic,session,parsed)==0
        assert trace.index(['producer'])<trace.index(['send',7,3]),trace
        if not producer_yield:
            m.u.mem_write(parsed+20,bytes(m.u.mem_read(session+0xa8,1)))
            assert run('ac_msg_handle',basic,session,parsed)==0
        assert run('uac_list_size',session+0xf8)==0
    else:
        assert not any(t[0] in ('send','timer_stop','producer') for t in trace),(fault,trace)
        assert any(t[0]=='fsm' for t in trace)==(fault=='sequence'),(fault,trace)
        assert run('uac_list_size',session+0xf8)==4
    return dict(result_code=code,listener_failure=listener_failure,fault=fault,message_type=typ,pending_request_type=7,produce_one=produce_one,producer_yield=producer_yield,trace=trace)

def response_elements(elf):
    name='capwap_parsed_packet_check';m=vm(elf,[name]);parsed=0x100000
    for at in m.calls:
        if not any(a<=at<a+n for a,n in m.ranges):
            def trap(at=at):raise AssertionError(f'unreviewed response-check callee {at:#x}')
            m.handlers.setdefault(at,trap)
    present=set()
    m.handlers[SYM['cw_msg_ele_get'][0]]=lambda:m.ret(0x110000 if m.arg(1) in present else 0)
    base={2:[1,4,10],4:[0x21,1,4,0x35,10,0x1e],6:[0xc,0x10,0x17,0x28,2],
          8:[0x21],10:[],12:[],14:[],16:[0x21],18:[],20:[1,4,10],22:[0x21],24:[0x21],26:[0x21],0x33dd02:[0x21]}
    rows=[]
    for typ,required in base.items():
        for wbid in (0,1):
            elements=set(required)
            if wbid==1 and typ in (2,4,20):elements.add(0x418)
            vectors=[elements]+[elements-{v} for v in sorted(elements)]
            if typ in (2,4,20):vectors.append((elements-{10})|{11})
            if typ==6:vectors.append((elements-{2})|{3})
            for present in vectors:
                m.word(parsed+16,typ);m.u.mem_write(parsed+4,bytes([wbid]))
                result=execute(m,name,parsed)
                rows.append(dict(message_type=typ,wbid=wbid,elements=sorted(present),accepted=result==0))
    return rows

def main():
    path,digest=IMAGES['v4'];elf=ELF32BE(ROOT/path,digest)
    rows=[scenario(elf,code,failure,fault,typ) for typ in (8,0x33dd02)
          for code in (0,1,0xffffffff) for failure in (False,True) for fault in ('none','sequence','manager')]
    rows += [scenario(elf,code,True,'none',typ,True) for typ in (8,0x33dd02) for code in (0,1)]
    anchors=[dict(name=n,address=hex(SYM[n][0]),size=SYM[n][1],sha256=hashlib.sha256(elf.read(*SYM[n])).hexdigest())for n in NAMES+['capwap_parsed_packet_check','cw_header_parse','serv_msg_mngr_init']]
    print(json.dumps(dict(scope=__doc__,binary_sha256=digest,anchors=anchors,rows=rows,response_element_rows=response_elements(elf),yield_rows=[scenario(elf,code,True,'none',typ,True,True) for typ in (8,0x33dd02) for code in (0,1)]),indent=2))

if __name__=='__main__':main()
