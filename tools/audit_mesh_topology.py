#!/usr/bin/env python3
"""Execute pinned V4 Mesh DB PAP updates and recursive child traversal.

Original mesh_db_ap_entry_add and _mesh_db_foreach_add_child own record
checks/writes and preorder. Lists, locks, allocation, logging and capacity
are explicit substitutes. Fixture entries are synthetic. No packet listener,
AP/driver, SQL daemon or network is run.
"""
import hashlib
import json
from pathlib import Path

from unicorn.mips_const import UC_MIPS_REG_A3
from audit_four_round_paths import IMAGES
from audit_hdap_paths import SYM
from audit_mobility_firmware import ELF32BE
from audit_region_edit import fixture, execute, trap

ROOT = Path(__file__).resolve().parents[1]
ADD = 'mesh_db_ap_entry_add'
WALK = '_mesh_db_foreach_add_child'
DELETE = 'mesh_db_ap_entry_delete'


def scenario(elf, operations):
    m = fixture(elf, [ADD, WALK, DELETE])
    slots, data, output = 0x160000, 0x170000, 0x171000
    m.word(0x767f6c, slots)
    nodes = {i: 0x161000+i*0x100 for i in range(1, 6)}
    lists = {nodes[i]+32: [] for i in nodes}
    lists[output] = []
    allocation = 0x180000

    def alloc():
        nonlocal allocation
        allocation += 0x100
        m.ret(allocation)

    def append():
        head, node = m.arg(0), m.arg(1)
        assert not any(node in items for items in lists.values())
        lists.setdefault(head, []).append(node)
        m.ret(0)

    def unlink():
        for items in lists.values():
            if m.arg(0) in items:
                items.remove(m.arg(0))
                m.ret(0)
                return
        raise AssertionError(('unlinked node', hex(m.arg(0))))

    def next_node():
        for items in lists.values():
            if m.arg(0) in items:
                index = items.index(m.arg(0))+1
                m.ret(items[index] if index < len(items) else 0)
                return
        raise AssertionError(('next node', hex(m.arg(0))))

    for i, at in nodes.items():
        parent = 1 if i in (2, 3) else 2 if i == 4 else 3 if i == 5 else 1
        m.u.mem_write(slots+i*8, b'\1')
        m.word(slots+i*8+4, at)
        m.u.mem_write(at+12, i.to_bytes(2, 'big'))
        m.word(at+16, int(i == 1))
        m.u.mem_write(at+20, (1).to_bytes(2, 'big')+parent.to_bytes(2, 'big'))
        if i != 1:
            lists[nodes[parent]+32].append(at)
    m.handlers[SYM['apmngr_db_get_ap_max'][0]] = lambda: m.ret(64)
    m.handlers[0x408450] = alloc
    m.handlers[0x51ad88] = lambda: (lists.setdefault(m.arg(0), []), m.ret(0))
    m.handlers[0x4081b0] = lambda: m.ret(next(iter(lists.get(m.arg(0), [])), 0))
    m.handlers[0x4086b0] = append
    m.handlers[0x408500] = unlink
    m.handlers[0x408680] = next_node
    m.handlers[0x407df0] = lambda: m.ret(0)
    m.handlers[0x408060] = lambda: m.ret(0)  # timer cancellation (fixture has none)
    trap(m)

    def traversal(root=1):
        lists[output] = []
        m.u.reg_write(UC_MIPS_REG_A3, 0)
        status = execute(m, WALK, root, 0, output)
        assert status == 0
        return [int.from_bytes(m.u.mem_read(n+12, 2), 'big') for n in lists[output]]

    before = traversal()
    results = []
    for node, parent, update, wireless, rate in operations:
        m.u.mem_write(data, b'\0\1'+parent.to_bytes(2, 'big')+bytes([wireless])+b'\0'*3+rate.to_bytes(4, 'big'))
        m.u.reg_write(UC_MIPS_REG_A3, update)
        status = execute(m, DELETE, node) if update == -1 else execute(m, ADD, node, 0, data)
        at = nodes[node]
        results.append(dict(node=node, parent=parent, update=update, result=status,
                            cap=int.from_bytes(m.u.mem_read(at+20, 2), 'big'),
                            pap=int.from_bytes(m.u.mem_read(at+22, 2), 'big'),
                            wireless=m.u.mem_read(at+24, 1)[0], rate=m.word(at+28),
                            parents={i: int.from_bytes(m.u.mem_read(p+22, 2), 'big') for i,p in nodes.items() if m.u.mem_read(slots+i*8,1)[0]},
                            preorder=traversal()))
    return dict(operations=operations, before=before, results=results)


def main():
    path, digest = IMAGES['v4']
    elf = ELF32BE(ROOT/path, digest)
    names = [ADD, WALK, 'mesh_db_ap_entry_delete', '_mesh_ap_entry_init_from_ap_entry', 'mesh_db_init',
             '_mesh_pkt_wtp_event_req_listen']
    anchors = [dict(name=n, address=hex(SYM[n][0]), size=SYM[n][1],
                    sha256=hashlib.sha256(elf.read(*SYM[n])).hexdigest()) for n in names]
    rows = [scenario(elf, ops) for ops in [
        [(4, 3, 1, 2, 1000)],
        [(4, 3, 0, 2, 1000)],
        [(4, 2, 1, 1, 100)],
        [(4, 3, 1, 2, 1000), (4, 2, 1, 1, 100)],
        [(2, 3, 1, 2, 2000)],
        [(4, 3, 1, 2, 1000), (4, 3, 0, 1, 10), (4, 3, 1, 1, 200)],
        [(2, 1, -1, 0, 0)],
        [(4, 3, 1, 2, 1000), (3, 1, -1, 0, 0)],
    ]]
    assert all(r['before'] == [2, 4, 3, 5] for r in rows)
    assert rows[0]['results'][0]['preorder'] == [2, 3, 5, 4]
    assert rows[1]['results'][0]['pap'] == 2 and rows[1]['results'][0]['rate'] == 0
    assert rows[2]['results'][0]['preorder'] == [2, 4, 3, 5]
    assert rows[4]['results'][0]['preorder'] == [3, 5, 2, 4]
    assert rows[6]['results'][0]['preorder'] == [3, 5, 4]
    assert rows[7]['results'][1]['preorder'] == [2, 5, 4]
    print(json.dumps(dict(scope=__doc__, binary_sha256=digest, anchors=anchors, rows=rows), indent=2))


if __name__ == '__main__':
    main()
