#!/usr/bin/env python3
"""Execute the original checksum chain on typed-adapter integration inputs.

Reuse pinned native SQL WLAN records and native rate projection records, with
two RF source records, crossed per-radio bindings and occupied enabled/disabled
IP rows. Actual registration, iterators, contributions and MD5 run in MIPS;
the inherited harness' explicit model/DB/allocator substitutes remain in use.
These 48 selected combinations are not a live controller or driver execution.
"""
import hashlib
import itertools
import json
from pathlib import Path

from audit_four_round_paths import IMAGES
from audit_mobility_firmware import ELF32BE
from audit_native_config_checksum import Checksum

ROOT = Path(__file__).resolve().parents[1]


def main():
    paths = ['docs/native-config-checksum-evidence.json', 'docs/native-wlan-record-lifecycle-evidence.json', 'docs/native-rate-projection-evidence.json']
    raw, wlan, rates = [json.loads((ROOT / p).read_text()) for p in paths]
    services = [wlan['sql'][0], next(r for r in wlan['sql'] if r['columns']['encryption'] == '1' and r['columns']['enable'] == 'off')]
    bindings = [dict(radio=1, slot=1, service=0, vlan=100), dict(radio=1, slot=2, service=1, vlan=200),
                dict(radio=2, slot=1, service=1, vlan=300), dict(radio=2, slot=2, service=0, vlan=400)]
    ips = [dict(id='0', ip_addr='239.1.2.3', relay='1', enable='on'), dict(id='5', ip_addr='ff02::1', relay='0', enable='off')]
    path, digest = IMAGES['v4']
    elf = ELF32BE(ROOT / path, digest)
    rows = []
    for role, capabilities, toggle in itertools.product((0, 5, 6), range(8), range(2)):
        mask = (capabilities + toggle) % 4
        m = Checksum(elf, role=role, cap43=bool(capabilities & 1), cap63=bool(capabilities & 2), cap65=bool(capabilities & 4), mlo=bool(toggle), mask=mask, support_ac=True)
        for i, source in enumerate(raw['fixture']['radios']):
            b = bytearray.fromhex(source)
            b[72] = int(bool(mask & (1 << i)))
            m.m.u.mem_write(0x111000 + i * 0x100, bytes(b))
        m.m.u.mem_write(0x112000, bytes.fromhex(rates['rows'][0]['native_rate_record']))
        for i, service in enumerate(services):
            m.m.u.mem_write(0x115000 + i * 0x21c + 16, bytes.fromhex(service['record']))
        for b in bindings:
            row = bytes([1, 0]) + b['service'].to_bytes(2, 'big') + b['vlan'].to_bytes(2, 'big')
            m.m.u.mem_write(0x114000 + (b['radio'] - 1) * 0x100 + (b['slot'] - 1) * 6, row)
        m.m.u.mem_write(0x119000, bytes(32 * 32))
        for ip in ips:
            slot = int(ip['id'])
            record = bytearray(32)
            record[0] = 1
            record[4:8] = slot.to_bytes(4, 'big')
            if slot == 0:
                record[8] = 1
                record[12:16] = bytes([239, 1, 2, 3])
            else:
                record[8] = 2
                record[12:28] = bytes.fromhex('ff020000000000000000000000000001')
            record[28], record[29] = int(ip['relay']), int(ip['enable'] == 'on')
            m.m.u.mem_write(0x119000 + slot * 32, bytes(record))
        rows.append(m.run())
    print(json.dumps(dict(scope=__doc__, binary_sha256=digest,
        inputs={p: hashlib.sha256((ROOT / p).read_bytes()).hexdigest() for p in paths},
        fixture=dict(radios=raw['fixture']['radios'], services=[s['columns'] for s in services], rate_policy=rates['rows'][0]['policy'], bindings=bindings, ips=ips, region=3), rows=rows), indent=2))


if __name__ == '__main__':
    main()
