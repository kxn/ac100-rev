#!/usr/bin/env python3
"""Execute XAP3007 private08 parsing, its indirect apply callback and RF cache commit.

Original ARM owns field placement, controller/AP mode conversion, RF cache
writes, method1, and the cache commit's RF write/notify/reload/MD5/flush order.
Model/list/count, protocol reads, allocation, locks and terminal model/notify
operations are explicit substitutes. The receive-side bitmap is gACCapabilities
(the AC bitmap), not the AP-reported feature bitmap. No driver, device or network is executed.
"""
import hashlib
import itertools
import json
import struct
from pathlib import Path
from unicorn import Uc, UC_ARCH_ARM, UC_MODE_ARM, UC_HOOK_CODE
from unicorn.arm_const import UC_ARM_REG_PC, UC_ARM_REG_SP, UC_ARM_REG_LR, UC_ARM_REG_R0, UC_ARM_REG_R1, UC_ARM_REG_R2, UC_ARM_REG_R3
from audit_ap_reporting import ELF32

ROOT = Path(__file__).resolve().parents[1]
IMAGE = ROOT/'.local/ac100/ap-report-review/xap3007-rootfs/bin/dms'
SHA = '18a94b5513a50f71151c6a95b8871125fa2b641000f9b14c0a95690dee75ff51'
FUNCTIONS = {'private08_apply_indirect': (0x91f30, 0x420), 'cwvendor_info_custom_radio_param_parse': (0x911ac, 0x13c), 'ac_mode_convert_to_ap': (0x91ee8, 0x20), 'ac_channelwidth_convert_to_ap': (0x91f0c, 0x20), 'CWGetCacheRadioCfgByRdId': (0x695ac, 0xe0), 'CWSetCacheRadioCfgMethod': (0x69698, 0x54), 'effectCacheCfg': (0x69aec, 0x4fc)}
REGS=(UC_ARM_REG_R0,UC_ARM_REG_R1,UC_ARM_REG_R2,UC_ARM_REG_R3)


class Native:
    def __init__(self, elf, wire, rssi, special, alternate):
        self.u=Uc(UC_ARCH_ARM, UC_MODE_ARM); self.u.mem_map(0,0x1000000)
        for va,offset,length in elf.loads:self.u.mem_write(va,elf.data[offset:offset+length])
        self.elf,self.wire,self.pos=elf,wire,0
        self.trace=[]; self.alloc=0xc10000
        self.current=bytearray(200);self.current[2:4]=b'\x01\0';self.current[0x56:0x58]=(11).to_bytes(2,'little')
        # Explicit synthetic controller/model globals and two empty cache slots.
        self.got=elf.u32(0x92350)+0x91f50
        self.word(self.got+0xd00,0xc01000);self.word(0xc01000,0x12345678)
        self.word(self.got+0xe44,0xc02000);self.word(0xc02000,(2 if rssi else 0)|(0x2000000 if special else 0))
        self.word(0xc02004,0x80000 if alternate else 0)
        self.word(self.got+0x6e0,0xc03000)
        self.handlers={0x52ccc:self.memset,0x530bc:self.snprintf,0x52678:lambda:0,0x52b58:self.fail,0x53020:lambda:0,
          0x75f70:self.allocate,0x75fa4:lambda:0,0x7b708:self.byte,0x7b720:self.half,
          0x26bd00:lambda:1,0x2ad444:lambda:0xc04000,0x2d7698:lambda:0xc05000,0x2d7728:lambda:0,
          0x2aa634:self.read,0x2ac208:lambda:0,0x2ac228:lambda:0,
          0xa8ab0:lambda:0xffff,0xa8ad8:lambda:0,
          0x2acca4:lambda:self.note('start_cache'),0x69a98:lambda:self.note('immediate',self.arg(0),self.arg(1)),
          0x168228:lambda:0,0x2ae1b0:self.write,0x2ae698:lambda:self.note('notify_table',self.arg(1)),
          0x303000:lambda:self.note('reload',self.arg(0),self.arg(1)),0x2ae26c:lambda:self.note('notify_config'),
          0x82e34:lambda:self.note('md5',self.arg(1)),0x2accbc:lambda:self.note('flush_cache')}
        self.u.hook_add(UC_HOOK_CODE,self.hook)
    def arg(self,n):return self.u.reg_read(REGS[n])
    def word(self,at,value=None):
        if value is not None:self.u.mem_write(at,struct.pack('<I',value))
        return struct.unpack('<I',self.u.mem_read(at,4))[0]
    def note(self,*value):self.trace.append(list(value));return 0
    def fail(self):raise AssertionError('native failure branch')
    def memset(self):self.u.mem_write(self.arg(0),bytes([self.arg(1)&255])*self.arg(2));return self.arg(0)
    def snprintf(self):self.u.mem_write(self.arg(0),b'radio1\0');return 6
    def allocate(self):at=self.alloc;self.alloc+=0x1000;return at
    def byte(self):value=self.wire[self.pos];self.pos+=1;return value
    def half(self):value=int.from_bytes(self.wire[self.pos:self.pos+2],'big');self.pos+=2;return value
    def read(self):assert self.arg(2)==200;self.u.mem_write(self.arg(1),bytes(self.current));return 0
    def write(self):
        assert self.arg(2)==200
        self.current=bytearray(self.u.mem_read(self.arg(1),200));return self.note('write_radio',int.from_bytes(self.current[0x52:0x54],'little'))
    def hook(self,u,at,size,data):
        if at in self.handlers:
            value=self.handlers[at]();u.reg_write(UC_ARM_REG_R0,value);u.reg_write(UC_ARM_REG_PC,u.reg_read(UC_ARM_REG_LR))
        elif not any(a<=at<a+n for a,n in FUNCTIONS.values()):raise AssertionError(f'unreviewed ARM execution {at:#x}')
    def run(self,name,*args):
        for reg,value in zip(REGS,args):self.u.reg_write(reg,value)
        self.u.reg_write(UC_ARM_REG_SP,0xf00000);self.u.reg_write(UC_ARM_REG_LR,0xeffffc)
        self.u.emu_start(FUNCTIONS[name][0],0xeffffc,count=20000)
        assert self.u.reg_read(UC_ARM_REG_PC)==0xeffffc
        return self.u.reg_read(UC_ARM_REG_R0)


