#!/usr/bin/env python3
"""Verify reviewed indirect callback registrations without executing firmware.

The manifest pins the V4 UAC and matching XAP3007 DMS, their registration
literals, GOT slots, listener/descriptor tables, and reviewed code anchors.
A passing result verifies binary evidence identity, not runtime equivalence.
"""
import hashlib
import json
import struct
from pathlib import Path

from audit_ap_reporting import ELF32
from audit_mobility_firmware import ELF32BE

ROOT = Path(__file__).resolve().parents[1]


def verify():
    manifest = json.loads((ROOT / "docs/dynamic-callback-evidence.json").read_text())
    anchors = literals = rows = 0
    for binary in manifest["binaries"]:
        path = ROOT / binary["path"]
        if binary["format"] == "mips-be":
            elf = ELF32BE(path, binary["sha256"])
        else:
            elf = ELF32(path)
        assert hashlib.sha256(elf.data).hexdigest() == binary["sha256"], binary["id"]
        for anchor in binary["anchors"]:
            raw = elf.read(int(anchor["address"], 16), anchor["size"])
            assert hashlib.sha256(raw).hexdigest() == anchor["sha256"], anchor["name"]
            anchors += 1
        for ref in binary.get("relative_literals", []):
            address = (elf.u32(int(ref["literal"], 16)) + int(ref["pc"], 16)) & 0xffffffff
            if "got_literal" in ref:
                address = elf.u32(address + elf.u32(int(ref["got_literal"], 16)))
            assert address == int(ref["target"], 16), ref["name"]
            literals += 1
        for table in binary.get("listener_tables", []):
            address = int(table["address"], 16)
            for i, row in enumerate(table["rows"]):
                actual = struct.unpack("<III", elf.read(address + i * 12, 12))
                assert actual == (row["module"], row["event"], int(row["callback"], 16)), (table["name"], i)
                rows += 1
        for descriptor in binary.get("vendor_descriptors", []):
            address = int(descriptor["address"], 16)
            assert elf.u32(address + 0x40) == descriptor["private_type"], descriptor["name"]
            for offset, target in descriptor["callbacks"].items():
                assert elf.u32(address + int(offset, 16)) == int(target, 16), descriptor["name"]
                rows += 1
    return dict(binaries=len(manifest["binaries"]), code_anchors=anchors,
                resolved_registration_literals=literals, callback_table_rows=rows,
                original_code_executed=False)


if __name__ == "__main__":
    print(json.dumps(verify()))
