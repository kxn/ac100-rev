#!/usr/bin/env python3
"""Execute original AP WLAN cache replacement/application and AC slot removal.

XAP3007's real cache setter and effectCacheCfg own final-operation selection,
model write/notify order and cache disposal. Model storage, conflict lookup,
allocation, libc and terminal notifications are explicit substitutes. The AC's
real slot-removal callback clears bindings before returning; profile sizing,
indexing, hashes and SQLite notification are substitutes. No physical driver,
AP, live controller, native worker, timer service or complete JCS workflow runs.
"""
import hashlib
import itertools
import json
import re
from pathlib import Path
from unicorn.arm_const import UC_ARM_REG_SP

from audit_ap_radio_cache import Native, FUNCTIONS, IMAGE, SHA
from audit_ap_reporting import ELF32
from audit_four_round_paths import IMAGES
from audit_hdap_paths import SYM, execute, vm
from audit_mobility_firmware import ELF32BE

ROOT = Path(__file__).resolve().parents[1]
SET = 'CWSetCacheWlanServCfgByServId'
FUNCTIONS[SET] = (0x696f4, 0x1b8)


class Wlan(Native):
    def __init__(self, elf, conflict):
        super().__init__(elf, b'', False, False, True)
        got = (elf.u32(0x69888)+0x69714) & 0xffffffff
        self.slots = 0xc03800
        self.word(got+elf.u32(0x698a4), self.slots)
        self.models = {}
        self.handlers.update({0x52b10: self.memcpy, 0x2529d8: lambda: conflict,
                              0x2ae1b0: self.write_model,
                              0x2ae698: lambda: self.note('notify', self.text(self.arg(0)), self.arg(1))})

    def arg(self, n):
        return super().arg(n) if n<4 else self.word(self.u.reg_read(UC_ARM_REG_SP)+(n-4)*4)

    def text(self, at):
        return bytes(self.u.mem_read(at, 1024)).split(b'\0', 1)[0].decode()

    def memcpy(self):
        self.u.mem_write(self.arg(0), bytes(self.u.mem_read(self.arg(1), self.arg(2))))
        return self.arg(0)

    def snprintf(self):
        values = iter(range(3, 100))
        def field(match):
            value = self.arg(next(values))
            return self.text(value) if match[0]=='%s' else str(value)
        out = re.sub(r'%[sd]', field, self.text(self.arg(2)))
        self.u.mem_write(self.arg(0), out.encode()[:self.arg(1)-1]+b'\0')
        return len(out)

    def write_model(self):
        key = self.text(self.arg(0))
        if self.arg(1) == 0:
            self.models.pop(key, None)
            return self.note('delete', key)
        assert self.arg(2) == 0x158
        data = bytes(self.u.mem_read(self.arg(1), self.arg(2)))
        self.models[key] = data
        return self.note('create', key, data[0])

    def put(self, slot, method, token):
        key = f'wlan_mgmt.serv{slot}'
        self.u.mem_write(0xc05000, key.encode()+bytes(64-len(key)))
        self.u.mem_write(0xc06000, bytes([token])*0x158)
        assert self.run(SET, slot, 0xc05000, method, 0xc06000 if method==0 else 0)==0
        ptr = self.word(self.slots+(slot-1)*4)
        assert ptr and self.word(ptr)==method
        if method==0:
            assert bytes(self.u.mem_read(ptr+0x48, 0x158))==bytes([token])*0x158
        return key


