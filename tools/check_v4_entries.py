#!/usr/bin/env python3
"""Verify the fresh V4 registration-root review and optional Ghidra export.

Root/target/operand fingerprints establish which callbacks were reviewed,
not exhaustive equivalence of their algorithms. No firmware is executed.
"""
import argparse
import hashlib
import json
from pathlib import Path
from audit_mobility_firmware import ELF32BE

ROOT = Path(__file__).resolve().parents[1]


def verify(references=None):
    m = json.loads((ROOT / 'docs/v4-entry-callback-review.json').read_text())
    elf = ELF32BE(ROOT / m['binary'], m['sha256'])
    source = {}
    for row in m['roots']:
        assert row['classification'] and row['counterparts'], row['name']
        for path in row['counterparts']:
            assert (ROOT / path).is_file(), path
        source[row['name']] = row
    source.update({r['name']: r for r in m['targets']})
    for r in source.values():
        assert hashlib.sha256(elf.read(int(r['address'], 16), r['size'])).hexdigest() == r['sha256'], r['name']
    expected = set()
    for r in m['references']:
        assert r['root'] in source and r['target'] in source, r
        assert elf.read(int(r['instruction'], 16), 4).hex() == r['opcode'], r
        expected.add((r['root'], r['instruction'], r['target'], r['address']))
    if references:
        actual = set()
        for line in Path(references).read_text().splitlines():
            root, at, target, address = line.split('\t')
            if root in {r['name'] for r in m['roots']}:
                actual.add((root, hex(int(at, 16)), target, hex(int(address, 16))))
        assert actual == expected, dict(missing=sorted(expected-actual), new=sorted(actual-expected))
    return dict(registration_roots=len(m['roots']), callback_references=len(expected),
                callback_targets=len(m['targets']), fresh_export_compared=bool(references),
                meaning='Reviewed scoped roots and counterparts; hashes do not prove algorithm equivalence.')


if __name__ == '__main__':
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument('--references')
    print(json.dumps(verify(p.parse_args().references)))
