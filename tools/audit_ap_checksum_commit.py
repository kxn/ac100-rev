#!/usr/bin/env python3
"""Execute XAP3007 private41 -> short timer -> event subscriber -> cache commit.

The original private41/apply, checksum comparison/cache setter, event publisher,
subscriber registration, Mapd dispatch, legacy timer setup and RF cache commit
execute. Timer scheduling/delivery, event queue, clock, protocol reads, model
storage and terminal reload/notify calls are explicit substitutes. Drivers,
threads, sockets, packet framing and physical hardware do not execute.
"""
import hashlib
import itertools
import json
from pathlib import Path
from unicorn.arm_const import UC_ARM_REG_SP
import audit_ap_radio_cache as cache
from audit_ap_radio_cache import Native, FUNCTIONS, IMAGE, SHA
from audit_ap_reporting import ELF32

ROOT=Path(__file__).resolve().parents[1]
EXTRA={'private41_apply_indirect':(0x83290,0xa4),'checkIsMd5Changed':(0x83204,0x84),'CWSetCacheAcCfgMd5':(0x69978,0x54),'notifyMapdToEffectCacheCfg':(0x699d4,0x94),'mapdCapwapRegister':(0x15177c,0x134),'mapdCapwapMsgCallBk':(0x153404,0x2278),'MapdStartEffectCacheCfgTimer':(0x151714,0x5c)}
FUNCTIONS.update(EXTRA)


class Commit(Native):
    def __init__(self,elf,support=True,same=False,ticks=100,fail_timer=False,publish_failures=0):
        wire=bytes.fromhex('01090201004000010000000000000a0001b501ab')
        super().__init__(elf,wire,True,True,support)
        self.active=bytes.fromhex('00112233445566778899aabbccddeeff')
        self.desired=self.active if same else bytes.fromhex('ffeeddccbbaa99887766554433221100')
        self.ticks,self.fail_timer,self.publish_failures=ticks,fail_timer,publish_failures
        self.short_timers=[];self.mapd_timers=[];self.events=[];self.subscriber=0
        self.handlers.update({0x528d0:self.compare,0x52b10:self.memcpy,0x52e58:self.divide,
          0x82ef4:self.current_md5,0x82e34:self.activate_md5,0x2e28b8:lambda:self.ticks,
          0x2be908:self.short_timer,0x2bd6b8:self.publish,0x2e28c0:lambda:self.note('task_delay',self.arg(0)),
          0x1bb2bc:lambda:self.note('mapd_cancel',self.arg(0)),0x1bb208:self.mapd_setup,
          0x2bd638:self.subscribe,0x1ba3c0:lambda:0,0x2ab7c8:lambda:0,0x2b0bf8:lambda:0})
        self.u.mem_write(0xc08000,self.desired)
        self.run('mapdCapwapRegister')
        assert self.subscriber==FUNCTIONS['mapdCapwapMsgCallBk'][0]
        self.run('cwvendor_info_custom_radio_param_parse',0xc06000,0xc07000)
        self.run('private08_apply_indirect',self.word(0xc06004))
        assert self.trace==[]
    def arg(self,n):
        return super().arg(n) if n<4 else self.word(self.u.reg_read(UC_ARM_REG_SP)+(n-4)*4)
    def compare(self):
        a=bytes(self.u.mem_read(self.arg(0),self.arg(2)));b=bytes(self.u.mem_read(self.arg(1),self.arg(2)))
        return (a>b)-(a<b)
    def memcpy(self):self.u.mem_write(self.arg(0),bytes(self.u.mem_read(self.arg(1),self.arg(2))));return self.arg(0)
    def divide(self):return self.arg(0)//self.arg(1)
    def current_md5(self):assert self.arg(1)==16;self.u.mem_write(self.arg(0),self.active);return 0
    def activate_md5(self):self.active=bytes(self.u.mem_read(self.arg(0),self.arg(1)));return self.note('md5',self.arg(1))
    def short_timer(self):
        row=[self.arg(i) for i in range(4)];self.short_timers.append(row)
        assert row[1:]==[FUNCTIONS['notifyMapdToEffectCacheCfg'][0],0,1]
        return 0xffffffff if self.fail_timer else 0
    def publish(self):
        assert self.arg(0)==0x2c and self.arg(2)==140
        data=bytes(self.u.mem_read(self.arg(1),140));assert int.from_bytes(data[:2],'little')==6
        if self.publish_failures:
            self.publish_failures-=1;return 1
        self.events.append(data);return 0
    def subscribe(self):
        assert self.arg(0)==0x2c;self.subscriber=self.arg(1);return 0
    def mapd_setup(self):
        row=[self.arg(i) for i in range(6)];assert row[1:]==[FUNCTIONS['effectCacheCfg'][0],0,10000,0,1]
        self.mapd_timers.append(row);return self.note('mapd_setup',10000)
    def notify_and_dispatch(self):
        self.run('notifyMapdToEffectCacheCfg')
        assert len(self.events)==1
        self.u.mem_write(0xc09000,self.events.pop(0));self.run('mapdCapwapMsgCallBk',0xc09000)


