#!/usr/bin/env python3
"""Execute V4 multicast cache setter and the full radio packet builder.

The original setter, rate getters, mandatory promotion/removal, and packet
builder execute. Native rate_cfg is checked unchanged. Model/AP/capability
lookup and packet containers/assembly are terminal substitutes, inherited
from audit_rate_projection; no transport, ACK, timer or driver executes.
"""
import copy
import hashlib
import json
from audit_rate_projection import ROOT, IMAGES, ELF32BE, SYM, functions, fixtures, run

def main():
    path,digest=IMAGES['v4'];elf=ELF32BE(ROOT/path,digest);names=functions(elf)
    policies=fixtures()[:3]
    edge=copy.deepcopy(policies[0])
    for family in ('11a','11b','11g'):
        edge[family]['basic_mbps']+=edge[family]['supported_mbps']
        edge[family]['supported_mbps']=[]
    policies.append(edge)
    rows=[run(elf,names,p,band,True,False,multicast=rate,cap43=cap)
          for p in policies for rate in [(1,6),(11,54),(134,280),(255,255)]
          for cap in (False,True) for band in (0,1)]
    anchors=[dict(name=n,address=hex(SYM[n][0]),size=SYM[n][1],sha256=hashlib.sha256(elf.read(*SYM[n])).hexdigest()) for n in names+['rdmngr_set_multi_rate']]
    print(json.dumps(dict(scope=__doc__,binary_sha256=digest,anchors=anchors,rows=rows),indent=2))

if __name__=='__main__':main()
