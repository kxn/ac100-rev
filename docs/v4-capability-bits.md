# V4 support-capacity bitmap (0x32)

2026-12-07：当前Join无条件发送32；V4默认值加模块注册结果为 `ef67ffdf 8f3a1e67 000abfee 00000000`。8f由general58门控，子表顺序95/2/44。下面模块归属表为历史静态索引，产品是否保留以[当前报告](ac-dynamic-path-review-20261207.md)为准；表内已接入项的具体分支见当前合同。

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
| 4 | multi_link | 已接入，见当前合同 |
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
| 0x2c | mesh | 已接入，见当前合同 |
| 0x31 | nms_report/passthrough | 已接入，见当前合同 |
| 0x33 | multi_link | 已接入，见当前合同 |
| 0x34 | sensor | no |
| 0x35 | wsta_roam | yes |
| 0x38 | wstation | yes |
| 0x39 | rdmngr | yes |
| 0x3f | wservice | yes |

Word 2 (bits 64..95) and word 3 (bits 96..127):

| bit | module | uacgo |
| --- | --- | --- |
| 0x42 | wsta_roam | yes |
| 0x43 | mesh | 已接入，见当前合同 |
| 0x48 | wsta_roam | yes |
| 0x4b | tdcp | 已接入，见当前合同 |
| 0x4c | tdcp | 已接入，见当前合同 |

## 与现网及V6的区别

V4种子与模块注册后四个word为 `ef67ffdf 8f3a1e67 000abfee 00000000`。现网1.4.4或V6的额外高位不混入此V4基准；不能用不同版本的现场bitmap代替注册入口取证。

## Emission rule（2026-12-07）

`_apmngr_pkt_join_req_listen@555d80`无条件添加public32，不以AP是否发送32为门控。8f查general58（word1 bit26）；1b查general74（word2 bit10）。8f按模块初始化首次注册顺序95、2、44生成，值分别为02、03、27。

当前程序保留该V4协议基准位图以对齐交互；这不表示重新启用了先前排除的Portal/WIPS/远程审计模块。能力位的协议输出、实际业务产品范围、AP自身能力筛选分别记录，不能互相代替。
