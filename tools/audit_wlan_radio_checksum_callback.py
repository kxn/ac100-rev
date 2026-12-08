#!/usr/bin/env python3
"""Execute V4 RD enable/disable/RRM-end -> checksum -> last-send -> producer yield.

Original callback coordinators, checksum coordinator, pending-state helpers,
WLAN worker and timer wrappers execute. Bound-service foreach is an empty
terminal substitute; this does not prove its enumeration or ADD selection.
The Worker fixture explicitly substitutes DB/model lookup, checksum digest,
locks, packet construction, transport, allocation and timers. No AP or driver
is involved. Generic return3 dispatch executes separately in ACK queue evidence.
"""
import hashlib
import json
from audit_four_round_paths import IMAGES
from audit_hdap_paths import SYM, execute
from audit_mobility_firmware import ELF32BE
from audit_wlan_packet_worker import Worker, NAMES, ROOT

CALLBACKS=['_uac_wserv_rd_enable','_uac_wserv_rd_disable','_uac_wserv_rd_rrm_is_end','FUN_005d9738']
SYM['FUN_005d9738']=(0x5d9738,804) # Ghidra function boundary; absent from vendor symbol table.
NAMES.extend(CALLBACKS)

def main():
 path,digest=IMAGES['v4'];elf=ELF32BE(ROOT/path,digest)
 rows=[]
 for name in CALLBACKS[:3]:
  for waiting in (False,True):
   w=Worker(elf);m=w.m
   m.u.mem_write(w.state+2,bytes([int(waiting)]));m.u.mem_write(w.types+0x100,b'\x10')
   m.handlers[SYM['wserv_db_rd_for_each_wserv'][0]]=lambda:(w.trace.append(['foreach',m.arg(1)]),m.ret(0))
   m.handlers[SYM['apmngr_db_ap_is_run_state'][0]]=lambda:m.ret(1)
   result=execute(m,name,0x31)
   assert result==0 and w.bytes()=='ffff010101',(name,result,w.bytes(),w.trace)
   after=int(m.u.mem_read(w.types+0x100,1)[0])
   assert after==(0x20 if name=='_uac_wserv_rd_disable' else 0x10)
   before=w.bytes();first=w.drain();yielded=w.bytes();second=w.drain()
   assert first==3 and yielded=='ffff010100' and second==1 and w.bytes()=='ffff000000'
   assert len(w.timers)==1
   rows.append(dict(callback=name,was_waiting=waiting,before_yield=before,yield_result=first,after_yield=yielded,drain_result=second,after=w.bytes(),slot_kind=after,trace=w.trace))
 anchors=[dict(name=n,address=hex(SYM[n][0]),size=SYM[n][1],sha256=hashlib.sha256(elf.read(*SYM[n])).hexdigest())for n in CALLBACKS]
 print(json.dumps(dict(scope=__doc__,binary_sha256=digest,anchors=anchors,rows=rows),indent=2))

if __name__=='__main__':main()
