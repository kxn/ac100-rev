#!/usr/bin/env python3
"""Execute original station-report matching and isolated reset visitors.

This is an isolated instruction oracle, not a running AC or radio test.
Reset visitor tests bypass their async wrappers and DO NOT prove full-path
reset semantics. audit_indirect_timer_paths.py demonstrates the wrapper's
pointer-level defect. Keep these leaf tests for field/flag evidence only.
"""
import hashlib
import json
from pathlib import Path
from unicorn.mips_const import UC_MIPS_REG_V1, UC_MIPS_REG_SP

from audit_four_round_paths import IMAGES, Machine
from audit_mobility_firmware import ELF32BE

ROOT = Path(__file__).resolve().parents[1]


def station_report(elf, version):
    address, size, zero, copy, ap_get, sta_get, rssi, update = (
        (0x6736f0, 808, 0x4073c0, 0x407230, 0x53a248, 0x639510, 0x638934, 0x66c750)
        if version == 'v4' else
        (0x7b4a30, 788, 0x8b9c40, 0x8b92e0, 0x5bbc3c, 0x751224, 0x7504b8, 0x7ad90c))
    m = Machine(elf, [(address, size)])
    packet, record, mac = 0x100000, 0x101000, bytes.fromhex('020102030405')
    m.word(packet, 1)
    m.word(packet + 4, record)
    reports, samples = [], []
    m.handlers[zero] = lambda: m.u.mem_write(m.arg(0), bytes(m.arg(2)))
    m.handlers[copy] = lambda: m.u.mem_write(m.arg(0), bytes(m.u.mem_read(m.arg(1), m.arg(2))))
    def on_rssi():
        assert bytes(m.u.mem_read(m.arg(0), 6)) == mac
        samples.append(m.arg(1))
        m.ret(0)
    def on_update():
        assert bytes(m.u.mem_read(m.arg(0), 6)) == mac
        reports.append(bytes(m.u.mem_read(m.arg(0) + 6, 4)))
        m.ret(0)
    m.handlers[rssi] = on_rssi
    m.handlers[update] = on_update
    count = 0
    for ap_exists in (False, True):
        for station_exists in (False, True):
            for current_ap in (1, 2):
                for radio, wlan in ((1, 1), (1, 2), (2, 1), (2, 2)):
                    reports.clear(); samples.clear()
                    m.u.mem_write(record, mac + bytes([radio, wlan, 0, 0, 196]) + bytes(29))
                    def ap_lookup():
                        m.u.mem_write(m.arg(1) + 0x10, bytes.fromhex('0001'))
                        m.ret(0 if ap_exists else -1)
                    def station_lookup():
                        m.word(m.arg(1) + 0x20, current_ap)
                        m.u.mem_write(m.arg(1) + 0x24, bytes([1, 1]))
                        m.ret(0 if station_exists else -1)
                    m.handlers[ap_get] = ap_lookup
                    m.handlers[sta_get] = station_lookup
                    m.run(address, packet, 0x102000, 0x103000)
                    want = ap_exists and station_exists and radio == 1 and wlan == 1
                    assert bool(samples) == bool(reports) == want, (version, ap_exists, station_exists, current_ap, radio, wlan)
                    if want:
                        assert samples == [0xffffffc4]
                        assert reports == [bytes.fromhex('00010101')]
                    count += 1
    return dict(version=version, address=hex(address), size=size,
                sha256=hashlib.sha256(elf.read(address, size)).hexdigest(), vectors=count,
                match='existing MAC and equal radio/WLAN, independent of current AP id')


def retained_location_reset(elf):
    results = []
    for address, size, scope in ((0x66894c, 120, 'ap'), (0x6688c4, 136, 'radio'), (0x66883c, 136, 'wlan')):
        m = Machine(elf, [(address, size)])
        row, location = 0x100000, 0x101000
        m.word(0x758ce4, 900)
        m.handlers[0x407e70] = lambda: m.u.reg_write(UC_MIPS_REG_V1, 100)
        m.u.mem_write(row + 8, bytes.fromhex('00010101'))
        count = 0
        for flags in (0, 1, 2, 8, 255):
            for ap in (1, 2):
                for radio in (1, 2):
                    for wlan in (1, 2):
                        for old_expiry in (0, 500):
                            m.u.mem_write(row + 12, bytes([flags]))
                            m.word(row + 0x40, old_expiry)
                            m.u.mem_write(location, bytes([0, ap, radio, wlan]))
                            m.run(address, row, location)
                            want = ap == 1 and (scope == 'ap' or radio == 1) and (scope != 'wlan' or wlan == 1)
                            assert m.word(row + 0x40) == (1005 if want else old_expiry)
                            assert m.u.mem_read(row + 12, 1)[0] == (flags & 0xfc | 8 if want else flags)
                            count += 1
        results.append(dict(version='v4', address=hex(address), size=size,
                            sha256=hashlib.sha256(elf.read(address, size)).hexdigest(),
                            vectors=count, match=scope + ' LEAF matches inactive retained rows',
                            visitor_only=True, async_wrapper_equivalence=False))
    return results


def current_working_set(elf):
    address, size = 0x613fe8, 968
    m = Machine(elf, [(address, size)])
    captured, writes, locks = [], [], []
    def target():
        m.word(m.arg(1) + 8, 1)  # one eligible AP
        m.ret(0)
    def lock():
        locks.append(True)
        m.ret(0)
    def unlock():
        assert locks.pop()
        m.ret(0)
    def copy():
        assert locks and m.arg(1) == 0x7cc5f8 and m.arg(2) == 24
        m.u.mem_write(m.arg(0), bytes(m.u.mem_read(m.arg(1), 24)))
    def add():
        sp = m.u.reg_read(UC_MIPS_REG_SP)
        assert m.word(sp + 16) == 0x66
        captured.append(bytes(m.u.mem_read(m.word(sp + 20), 24)))
        m.ret(0)
    def send():
        writes.append(m.arg(2))
        m.ret(0)
    m.handlers.update({0x536828: target, 0x587ec4: lambda: m.ret(0x104000),
                       0x588488: lambda: m.ret(0x105000), 0x4082d0: lock,
                       0x407f30: unlock, 0x407230: copy, 0x5886f8: add, 0x59ada8: send})
    for ch in (6, 11, 36, 149):
        words = [0] * 6
        words[ch >> 5] = 1 << (ch & 31)
        payload = b''.join(w.to_bytes(4, 'big') for w in words)
        m.u.mem_write(0x7cc5f8, payload)
        assert m.run(address, 1) == 0
        assert captured[-1] == payload and writes[-1] == 0 and not locks
    return dict(version='v4', address=hex(address), size=size,
                sha256=hashlib.sha256(elf.read(address, size)).hexdigest(), vectors=4,
                match='copy current working set under lock and submit once without ACK')


if __name__ == '__main__':
    results = []
    for version, (path, sha) in IMAGES.items():
        result = station_report(ELF32BE(ROOT / path, sha), version)
        result['binary_sha256'] = sha
        results.append(result)
    path, sha = IMAGES['v4']
    for result in retained_location_reset(ELF32BE(ROOT / path, sha)):
        result['binary_sha256'] = sha
        results.append(result)
    result = current_working_set(ELF32BE(ROOT / path, sha))
    result['binary_sha256'] = sha
    results.append(result)
    print(json.dumps(dict(scope=__doc__, routines=results,
                          vectors=sum(r['vectors'] for r in results), sockets_opened=0), indent=2))
