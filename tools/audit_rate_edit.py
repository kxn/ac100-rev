#!/usr/bin/env python3
"""Execute native ac_rate SET through its real setters and MD5 transfer.

The original V4 JCS callback, rate DB/RRC writes, rate-position lookup and
MD5-record projection execute. JSON-C object access, locks, libc copies and
logging are explicit substitutes. Any other reached external callee traps;
no AP sender, checksum timer or driver is substituted as a successful call.
The separately hashed V6 Lua producer is reviewed source, not executed Lua.
No socket, controller process, AP, firmware thread or driver runs.
"""
import hashlib
import json
import csv
from capstone import Cs, CS_ARCH_MIPS, CS_MODE_MIPS32, CS_MODE_BIG_ENDIAN
from audit_four_round_paths import IMAGES
from audit_hdap_paths import SYM, execute, vm
from audit_mobility_firmware import ELF32BE
from audit_rate_projection import ROOT, OBJECTS, fixtures, raw_database

EXTERNALS = {row[2]: int(row[0], 16) for row in
             csv.reader((ROOT / 'ghidra-export/index.csv').open())
             if int(row[0], 16) < 0x410000 and int(row[1]) == 16}


def functions(elf):
    names = {'jcs_callback_rate_set', 'transfer_rcc_db_to_rcc_md5',
             'transfer_rate_db_to_rate_md5', 'rate_position_get'}
    by_addr = {at: name for name, (at, _) in SYM.items()}
    cs = Cs(CS_ARCH_MIPS, CS_MODE_MIPS32 | CS_MODE_BIG_ENDIAN)
    while True:
        before = set(names)
        for name in before:
            at, size = SYM[name]
            for ins in cs.disasm(elf.read(at, size), at):
                if ins.mnemonic in ('jal', 'j', 'b'):
                    child = by_addr.get(int(ins.op_str, 16), '')
                    if child.startswith(('rate_db_', 'rrc_')):
                        names.add(child)
        if names == before:
            return sorted(names)


def payload(policy):
    out = {}
    for family in ('11a', '11b', '11g'):
        p = policy[family]
        out['rate_' + family] = {
            family + '_base': [int(x * 2) for x in p['basic_mbps']],
            family + '_supp': [int(x * 2) for x in p['supported_mbps']],
            family + '_mult': -1 if p['multicast_mbps'] < 0 else int(p['multicast_mbps'] * 2)}
    for family in ('11n', '11ac', '11ax'):
        out['rate_' + family] = {family + '_base': policy[family]['basic'],
                                 family + '_supp': policy[family]['supported']}
    return out


def run(elf, names, initial, policy, update):
    m = vm(elf, names)
    for kind, _, va, _, size, _, _, _ in elf.segments:
        if kind == 1:
            m.u.mem_write(va, elf.read(va, size))
    m.word(OBJECTS['rate_cfg'], 0x110000)
    m.word(OBJECTS['rate_cfg_md5'], 0x111000)
    m.u.mem_write(0x110000, raw_database(initial))
    objects = {}

    def obj(value):
        at = 0x130000 + len(objects) * 16
        objects[at] = value
        return at

    def cstring(at):
        return bytes(m.u.mem_read(at, 64)).split(b'\0', 1)[0].decode()

    def get():
        value = objects[m.arg(0)].get(cstring(m.arg(1)))
        m.ret(0 if value is None else obj(value))

    def kind():
        value = objects[m.arg(0)]
        m.ret(4 if isinstance(value, dict) else 5 if isinstance(value, list) else 3)

    for name, handler in {
        'json_object_object_get': get,
        'json_object_get_type': kind,
        'json_object_array_length': lambda: m.ret(len(objects[m.arg(0)])),
        'json_object_array_get_idx': lambda: m.ret(obj(objects[m.arg(0)][m.arg(1)])),
        'json_object_object_length': lambda: m.ret(len(objects[m.arg(0)])),
        'json_object_get_int': lambda: m.ret(objects[m.arg(0)]),
    }.items():
        m.handlers[EXTERNALS[name]] = handler
    for at in m.calls - m.handlers.keys():
        if not any(a <= at < a + n for a, n in m.ranges):
            def trap(at=at):
                raise AssertionError(('unreviewed rate edit callee', hex(at)))
            m.handlers[at] = trap
    execute(m, 'jcs_callback_rate_set', obj(update))
    assert bytes(m.u.mem_read(0x110000, 0x1b4)) == raw_database(policy)
    return dict(initial=initial, policy=policy, update=update,
                native_rate_record=bytes(m.u.mem_read(0x111000, 72)).hex())


def main():
    path, digest = IMAGES['v4']
    elf = ELF32BE(ROOT / path, digest)
    names = functions(elf)
    base = fixtures()[0]
    rows = []
    for p in fixtures():
        # The production callback has no N/AC/AX multicast JSON setters.
        for family in ('11n', '11ac', '11ax'):
            p[family]['multicast'] = base[family]['multicast']
        rows.append(run(elf, names, base, p, payload(p)))
    custom = rows[-1]['policy']
    rows.append(run(elf, names, custom, custom, {}))
    partial = json.loads(json.dumps(custom))
    partial['11g']['basic_mbps'] = []
    rows.append(run(elf, names, custom, partial, {'rate_11g': {'11g_base': []}}))
    rows.append(run(elf, names, custom, base, payload(base)))
    lua = ROOT / '.local/ac100/rootfs/usr/lib/lua/luci/controller/admin/apmng_rate.lua'
    anchors = [dict(name=n, address=hex(SYM[n][0]), size=SYM[n][1],
                    sha256=hashlib.sha256(elf.read(*SYM[n])).hexdigest()) for n in names]
    print(json.dumps(dict(scope=__doc__, binary_sha256=digest,
                          lua_producer_sha256=hashlib.sha256(lua.read_bytes()).hexdigest(),
                          anchors=anchors, rows=rows), indent=2))


if __name__ == '__main__':
    main()