def verify(elf):
    rows=[]
    for mode,width,rssi,special,alternate in itertools.product((0,6,7,9,10,11),(0,1,2,3,4,5),(False,True),(False,True),(False,True)):
        wire=bytes([1,mode,width,1,0,64,0,1,0,0,0,0,0,0,10,0])
        if rssi:wire+=bytes([1,181,1,171])
        m=Native(elf,wire,rssi,special,alternate)
        m.run('cwvendor_info_custom_radio_param_parse',0xc06000,0xc07000)
        parsed=m.word(0xc06004)
        assert m.pos==len(wire)
        m.run('private08_apply_indirect',parsed)
        assert m.trace==[],m.trace
        cache=m.word(0xc03000)
        assert cache and m.word(cache)==1
        data=bytes(m.u.mem_read(cache+0x48,200))
        selected=int.from_bytes(data[0x52:0x54],'little')
        bandwidth=int.from_bytes(data[0x54:0x56],'little')
        assert selected==m.run('ac_mode_convert_to_ap',mode)
        assert bandwidth==m.run('ac_channelwidth_convert_to_ap',width)
        assert int.from_bytes(data[0x62:0x64],'little')==64
        assert m.word(cache+0x48+0xa4)==1 and m.word(cache+0x48+0xa8)==1
        assert struct.unpack_from('<i',data,0x68)[0]==(-75 if rssi else -95)
        assert struct.unpack_from('<i',data,0x70)[0]==(-75 if special else (-85 if rssi else -95))
        assert struct.unpack_from('<I',data,0x6c)[0]==int(rssi and not special)
        m.run('effectCacheCfg')
        expected=[['start_cache'],['immediate',0,0],['write_radio',selected],['notify_table',1],['immediate',0,1],['reload',0,1],['notify_config'],['md5',16],['flush_cache']]
        assert m.trace==expected,m.trace
        assert m.word(0xc03000)==0 and bytes(m.current)==data
        rows.append(dict(mode=mode,width=width,ac_rssi=rssi,ac_special=special,alternate_branch=alternate,wire=wire.hex(),parsed=bytes(m.u.mem_read(parsed,22)).hex(),ap_mode=selected,ap_width=bandwidth,trace=m.trace,radio_cache_after=data.hex()))
    return rows


def main():
    elf=ELF32(IMAGE);assert hashlib.sha256(elf.data).hexdigest()==SHA
    assert elf.u32(0x3cff90+0x40)==8 and elf.u32(0x3cff90+0x58)==FUNCTIONS['private08_apply_indirect'][0]
    anchors=[dict(name=name,address=hex(at),size=size,sha256=hashlib.sha256(elf.read(at,size)).hexdigest()) for name,(at,size) in FUNCTIONS.items()]
    print(json.dumps(dict(scope=__doc__,binary_sha256=SHA,indirect_table=dict(address='0x3cff90',type=8,apply='0x91f30',sha256=hashlib.sha256(elf.read(0x3cff90,96)).hexdigest()),anchors=anchors,rows=verify(elf)),indent=2))


if __name__=='__main__':main()