def verify(elf):
    rows=[]
    for support,same,ticks,failed in itertools.product((False,True),(False,True),(60,100,1000),(False,True)):
        m=Commit(elf,support,same,ticks,failed)
        result=m.run('private41_apply_indirect',0xc08000)
        eligible=support and not same
        assert result==(0xffffffff if eligible and failed else 0)
        assert len(m.short_timers)==int(eligible)
        if eligible:
            assert m.short_timers[0][0]==((ticks//3)*1000)//ticks
            assert bytes(m.u.mem_read(0x42164c,16))==m.desired
        if eligible and not failed:
            m.notify_and_dispatch()
            assert not m.mapd_timers and m.active==m.desired and m.word(0xc03000)==0
        else:
            assert m.word(0xc03000)!=0 and not m.events and not m.trace
        rows.append(dict(kind='private41',support=support,same=same,ticks=ticks,timer_failure=failed,result=result,short_timers=m.short_timers,mapd_timers=m.mapd_timers,trace=m.trace))
    for support,failures in itertools.product((False,True),(0,1,3)):
        m=Commit(elf,support,publish_failures=failures)
        m.u.mem_write(0x42164c,m.desired)
        m.notify_and_dispatch()
        assert len(m.mapd_timers)==int(not support)
        assert sum(x[0]=='task_delay' for x in m.trace)==failures
        if not support:
            assert m.active!=m.desired and m.word(0xc03000)!=0
            m.run('effectCacheCfg') # Synthetic delivery of the recorded legacy timer.
        assert m.active==m.desired and m.word(0xc03000)==0
        rows.append(dict(kind='event6',support=support,publish_failures=failures,short_timers=m.short_timers,mapd_timers=m.mapd_timers,trace=m.trace))
    # Repeated markers compare with the active model value, not the pending
    # cache. Requests may repeat; the substituted scheduler does not prove
    # whether stAddTimer deduplicates them. Delivery always reads latest cache.
    for different in (False,True):
        m=Commit(elf)
        m.run('private41_apply_indirect',0xc08000)
        if different:
            m.desired=bytes.fromhex('102132435465768798a9bacbdcedfe0f')
            m.u.mem_write(0xc08000,m.desired)
        m.run('private41_apply_indirect',0xc08000)
        assert len(m.short_timers)==2
        m.notify_and_dispatch()
        assert m.active==m.desired and not m.mapd_timers
        requests=len(m.short_timers)
        m.run('private41_apply_indirect',0xc08000)
        assert len(m.short_timers)==requests
        rows.append(dict(kind='repeated_marker',different=different,short_timers=m.short_timers,mapd_timers=m.mapd_timers,trace=m.trace))
    m=Commit(elf)
    m.run('private41_apply_indirect',0xc08000)
    m.word(0xc02004,0) # AC capabilities changed before queued event delivery.
    m.notify_and_dispatch()
    assert len(m.mapd_timers)==1 and m.active!=m.desired
    m.run('effectCacheCfg')
    assert m.active==m.desired
    rows.append(dict(kind='changed_ac_before_event',short_timers=m.short_timers,mapd_timers=m.mapd_timers,trace=m.trace))
    return rows


def main():
    elf=ELF32(IMAGE);assert hashlib.sha256(elf.data).hexdigest()==SHA
    assert elf.u32(0x3cf264+0x40)==0x41 and elf.u32(0x3cf264+0x58)==EXTRA['private41_apply_indirect'][0]
    anchors=[dict(name=name,address=hex(at),size=size,sha256=hashlib.sha256(elf.read(at,size)).hexdigest()) for name,(at,size) in FUNCTIONS.items()]
    print(json.dumps(dict(scope=__doc__,binary_sha256=SHA,table=dict(address='0x3cf264',type=65,apply='0x83290',sha256=hashlib.sha256(elf.read(0x3cf264,96)).hexdigest()),anchors=anchors,rows=verify(elf)),indent=2))


if __name__=='__main__':main()
