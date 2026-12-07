#!/usr/bin/env python3
"""Execute V4 checksum registration, DB iteration and contribution callbacks.

Original MIPS owns callback registration/order/dispatch, enabled-radio/WLAN
iteration, binding VLAN substitution and contribution byte ranges. Allocation,
locks and model/capability/AP lookup are substitutes. The original MD5
Init/Update/Final/Transform also execute and are checked against hashlib. Raw
synthetic native records deliberately contain nonzero padding. This isolates
checksum serialization; it is not a Go Config adapter or live firmware run.
"""
import hashlib
import itertools
import json
from pathlib import Path
from unicorn.mips_const import (UC_MIPS_REG_A0, UC_MIPS_REG_A1, UC_MIPS_REG_A2,
                                UC_MIPS_REG_PC, UC_MIPS_REG_RA, UC_MIPS_REG_SP, UC_MIPS_REG_V0, UC_MIPS_REG_T9)
from audit_callback_dispatch import ROUTINES as LIST_ROUTINES
from audit_four_round_paths import IMAGES
from audit_hdap_paths import SYM, vm, execute
from audit_mobility_firmware import ELF32BE

ROOT = Path(__file__).resolve().parents[1]
NAMES = ['rdmngr_init', 'uac_wservice_init', 'apmngr_callback_register',
         'apmngr_callback_proc', 'apmngr_checksum_caculate',
         'rdmngr_checksum_update_cb', 'rdmngr_for_each_entry_bind_ap',
         'rdmngr_db_for_each_entry_bind_ap', 'rdmngr_for_each_entry_checksum_calc',
         'rate_db_get_for_md5', '_uac_wserv_checksum_update_cb',
         'uac_wservice_for_each_entry_bind_ap', 'wserv_db_for_each_entry_bind_ap',
         '_uac_wserv_for_each_entry_checksum_calc', 'wserv_db_ip_checksum_calc',
         'MD5_Init', 'MD5_Update', 'MD5_Final', 'Transform']
OBJECTS = {f[3]: int(f[0], 16) for l in (ROOT / 'firmware/usr/sbin/uac_symbol_obj').read_text().splitlines() if len(f := l.split()) == 4}
LIST = [r for r in LIST_ROUTINES if r[0] >= 0x51ad90 and r[0] < 0x51b208 or r[0] in (0x4081b0, 0x408680, 0x4086b0, 0x408170)]


def pattern(n, seed):
    return bytes((seed + i * 13) & 255 for i in range(n))


