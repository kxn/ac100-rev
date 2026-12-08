#!/usr/bin/env python3
"""Execute original V4 RRM RF coordinator, is_rrm helper and AP DB bit writer.

The full combined channel/power coordinator executes on synthetic collector
containers, including real group/AP iteration, end checks, DB is_rrm writes
and RD callback selection. RF modification is an explicit terminal producer,
returning success/failure while recording the DB bit; no RF serializer, actual
RF DB mutation, service callback, packet transport, ACK or driver runs here.
Allocation, locks, diagnostics, level conversion and result synchronization
are substitutes. Unreviewed callees trap. This is selected-path evidence.
"""
import hashlib
import json
from pathlib import Path
from audit_four_round_paths import IMAGES
from audit_hdap_paths import SYM, vm, execute
from audit_mobility_firmware import ELF32BE
from audit_native_config_checksum import OBJECTS

ROOT=Path(__file__).resolve().parents[1]
NAMES=['rrm_set_to_all_ap','rrm_ap_is_rrm_set','apmngr_db_ap_is_rrm_set']

def scenario(elf,mask,rf_failure=False):
 m=vm(elf,NAMES)
 for at in m.calls:
  if not any(a<=at<a+n for a,n in m.ranges):
   def trap(at=at):raise AssertionError(f'unreviewed RRM RF callee {at:#x}')
   m.handlers.setdefault(at,trap)
 trace=[];db=0x100000;entry=db+3*728
 for name,value in [('g_apmngr_entry_array',db),('apmngr_ap_num_max',16),('apmngr_template_num_max',4),('apmngr_sensor_num_max',2),('g_chnl_enable',1),('g_pwr_enable',1),('g_bw_2g',0),('g_bw_5g',1)]:m.word(OBJECTS[name],value)
 m.word(entry+0x1c,1);m.word(entry+0x2ac,1)
 for group,radio in enumerate((3,1,2)):
  for kind,table in enumerate(('ap_para','ap_pwr_para')):
   root=0x110000+group*0x10000+kind*0x1000
   active=bool(mask&(1<<group));m.word(OBJECTS[table]+group*4,root)
   m.word(root,int(active));m.word(root+0x14,root+0x400);m.word(root+0x18,root+0x100);m.word(root+0x1c,root+0x300)
   m.u.mem_write(root+0x400,b'\xff'*32)
   if active:m.u.mem_write(root+0x406,b'\0\0')
   m.u.mem_write(root+0x100,b'\0\3\1\0'+bytes(60));m.u.mem_write(root+0x300,bytes([radio])+bytes(20))
  m.u.mem_write(0x767bd1+group*5,bytes([1+group*35]))
 def handler(name,fn):m.handlers[SYM[name][0]]=fn
 handler('apmngr_db_get_ap_max',lambda:m.ret(16))
 handler('rdmngr_db_generate_rd_id',lambda:m.ret(m.arg(0)*16+m.arg(1)))
 handler('rdmngr_db_generate_ap_id',lambda:m.ret(m.arg(0)>>4))
 handler('rrm_transfer_pwr_to_level',lambda:m.ret(5))
 def rf():
  trace.append(['rf',m.arg(0)&15,m.u.mem_read(entry+0x2b0,1)[0],rf_failure]);m.ret(-1 if rf_failure else 0)
 handler('uac_rdmngr_chnl_pwr_modify_by_rdid',rf)
 handler('rdmngr_callback_proc',lambda:(trace.append(['callback',m.arg(0),m.arg(1)&15,m.u.mem_read(entry+0x2b0,1)[0]]),m.ret(0)))
 handler('uac_rrm_sync_rd_entry',lambda:(trace.append(['sync']),m.ret(0)))
 allocations=[]
 def alloc():
  value=0x170000+len(allocations)*0x1000;allocations.append(value);m.ret(value)
 m.handlers[0x408450]=alloc;m.handlers[0x4082a0]=alloc;m.handlers[0x407df0]=lambda:m.ret(0)
 execute(m,'rrm_set_to_all_ap')
 radios=[radio for group,radio in enumerate((3,1,2))if mask&(1<<group)]
 assert [r[1]for r in trace if r[0]=='rf']==radios,(mask,trace)
 assert m.u.mem_read(entry+0x2b0,1)[0]==0,(mask,trace)
 ends=[r for r in trace if r[:2]==['callback',6]]
 assert len(ends)==1 and ends[0][2:]==[radios[-1],0],(mask,trace)
 assert trace.index(ends[0])>max(i for i,r in enumerate(trace)if r[0]=='rf'),trace
 assert all(r[2]==int(bool(mask&1))for r in trace if r[0]=='rf'),trace
 return dict(groups_mask=mask,rf_failure=rf_failure,radios=radios,trace=trace)

def main():
 path,digest=IMAGES['v4'];elf=ELF32BE(ROOT/path,digest)
 rows=[scenario(elf,mask,fail)for mask in range(1,8)for fail in (False,True)]
 anchors=[dict(name=n,address=hex(SYM[n][0]),size=SYM[n][1],sha256=hashlib.sha256(elf.read(*SYM[n])).hexdigest())for n in NAMES]
 print(json.dumps(dict(scope=__doc__,binary_sha256=digest,anchors=anchors,rows=rows),indent=2))

if __name__=='__main__':main()
