#!/usr/bin/env python3
"""Execute only the original flag1 config-update producers for live AP edits.

Reuses the original base/element/password functions and explicit substitutes
documented by audit_management_master.py. Captures element inputs, not AP
execution; no network, driver, SQL persistence or whole editor runs here.
"""
import hashlib
import json
from audit_four_round_paths import IMAGES
from audit_hdap_paths import SYM
from audit_management_master import master
from audit_mobility_firmware import ELF32BE
from audit_rate_projection import ROOT

def main():
    path,digest=IMAGES['v4'];elf=ELF32BE(ROOT/path,digest)
    rows=[master(elf,fault,role,account,True,edit=True)
          for role in (0,5) for account in (False,True) for fault in ('none','config','echo_interval')]
    rows.append(master(elf,'none',0,True,True,edit=True,web_password=""))
    names=['apmngr_pkt_config_update_request_pkt_send','_apmngr_pkt_element_encap','apmngr_db_is_pack_cfg_changed']
    anchors=[dict(name=n,address=hex(SYM[n][0]),size=SYM[n][1],sha256=hashlib.sha256(elf.read(*SYM[n])).hexdigest()) for n in names]
    print(json.dumps(dict(scope=__doc__,binary_sha256=digest,anchors=anchors,rows=rows),indent=2))

if __name__=='__main__':main()