def ap_cases(elf):
    rows=[]
    sequences=[(2,0), (0,2), (0,2,0), (2,0,2), (0,0), (2,2)]
    for slot, methods, conflict in itertools.product((1,8,16), sequences, (-1, 2)):
        for delivery in range(1<<(len(methods)-1)):
            m=Wlan(elf, conflict)
            key=f'wlan_mgmt.serv{slot}'
            m.models[key]=bytes([99])*0x158
            writes=[]
            for i, method in enumerate(methods):
                m.put(slot, method, i+1)
                if i==len(methods)-1 or delivery&(1<<i):
                    m.run('effectCacheCfg')
                    assert m.word(m.slots+(slot-1)*4)==0
                    if method==0: assert m.models[key]==bytes([i+1])*0x158
                    else: assert key not in m.models
                    writes.append(list(m.trace))
                    m.trace.clear()
            rows.append(dict(slot=slot, methods=methods, conflict=conflict,
                             delivery=delivery, writes=writes,
                             active_token=m.models.get(key,b'\0')[0]))
    return rows


def ac_cases(elf):
    rows=[]
    name='_wserv_del_rd_hash_cb'
    for slot, used, vlan_failure, sql_failure in itertools.product((1,4,16),(False,True),(False,True),(False,True)):
        m=vm(elf,[name])
        record, services, slots, entry, sidptr=0x100000,0x110000,0x120000,0x130000,0x140000
        m.word(0x7cbf04,record);m.word(0x7cbefc,services)
        m.word(record+8,slots)
        m.word(entry,17);m.u.mem_write(entry+4,bytes([slot]));m.word(sidptr,2)
        m.word(services+2*0x21c+0x218,0x150000)
        for i in range(16):
            m.u.mem_write(slots+i*6,bytes([int(used),i+1])+bytes.fromhex('0002000a'))
        m.handlers[SYM['rdmngr_db_generate_rd_idx_by_rd_id'][0]]=lambda:m.ret(0)
        for n,v in [('apmngr_db_get_ap_max',16),('apmngr_db_get_template_max',4),('apmngr_db_get_sensor_max',2),('rdmngr_profile_get_max_rd_per_ap',8),('rdmngr_profile_get_max_wlan_per_rd',16)]:
            m.handlers[SYM[n][0]]=lambda v=v:m.ret(v)
        trace=[]
        m.handlers[SYM['_wserv_db_vlan_ap_hash_op'][0]]=lambda:(trace.append(['vlan',m.arg(0),m.arg(1),m.arg(2)]),m.ret(int(vlan_failure)))
        m.handlers[SYM['wserv_sqlite_notify'][0]]=lambda:(trace.append(['sqlite',m.arg(0)]),m.ret(int(sql_failure)))
        m.handlers[0x407f40]=lambda:(trace.append(['hash_remove']),m.ret(0))
        m.handlers[0x407df0]=lambda:(trace.append(['free']),m.ret(0))
        execute(m,name,entry,sidptr)
        raw=bytes(m.u.mem_read(slots+(slot-1)*6,6))
        assert raw==(bytes([0,slot])+bytes.fromhex('ffffffff') if used else bytes([0,slot])+bytes.fromhex('0002000a'))
        assert trace==([['vlan',10,17,slot],['sqlite',3]] if used else [])+[['hash_remove'],['free']]
        rows.append(dict(slot=slot,used=used,vlan_failure=vlan_failure,sql_failure=sql_failure,raw=raw.hex(),trace=trace))
    return rows


def main():
    ap=ELF32(IMAGE);assert hashlib.sha256(ap.data).hexdigest()==SHA
    path,digest=IMAGES['v4'];ac=ELF32BE(ROOT/path,digest)
    anchors=[dict(kind='ap',name=n,address=hex(FUNCTIONS[n][0]),size=FUNCTIONS[n][1],sha256=hashlib.sha256(ap.read(*FUNCTIONS[n])).hexdigest()) for n in [SET,'effectCacheCfg']]
    n='_wserv_del_rd_hash_cb';at,size=SYM[n]
    anchors.append(dict(kind='ac',name=n,address=hex(at),size=size,sha256=hashlib.sha256(ac.read(at,size)).hexdigest()))
    print(json.dumps(dict(scope=__doc__,ap_sha256=SHA,ac_sha256=digest,anchors=anchors,ap=ap_cases(ap),ac=ac_cases(ac)),indent=2))


if __name__=='__main__':main()