class Checksum:
    def __init__(self, elf, role=0, cap43=False, cap63=False, cap65=False, mlo=False, mask=3, support_ac=True):
        self.m = m = vm(elf, NAMES)
        def run(address, *args):
            for reg, value in zip((UC_MIPS_REG_A0, UC_MIPS_REG_A1, UC_MIPS_REG_A2), args):
                m.u.reg_write(reg, value)
            m.u.reg_write(UC_MIPS_REG_RA, 0x1ffff0)
            m.u.reg_write(UC_MIPS_REG_SP, 0x1f0000)
            m.u.emu_start(address, 0x1ffff0, count=1000000)
            assert m.u.reg_read(UC_MIPS_REG_PC) == 0x1ffff0
            return m.u.reg_read(UC_MIPS_REG_V0)
        m.run = run
        # Original linked-list bodies/trampolines are also executed, rather
        # than replacing native insertion with a Python sort.
        m.ranges += LIST
        from capstone import Cs, CS_ARCH_MIPS, CS_MODE_MIPS32, CS_MODE_BIG_ENDIAN
        cs = Cs(CS_ARCH_MIPS, CS_MODE_MIPS32 | CS_MODE_BIG_ENDIAN)
        for at, size in LIST:
            code = elf.read(at, size); m.u.mem_write(at, code)
            m.calls.update(int(i.op_str, 16) for i in cs.disasm(code, at) if i.mnemonic == 'jal')
        # Switch tables, initializer strings and original initialized objects.
        for kind, offset, va, _, size, _, _, _ in elf.segments:
            if kind == 1:
                start = max(va, 0x680000)
                if start < va + size:
                    m.u.mem_write(start, elf.read(start, va + size - start))
        self.next = 0x160000
        self.chunks, self.registered, self.executed_substitutes = [], [], set()
        self.finalizing = False
        self.ap = 0x100000
        m.u.mem_write(self.ap, bytes(0x2d8));m.word(self.ap + 0xc, 1);m.word(self.ap + 0x14, role)
        m.u.mem_write(self.ap + 0x10, bytes.fromhex('0001'));m.u.mem_write(self.ap + 0x2d1, b'\x03')
        self.role,self.cap43,self.cap63,self.cap65,self.mlo = role,cap43,cap63,cap65,mlo
        self.mask,self.support_ac = mask,support_ac
        # All initializer services are explicit successful substitutes. Their
        # bodies do not execute; only the two registration-producing initializers.
        allowed = {a for a in m.calls if not any(p <= a < p+n for p,n in m.ranges)}
        # All direct callees outside the selected original routines must be
        # reviewed explicitly; a new firmware call cannot silently return0.
        reviewed = {
            0x406dd0, 0x407230, 0x4073c0, 0x4077b0, 0x407af0,
            0x407df0, 0x407e90, 0x407f00, 0x407f30, 0x407f70, 0x408120,
            0x4081a0, 0x4082a0, 0x4082d0, 0x408450, 0x4084d0, 0x4084e0,
            0x408590, 0x5135a8, 0x51a7a8, 0x51ad88, 0x51eb48,
            0x52a898, 0x52a8d8, 0x5364bc, 0x5398cc, 0x53c080,
            0x541aa4, 0x541abc, 0x541ac8, 0x589da8, 0x599c78, 0x5d5704,
            0x5db850, 0x5e00f0, 0x5e0104, 0x5e8b50, 0x5e8d84, 0x5ea17c,
            0x5eb168, 0x5eb190, 0x5eb584, 0x5ec620, 0x5ee6b4, 0x5f9140,
            0x5f93c8, 0x60a0f0, 0x61358c, 0x613ae8, 0x61a3d0, 0x61a3dc,
            0x61a3f4, 0x61ad64, 0x61ae58, 0x61ae68, 0x61ae70, 0x663b60,
        }
        assert allowed == reviewed, [hex(a) for a in allowed ^ reviewed]
        for at in reviewed:
            m.handlers.setdefault(at, lambda: m.ret(0))
        m.handlers[0x408450] = lambda: m.ret(self.alloc(m.arg(0)))
        m.handlers[0x4082a0] = lambda: m.ret(self.alloc(m.arg(0)*m.arg(1)))
        m.handlers[0x407f00] = lambda: m.ret(0x150000)
        m.handlers[0x51ad88] = lambda: self.list_init(m.arg(0))
        m.handlers[0x408120] = lambda: m.ret(0)  # UCI restores caller defaults.
        m.handlers[0x51eb48] = lambda: (m.word(m.arg(2),120),m.ret(0))
        for name in ['wserv_db_wserv_tbl_exists_in_db','wserv_db_ip_tbl_exists_in_db']:
            m.handlers[SYM[name][0]] = lambda:m.ret(1)
        m.handlers[SYM['apmngr_db_get_ap_max'][0]] = lambda:m.ret(4)
        m.handlers[SYM['apmngr_db_get_template_max'][0]] = lambda:m.ret(0)
        m.handlers[SYM['apmngr_db_get_sensor_max'][0]] = lambda:m.ret(0)
        m.handlers[SYM['rdmngr_profile_get_max_rd_per_ap'][0]] = lambda:m.ret(2)
        m.handlers[SYM['rdmngr_profile_get_max_wlan_per_rd'][0]] = lambda:m.ret(2)
        self.list_init(OBJECTS['g_apmngr_callback_list'])
        # Capture registration inputs at the actual register entry, including
        # original initializer pointers/priorities. No callback descriptors are
        # synthesized by Python.
        from unicorn import UC_HOOK_CODE
        def capture(u, at, size, data):
            if at in reviewed:
                self.executed_substitutes.add(at)
            if at == SYM['apmngr_callback_register'][0]:
                self.registered.append(dict(priority=m.word(m.arg(0)+0x10),checksum=hex(m.word(m.arg(0)+0x34))))
        m.u.hook_add(UC_HOOK_CODE,capture)
        assert execute(m,'rdmngr_init') == 0
        assert execute(m,'uac_wservice_init') == 0
        assert self.registered == [dict(priority=110,checksum='0x613130'),dict(priority=110,checksum='0x5ddcc8')]
        self.prepare()
    def list_init(self, at):
        # The pointer argument is the original list header, and the actual
        # list initializer's body is loaded in LIST above.
        self.m.u.mem_write(at,bytes(12));self.m.word(at,at);self.m.word(at+4,at);self.m.ret(0)
    def alloc(self, size):
        at=self.next;self.next += (size+15)&~15
        assert self.next < 0x1e0000
        self.m.u.mem_write(at,bytes(size));return at
    def prepare(self):
        m=self.m
        # AP/profile lookups and native-ID mapping are explicit substitutes;
        # the following DB iterators and callbacks execute original code.
        m.handlers[SYM['apmngr_db_entry_get_by_id'][0]] = lambda:(m.u.mem_write(m.arg(1),bytes(m.u.mem_read(self.ap,0x2d8))),m.ret(0))
        for name in ['rdmngr_db_get_ap_radio_cnt','uac_wservice_get_ap_radio_cnt']:
            m.handlers[SYM[name][0]] = lambda:m.ret(2)
        m.handlers[SYM['rdmngr_db_generate_rd_idx'][0]] = lambda:m.ret(m.arg(1)-1)
        m.handlers[SYM['rdmngr_db_generate_rd_idx_by_rd_id'][0]] = lambda:m.ret((m.arg(0)&15)-1)
        m.handlers[SYM['rdmngr_db_generate_rd_id'][0]] = lambda:m.ret((m.arg(0)<<4)|m.arg(1))
        m.handlers[SYM['rdmngr_db_generate_ap_id'][0]] = lambda:m.ret(m.arg(0)>>4)
        m.handlers[SYM['apdb_support_11ac_by_id'][0]] = lambda:m.ret(int(self.support_ac))
        m.handlers[SYM['apmngr_db_capacity_support'][0]] = lambda:m.ret(int({43:self.cap43,63:self.cap63,65:self.cap65}.get(m.arg(2),False)))
        m.handlers[SYM['apmngr_db_is_ap_support_ssid_mlo_feature'][0]] = lambda:m.ret(int(self.mlo))
        m.handlers[SYM['_wserv_is_rd_enable'][0]] = lambda:m.ret(int(bool(self.mask & (1<<((m.arg(0)&15)-1)))))
        m.handlers[SYM['wserv_calloc'][0]] = lambda:m.ret(self.alloc(m.arg(0)*m.arg(1)))
        m.word(0x7cc65c,2);m.word(0x7cc650,0x110000)
        self.radios=[]
        for i in range(2):
            b=bytearray(pattern(84,7+i*40));b[:4]=(17+i).to_bytes(4,'big');b[8]=i;b[72]=int(bool(self.mask & (1<<i)))
            self.radios.append(bytes(b));m.u.mem_write(0x111000+i*0x100,bytes(b));m.word(0x110000+i*8+4,0x111000+i*0x100)
        self.rates=pattern(72,53);m.word(OBJECTS['rate_cfg_md5'],0x112000);m.u.mem_write(0x112000,self.rates)
        m.word(0x7cbf04,0x113000);m.word(0x7cbefc,0x115000);m.word(OBJECTS['l_wserv_profile'],4)
        self.services=[];self.bindings=[]
        for i in range(4):
            b=bytearray(pattern(0x205,71+i*23));b[0x11b:0x11f]=(i%2).to_bytes(4,'big');b[0x128:0x12c]=(i%2).to_bytes(4,'big')
            self.services.append(bytes(b));at=0x115000+i*0x21c;m.word(at+12,1);m.u.mem_write(at+16,bytes(b))
        for radio in range(2):
            at=0x113000+radio*12;m.u.mem_write(at,b'\x01');m.word(at+8,0x114000+radio*0x100)
            for slot in range(2):
                index=radio*2+slot;vlan=100+index
                row=bytes([1,0])+index.to_bytes(2,'big')+vlan.to_bytes(2,'big')
                m.u.mem_write(0x114000+radio*0x100+slot*6,row)
                self.bindings.append(dict(radio=radio+1,slot=slot+1,service=index,vlan=vlan))
        m.word(0x7cbf14,0x119000);self.pools=[]
        for i in range(32):
            b=bytearray(pattern(32,99+i));b[0]=int(i in (0,3,31));self.pools.append(bytes(b));m.u.mem_write(0x119000+i*32,bytes(b))
        # Route the imported Init/Final trampolines to their original local
        # definitions. Capture contribution calls but exclude Final's padding.
        def redirect(name):
            m.u.reg_write(UC_MIPS_REG_T9,SYM[name][0])
            m.u.reg_write(UC_MIPS_REG_PC,SYM[name][0])
        m.handlers[0x408590] = lambda:redirect('MD5_Init')
        m.handlers[0x407e90] = lambda:redirect('MD5_Final')
        m.word(0x7597f0,0x407230) # Resolve the original PIC memcpy GOT import to the libc substitute.
        from unicorn import UC_HOOK_CODE
        def md5(u, at, size, data):
            if at == SYM['MD5_Init'][0]:
                self.chunks.clear();self.finalizing=False
            elif at == SYM['MD5_Final'][0]:
                self.finalizing=True
            elif at == SYM['MD5_Update'][0] and not self.finalizing:
                self.chunks.append(bytes(m.u.mem_read(m.arg(1),m.arg(2))))
        m.u.hook_add(UC_HOOK_CODE,md5)
    def run(self):
        result=execute(self.m,'apmngr_checksum_caculate',self.ap)
        assert result == 0
        assert bytes(self.m.u.mem_read(self.ap+0x29a,16)) == hashlib.md5(b''.join(self.chunks)).digest()
        return dict(role=self.role,cap43=self.cap43,cap63=self.cap63,cap65=self.cap65,mlo=self.mlo,radio_mask=self.mask,support_ac=self.support_ac,
                    chunks=[b.hex() for b in self.chunks],md5=bytes(self.m.u.mem_read(self.ap+0x29a,16)).hex())


