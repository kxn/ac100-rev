#!/usr/bin/env python3
"""Execute V4 IP restore, native DB edits, ID FIFO and checksum contribution.

Original instructions own SQL field parsing, the 20-byte IP object layout,
load/add/delete/modify/status changes, the ID constructor/cost/fix/alloc/free
and list collection. SQLite iteration, allocator memory allocation,
locks and libc string/integer/memory/inet_pton calls are substitutes; the IP
parser's original PIC body and prefix execute with explicit libc GOT bindings.
Snapshots enter the original IP checksum/registered MD5 harness with no RF or
WLAN contributions. No full boot, SQL writer, packet sender, driver or AP runs.
"""
import hashlib
import itertools
import json
import re
import socket
from pathlib import Path
from unicorn.mips_const import UC_MIPS_REG_A3, UC_MIPS_REG_PC, UC_MIPS_REG_T9

from audit_four_round_paths import IMAGES
from audit_hdap_paths import SYM, execute, vm
from audit_mobility_firmware import ELF32BE
from audit_native_config_checksum import Checksum

ROOT = Path(__file__).resolve().parents[1]
NAMES = ['_ip_for_each_cb', 'uac_ipaddr_convert_str2binary', 'wserv_db_ip_load',
         'wserv_db_ip_add', 'wserv_db_ip_del', 'wserv_db_ip_modify',
         'wserv_db_ip_set_status', 'uac_id_alloc', 'uac_id_free', 'uac_id_cost',
         'uac_id_fix', 'uac_id_new', 'uac_wservice_igmp_white_list_collect']


