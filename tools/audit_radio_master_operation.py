#!/usr/bin/env python3
"""Run original RF master callback and operation-state sender lifecycle.

Original master coordinator, RF DB get/set, operation init/reinit and sender
acceptance updates execute. The RF packet serializer is an explicit terminal
substitute validating native operation1/2; its full ON rate/advanced bytes have
separate fixed original evidence. Model/AX/AP queries, address selection,
packet buffers, send and locks are explicit substitutes. No socket, real
manager scheduling, driver or AP runs. Failed send means queue submission,
not a later negative ACK. The latter never rewinds these DB state bytes.
"""
import hashlib
import itertools
import json
from pathlib import Path
from audit_four_round_paths import IMAGES
from audit_hdap_paths import SYM,execute,vm
from audit_mesh_paths import arg
from audit_mobility_firmware import ELF32BE

ROOT=Path(__file__).resolve().parents[1]
MASTER='rdmngr_multilink_callback_rdmngr_add'
SENDER='rdmngr_wtp_pkt_send'
NAMES=[MASTER,SENDER,'rdmngr_db_rd_entry_get','rdmngr_db_rd_entry_set','rdmngr_db_init_all_radio_op','rdmngr_db_update_radio_op','rdmngr_db_init_state','rdmngr_db_update_reinit_state']


def fixture(elf,enabled,operation,reinit,recipient,send_error):
 m=vm(elf,NAMES)
 for kind,_,va,_,size,_,_,_ in elf.segments:
  if kind==1:m.u.mem_write(va,elf.read(va,size))
 table,record=0x100000,0x101000
 m.word(0x7cc650,table);m.word(0x7cc65c,8);m.word(table,1);m.word(table+4,record)
 m.word(record,17);m.word(record+4,17);m.u.mem_write(record+72,bytes([enabled]));m.u.mem_write(record+76,bytes([reinit,1,operation,3,3]))
 trace=[]
 def lookup():
  at=m.arg(1);m.u.mem_write(at,bytes(728));m.word(at+12,1);m.u.mem_write(at+16,b'\0\1');m.word(at+64,333);m.ret(0)
 m.handlers[SYM['apmngr_db_entry_get_by_id'][0]]=lookup
 m.handlers[SYM['apdb_get_radio_extend_capability'][0]]=lambda:(m.u.mem_write(arg(m,4),bytes(16)),m.ret(0))
 m.handlers[SYM['rdmngr_db_get_ap_radio_cnt'][0]]=lambda:m.ret(1)
 m.handlers[SYM['rdmngr_db_check_11ax_feature'][0]]=lambda:m.ret(0)
 for name,value in [('apmngr_db_get_ap_max',16),('apmngr_db_get_template_max',4),('apmngr_db_get_sensor_max',2),('rdmngr_db_generate_rd_idx_by_rd_id',0),('rdmngr_db_generate_ap_id',1),('rdmngr_db_generate_rd_id',17)]:m.handlers[SYM[name][0]]=lambda value=value:m.ret(value)
 m.handlers[SYM['serv_wtp_address_arg_init'][0]]=lambda:(m.u.mem_write(m.arg(0),bytes(16)),m.ret(0))
 def address():
  assert m.arg(2)==1 and arg(m,3)==1 and arg(m,4)==0x15f0000 and arg(m,5)==0
  trace.append(['recipient',bool(recipient)]);m.word(m.arg(1)+8,int(recipient));m.ret(0)
 m.handlers[SYM['apmngr_db_get_addr_by_capacity'][0]]=address
 m.handlers[SYM['serv_wtp_address_arg_destroy'][0]]=lambda:m.ret(0)
 m.handlers[SYM['cw_pkt_buf_create'][0]]=lambda:m.ret(0x120000)
 m.handlers[SYM['cw_pkt_buf_destroy'][0]]=lambda:m.ret(0)
 def packet():
  code=m.u.mem_read(m.arg(1)+2,1)[0]
  trace.append(['packet_operation',code]);m.ret(0 if code in (1,2) else -1)
 m.handlers[SYM['rdmngr_packet_create'][0]]=packet
 m.handlers[SYM['serv_packet_send'][0]]=lambda:(trace.append(['send',m.arg(2)]),m.ret(-1 if send_error else 0))
 for at in m.calls:
  if not any(p<=at<p+n for p,n in m.ranges):
   def trap(at=at):raise AssertionError(('unreviewed RF master callee',hex(at)))
   m.handlers.setdefault(at,trap)
 return m,record,trace


def states(elf):
 rows=[]
 for enabled,operation,reinit,recipient,send_error in itertools.product((0,1),range(1,5),(0,1),(0,1),(0,1)):
  m,record,trace=fixture(elf,enabled,operation,reinit,recipient,send_error)
  result=execute(m,SENDER,1,record)
  rows.append(dict(enabled=enabled,operation=operation,reinit=reinit,recipient=bool(recipient),send_error=bool(send_error),result=result,after=list(m.u.mem_read(record+76,3)),trace=trace))
 return rows


def masters(elf):
 rows=[]
 for enabled,operation,reinit,changed in itertools.product((0,1),range(1,5),(0,1),(0,1)):
  m,record,trace=fixture(elf,enabled,operation,reinit,True,False)
  before=list(m.u.mem_read(record+76,3))
  assert execute(m,MASTER,1,changed)==0
  rows.append(dict(enabled=enabled,operation=operation,reinit=reinit,changed=bool(changed),before=before,after=list(m.u.mem_read(record+76,3)),trace=trace))
 return rows


def joins(elf):
 rows=[]
 for enabled,reinit in itertools.product((0,1),(0,1)):
  m,record,trace=fixture(elf,enabled,2,reinit,True,False)
  assert execute(m,'rdmngr_db_init_state',0)==0
  rows.append(dict(enabled=enabled,reinit=reinit,after=list(m.u.mem_read(record+76,3))))
 return rows


def main():
 path,digest=IMAGES['v4'];elf=ELF32BE(ROOT/path,digest)
 anchors=[dict(name=n,address=hex(SYM[n][0]),size=SYM[n][1],sha256=hashlib.sha256(elf.read(*SYM[n])).hexdigest()) for n in NAMES]
 print(json.dumps(dict(scope=__doc__,binary_sha256=digest,anchors=anchors,states=states(elf),masters=masters(elf),joins=joins(elf)),indent=2))

if __name__=='__main__':main()
