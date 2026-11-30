# V4 support-capacity bitmap (0x32)

Source: `apmngr_support_capacity_init@0x52a9a4` seeds `cap_supp` with
`0x20001900`, `0x00c000c04`, `0x000aa6e2`; each module calls
`apmngr_support_capacity_register(bit)`. `apmngr_support_capacity_get@0x52a7ec`
copies four words into the Join response.

## Bit map

Word 0 (bits 0..31):

| bit | module | uacgo |
| --- | --- | --- |
| 0 | wstation | yes |
| 1 | rdmngr | yes |
| 2 | wportal | no |
| 3 | band_navigation | yes |
| 4 | multi_link | partial |
| 6 | wstation | yes |
| 7 | wportal | no |
| 9 | rdmngr | yes |
| 10 | rdmngr | yes |
| 0x0d | wservice | yes |
| 0x0e | storm | yes |
| 0x0f | dhcp | yes |
| 0x10 | arp | yes |
| 0x11 | wservice | yes |
| 0x12 | wsta_roam | yes |
| 0x15 | rdmngr | yes |
| 0x16 | wstation | yes |
| 0x18 | stats | yes |
| 0x19 | wsta_roam | yes |
| 0x1a | wstation | yes |
| 0x1b | rrm | yes |
| 0x1e | dhcp | yes |
| 0x1f | arp | yes |

Word 1 (bits 32..63):

| bit | module | uacgo |
| --- | --- | --- |
| 0x20 | wservice | yes |
| 0x21 | wportal | no |
| 0x25 | lldp | yes |
| 0x26 | rdmngr | yes |
| 0x29 | audit_client | no |
| 0x2c | mesh | partial |
| 0x31 | nms_report/passthrough | partial |
| 0x33 | multi_link | partial |
| 0x34 | sensor | no |
| 0x35 | wsta_roam | yes |
| 0x38 | wstation | yes |
| 0x39 | rdmngr | yes |
| 0x3f | wservice | yes |

Word 2 (bits 64..95) and word 3 (bits 96..127):

| bit | module | uacgo |
| --- | --- | --- |
| 0x42 | wsta_roam | yes |
| 0x43 | mesh | partial |
| 0x48 | wsta_roam | yes |
| 0x4b | tdcp | partial |
| 0x4c | tdcp | partial |

## Cross-check against the live AC

Setting all 39 registered bits on the three seed words yields word 0
`ef67ffdf`, exactly the live Join value.  The live bitmap also has
`0x20000000` in word 1 and `0x98000000` in word 2, plus `0x000000dc` in
word 3; those bits have no `apmngr_support_capacity_register` call in the
decomp export and are not guessed here.

## Emission rule

uacgo must not copy the live value.  A bit may be set only when the module
behind it is actually implemented; `wportal`, `audit_client` and `sensor`
are currently no, `mesh`, `multi_link`, `nms/passthrough` and `tdcp` are
partial.  The registry is documented but not yet emitted by the Join
builder.