def main():
    path,digest=IMAGES['v4'];elf=ELF32BE(ROOT/path,digest)
    rows=[]
    for role,cap43,cap63,cap65,mlo,mask,ac in itertools.product((0,5,6),(False,True),(False,True),(False,True),(False,True),(0,1,2,3),(False,True)):
        m=Checksum(elf,role,cap43,cap63,cap65,mlo,mask,ac);rows.append(m.run())
    anchors=[dict(name=n,address=hex(SYM[n][0]),size=SYM[n][1],sha256=hashlib.sha256(elf.read(*SYM[n])).hexdigest()) for n in NAMES]
    print(json.dumps(dict(scope=__doc__,binary_sha256=digest,anchors=anchors,list_anchors=[dict(name=next((name for name,(at,_) in SYM.items() if at==a),'list_trampoline_'+hex(a)),address=hex(a),size=n,sha256=hashlib.sha256(elf.read(a,n)).hexdigest()) for a,n in LIST],registrations=m.registered,
                         substitutes=[dict(address=hex(a),name=next((name for name,(at,_) in SYM.items() if at==a),'libc_or_service_import')) for a in sorted(m.executed_substitutes)],
                         fixture=dict(radios=[b.hex() for b in m.radios],rates=m.rates.hex(),services=[b.hex() for b in m.services],bindings=m.bindings,pools=[b.hex() for b in m.pools],region=3),rows=rows),indent=2))


if __name__=='__main__':main()