class IPDatabase:
    def __init__(self, elf, checksum):
        self.m = m = vm(elf, NAMES)
        for kind, offset, va, _, size, _, _, _ in elf.segments:
            if kind == 1:
                m.u.mem_write(va, elf.read(va, size))
        m.ranges.append((0x51a7a8, 8))  # Original PIC t9 prefix.
        self.table, self.next = 0x120000, 0x150000
        m.u.mem_write(self.table, bytes(32*32))
        m.word(0x7cbf14, self.table)
        m.word(0x7cbf10, 0)
        def text(at):
            return bytes(m.u.mem_read(at, 1024)).split(b'\0', 1)[0]
        self.text = text
        def compare(n=None):
            a, b = text(m.arg(0)), text(m.arg(1))
            if n is not None:
                a, b = a[:n], b[:n]
            m.ret((a>b)-(a<b))
        def atoi():
            match = re.match(rb'\s*([+-]?\d+)', text(m.arg(0)))
            m.ret(int(match[1]) if match else 0)
        m.handlers[0x407d10] = compare
        m.handlers[0x407010] = lambda: compare(m.arg(2))
        m.handlers[0x4076d0] = atoi
        def strchr():
            found = (text(m.arg(0))+b'\0').find(bytes([m.arg(1)&255]))
            m.ret(0 if found < 0 else m.arg(0)+found)
        def inet_pton():
            try:
                packed = socket.inet_pton(m.arg(0), text(m.arg(1)).decode())
            except (OSError, UnicodeError):
                m.ret(0)
            else:
                m.u.mem_write(m.arg(2), packed); m.ret(1)
        m.handlers[0x109100], m.handlers[0x109200] = strchr, inet_pton
        # uac_id_new uses BAL (not JAL) to its local allocation imports.
        from capstone import Cs, CS_ARCH_MIPS, CS_MODE_MIPS32, CS_MODE_BIG_ENDIAN
        cs = Cs(CS_ARCH_MIPS, CS_MODE_MIPS32 | CS_MODE_BIG_ENDIAN)
        at, size = SYM['uac_id_new']
        branches = {int(i.op_str, 16) for i in cs.disasm(elf.read(at, size), at) if i.mnemonic == 'bal'}
        assert branches == {0x51deac, 0x51dfd4}
        m.calls.update(branches)
        def malloc():
            size = m.arg(0); at = self.next; self.next += (size+15)&~15
            assert self.next < 0x180000
            m.u.mem_write(at, bytes([0xa5])*size); m.ret(at)
        m.handlers[0x51deac], m.handlers[0x51dfd4] = malloc, lambda: m.ret(0)
        # Explicitly bind the parser's original PIC libc imports.
        gp = 0x761100
        m.word(gp-0x7958, 0x4073c0)
        m.word(gp-0x7890, 0x109100)
        m.word(gp-0x7b08, 0x109200)
        for at, name in [(0x4085b0, 'uac_id_alloc'), (0x4080f0, 'uac_id_free'),
                         (0x408440, 'uac_id_cost')]:
            def redirect(name=name):
                m.u.reg_write(UC_MIPS_REG_T9, SYM[name][0])
                m.u.reg_write(UC_MIPS_REG_PC, SYM[name][0])
            m.handlers[at] = redirect
        direct = {a for a in m.calls if not any(p <= a < p+n for p, n in m.ranges)}
        reviewed = {0x406dd0, 0x407010, 0x407230, 0x4076d0, 0x407930,
                    0x407d10, 0x407f30, 0x4080f0, 0x4082d0, 0x408440,
                    0x4085b0, 0x589da8, 0x51deac, 0x51dfd4}
        assert direct == reviewed, [hex(a) for a in direct ^ reviewed]
        self.reset_allocator()
        self.checksum, self.heap = checksum, checksum.next

    def reset_allocator(self):
        m = self.m
        m.u.reg_write(UC_MIPS_REG_T9, SYM['uac_id_new'][0])
        self.allocator = execute(m, 'uac_id_new', 32)
        assert self.allocator != 0
        m.word(0x7cbf0c, self.allocator)

    def restore(self, columns):
        m = self.m
        values, names = 0x102000, 0x103000
        for i, (key, value) in enumerate(columns.items()):
            kp, vp = 0x110000+i*512, 0x114000+i*512
            m.u.mem_write(kp, key.encode()+b'\0'); m.word(names+i*4, kp)
            m.word(values+i*4, 0 if value is None else vp)
            if value is not None:
                m.u.mem_write(vp, value.encode()+b'\0')
        m.u.reg_write(UC_MIPS_REG_A3, names)
        return execute(m, '_ip_for_each_cb', 0, len(columns), values)

    def record(self, slot, ip, relay=0, enabled=1):
        m = self.m; at, source = 0x104000, 0x105000
        m.u.mem_write(at, bytes(28)); m.word(at, slot & 0xffffffff)
        m.u.mem_write(source, ip.encode()+b'\0')
        m.u.reg_write(UC_MIPS_REG_T9, SYM['uac_ipaddr_convert_str2binary'][0])
        execute(m, 'uac_ipaddr_convert_str2binary', source, at+4)
        m.u.mem_write(at+24, bytes([relay & 255, enabled, 0, 0]))
        return at

    def fix(self, rebuild=False):
        m = self.m
        if rebuild:
            self.reset_allocator()
            for slot in range(32):
                if m.u.mem_read(self.table+slot*32, 1)[0]:
                    execute(m, 'uac_id_cost', self.allocator, slot)
        execute(m, 'uac_id_fix', self.allocator)

    def snapshot(self):
        m = self.m
        table = bytes(m.u.mem_read(self.table, 1024))
        active = [dict(slot=i, record=table[i*32+4:i*32+32].hex())
                  for i in range(32) if table[i*32]]
        head, count = m.word(self.allocator+8), m.word(self.allocator+20)
        queue = m.word(self.allocator)
        free = [m.word(queue+((head+i)%32)*4) for i in range(32-count)]
        assert all(0 <= i < 32 for i in free) and len(set(free)) == len(free)
        assert set(free).isdisjoint(r['slot'] for r in active)
        assert len(active)+len(free) == 32
        m.u.mem_write(0x106000, bytes(896)); m.u.mem_write(0x107000, b'\0')
        assert execute(m, 'uac_wservice_igmp_white_list_collect', 0x106000, 0x107000) == 0
        n = m.u.mem_read(0x107000, 1)[0]
        collected = [bytes(m.u.mem_read(0x106000+i*28, 28)).hex() for i in range(n)]
        check = self.checksum
        check.m.u.mem_write(0x119000, table); check.next = self.heap
        digest = check.run()
        return dict(active=active, free=free, collected=collected, md5=digest['md5'], chunks=digest['chunks'])


def main():
    path, digest = IMAGES['v4']; elf = ELF32BE(ROOT/path, digest)
    checksum = Checksum(elf, cap43=True, mask=0)
    rows = []
    for slot, ip, relay, enabled in itertools.product((0, 7, 31), ('239.1.2.3', 'ff02::1234'),
                                                     ('0', '1', '257', '-1', 'on'), ('on', 'off', '1', 'true', 'ON')):
        db = IPDatabase(elf, checksum)
        columns = dict(id=str(slot), ip_addr=ip, relay=relay, enable=enabled)
        result = db.restore(columns); assert result == 0
        db.fix(); rows.append(dict(kind='normal', columns=columns, result=result, **db.snapshot()))
    for key in ('id', 'ip_addr', 'relay', 'enable', 'ignored_column'):
        db = IPDatabase(elf, checksum)
        columns = dict(id='3', ip_addr='239.1.2.3', relay='1', enable='on'); columns[key] = None
        result = db.restore(columns); assert result == 1
        rows.append(dict(kind='null', columns=columns, result=result, **db.snapshot()))
    for slot in ('-1', '32'):
        db = IPDatabase(elf, checksum); columns = dict(id=slot, ip_addr='239.1.2.3', relay='1', enable='on')
        result = db.restore(columns); assert result == 1
        rows.append(dict(kind='invalid_slot', columns=columns, result=result, **db.snapshot()))
    for ip in ('::ffff:ef01:203', '::ffff:239.1.2.3', 'not-an-ip'):
        db = IPDatabase(elf, checksum); columns = dict(id='7', ip_addr=ip, relay='1', enable='on')
        result = db.restore(columns); assert result == 0
        db.fix(); rows.append(dict(kind='address_edge', columns=columns, result=result, **db.snapshot()))
    traces = []
    for used in ([], [0, 3, 31], [1, 7, 15, 30], list(range(32))):
        db = IPDatabase(elf, checksum)
        for i in used:
            assert db.restore(dict(id=str(i), ip_addr=f'239.2.0.{i+1}', relay=str(i%2), enable='on')) == 0
        if used:
            # These bytes are preserved by set_status but replaced by a
            # complete modify input. Nonzero data exposes the distinction.
            db.m.u.mem_write(db.table+used[-1]*32+30, b'\xa5\x5a')
        db.fix(); initial = db.snapshot(); operations = []
        sequence = [('delete', used[0])] if used else []
        sequence += [('add', 0), ('add', 0), ('rebuild', 0), ('add', 0)]
        for i, (kind, slot) in enumerate(sequence):
            if kind == 'delete':
                result = execute(db.m, 'wserv_db_ip_del', slot); op = dict(kind=kind, slot=slot)
            elif kind == 'rebuild':
                db.fix(True); result = 0; op = dict(kind=kind)
            else:
                ip = f'239.3.0.{i+1}'; at = db.record(0xffffffff, ip, 1, 1)
                result = execute(db.m, 'wserv_db_ip_add', at); op = dict(kind=kind, ip=ip, relay=1, enabled=True)
            operations.append(dict(**op, result=result, **db.snapshot()))
        target = db.snapshot()['active'][-1]['slot']
        for kind in ('status', 'status_same', 'modify', 'modify_same'):
            if kind.startswith('status'):
                result = execute(db.m, 'wserv_db_ip_set_status', target, 0)
                op = dict(kind=kind, slot=target, enabled=False)
            else:
                at = db.record(target, 'ff02::abcd', 0, 1)
                result = execute(db.m, 'wserv_db_ip_modify', at)
                op = dict(kind=kind, slot=target, ip='ff02::abcd', relay=0, enabled=True)
            assert result == int(kind.endswith('_same'))
            operations.append(dict(**op, result=result, **db.snapshot()))
        if used == [0, 3, 31]:
            # Wrap both ring indices repeatedly and interleave startup's
            # cost/fix rebuild with the live deletion/allocation sequence.
            for i in range(64):
                active = db.snapshot()['active']; target = active[(i*7)%len(active)]['slot']
                result = execute(db.m, 'wserv_db_ip_del', target); assert result == 0
                operations.append(dict(kind='delete', slot=target, result=result, **db.snapshot()))
                ip = f'239.4.0.{i+1}'; at = db.record(0xffffffff, ip, i%2, 1)
                result = execute(db.m, 'wserv_db_ip_add', at); assert result < 32
                operations.append(dict(kind='add', ip=ip, relay=i%2, enabled=True, result=result, **db.snapshot()))
                if i%8 == 7:
                    db.fix(True)
                    operations.append(dict(kind='rebuild', result=0, **db.snapshot()))
        traces.append(dict(used=used, initial=initial, operations=operations))
    anchors = [dict(name=n, address=hex(SYM[n][0]), size=SYM[n][1], sha256=hashlib.sha256(elf.read(*SYM[n])).hexdigest()) for n in NAMES]
    print(json.dumps(dict(scope=__doc__, binary_sha256=digest, anchors=anchors, rows=rows, traces=traces), indent=2))


if __name__ == '__main__':
    main()
