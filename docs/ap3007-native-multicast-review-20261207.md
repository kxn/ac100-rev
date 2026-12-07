# 3007 原生组播接口、驱动及 AC 透传核验

基准为现场对应的 TL-XAP3007GC-PoE/DC 易展版 1.0、1.0.12 Build20220530 Rel37773。此次没有修改现网、启用 Telnet、调用 AP setter、启动第二台 AC 或部署 uacgo。

## 结论

1. **普通工作模式下，原生 DMS 每次重载 VAP 时已经尝试设置 `mcastenhance=5`。** 不能再仅根据 CAPWAP 白名单入口缺失，推断这台 AP 没有组播转单播。
2. 固件会启动 `mcsd`，并具备 `qca-mcs` 成员学习 → `mcsd` 接口成员表 → 本机 Netlink → UMAC → 主机/NSS 转发的完整静态调用链。现场是否正常运行、成员是否学到、硬件表是否同步，本轮没有实机读取或抓包证明。
3. **没有找到已注册的标准原生 JSON 设置入口可以从 AC 直接设置这个驱动开关或 HMMC 表。** TDCP 透传交给 AP 数据模型处理，不会自动执行 `iwpriv`、Shell 或任意驱动 Netlink。向不存在的 `wireless.mcast_global_config`、`mcast_white_list` 等节点发 JSON，不能替代真实 setter。此结论针对已核验的模型和调用路径，不把搜索不到字符串当成“任何隐藏接口均不存在”的证明。
4. 驱动另有支持 IPv4 掩码的 **HMMC 表，每个 pdev 最多 8 项**；但命中后按该 VAP 的 peer 列表复制，**不会按该频道的 IGMP 订阅者筛选接收者**。把整个 IPTV 段放进去可能增加空口复制量。它与 AC 的 32 项静态白名单不同。
5. `mcastenhance=6` 配合 `igmpmcasten=1` 也是编译存在的路径；后一个开关负责 IGMP/MLD **控制报文**转单播，不能据此宣称所有 IPTV UDP 数据都自动转单播。DMS 重载仍会设置模式 5；模式不是 6 时驱动隐式关闭这个附属开关。

## 原生入口到驱动

| 环节 | 匹配固件中的证据 | 行为 |
| --- | --- | --- |
| 配置重载 | DMS `wlanProfileReloadAll@304ad0` → `miscWlanVapConfig@30ad0c` | 非校准模式准备 VAP，传入参数 94、值 5 |
| 驱动 setter | DMS `305fec` → `305d94` | vendor 命令 0x4a，载荷为 32 位参数值；不是 JSON action |
| 参数名 | UMAC `.rodata+925c` 的 WEXT 参数记录 | 94=`mcastenhance`；711=`igmpmcasten` |
| 参数翻译 | UMAC `ieee80211_ucfg_setparam` | 94 → `wlan_set_param(...,0x43,value)`；711 → `...0x184,value` |
| 模式设置 | UMAC `.text+2b174` | 支持 0、5、6；经 datapath 回调记录 vdev 模式 |
| IGMP 开关 | qca_ol `ol_ath_vap_set_param@.text+1d908` | 开启 0x184 要求模式 6；写入 context `+a418`、`+1` 并同步硬件 |
| 数据转发 | UMAC `dp_me_mcast_convert@.text+193348` → `dp_me_convert_ucast` | 按成员表及源地址过滤生成目的 MAC 列表；模式 6 走 AMSDU |

本轮在 Unicorn 中执行 `miscWlanVapConfig` 原始前段：仅把校准检查桩设为普通模式、将 VAP 创建替换为空操作，然后在真实调用 `305fec` **之前**停止。该点寄存器携带参数 94、指向值 5 的指针；未创建 VAP、未发送 Netlink。这验证代码分支，不是现场 ioctl 的成功返回。

## 动态学习与转发

`etc/rc.d/S75mcsd` 指向 `etc/init.d/mcsd`，后者设置 `enabled=1`，生成 `/tmp/mcs.conf` 并启动 `/usr/sbin/mcsd -d -C ...`；无线设备为 `wifi0,wifi1`，模块自动加载列表包含 `qca-mcs`。

`mcsd` 的 `mcManagerMCProcess@6904` 调用 `WLAN5G_UpdateForwardTable@929c` / `WLAN2G_UpdateForwardTable@94bc`，发送 AF_NETLINK、protocol **31**、消息 type **7**，flags 携带接口索引。这里的地址均为 ELF 零基址；本轮 mcsd Ghidra 项目的显示地址需减 0x10000。

UMAC `tp_mcs_init_netlink@.text+101500` 注册 protocol31；`tp_mcs_nl_receive@.text+101180` 按接口找到 vdev，取锁后调用 `dp_me_update_mcast_table@.text+192ad8`，再按设备配置调用 NSS 回调。qca_ol 的 `osif_nss_vdev_me_update_hifitlb@.text+6b8a0` 遍历组及成员，向 NSS 建组、更新成员并切换 snooping 表。

动态接口表有 **64 个组、每组 8 个成员节点**：`AddIFEntry@62d0` 的组数上限为 0x40；`AddIFMember@63e0` 的成员上限为 8；记录为 `group key[20] + count[4] + 8×member[72] = 600` 字节，总长 `4 + 64×600 = 0x9604`，与 Netlink 发送和驱动复制上限相符。这是每接口动态表的编译容量，不是整台 AP 的终端上限，也不要求预先写入全部频道目录。

若现场仍有大量无线组播，需要核对 `mcsd` 是否存活、桥 MDB 是否学到正确接收端、VAP/NSS 表是否同步，以及未订阅流的策略。静态反编译不能确认这些现场状态。

## HMMC、deny-list 与本机工具

UMAC `ieee80211_ucfg_me_list@.text+691c` 的操作 15/16/17 对应添加/删除/显示；列表选择为 0 时操作 HMMC，非 0 时操作 deny-list。两表均支持地址/掩码、最多 8 项，相同地址更新掩码。

`dp_add_hmmc@.text+193b3c` 写入 `pdev+e4` 数量、`+e8/+ec` 地址和掩码；分类函数 `.text+192518` 比较 `(目的地址 & 掩码) == 基地址`。deny-list 先匹配，HMMC 后匹配，不能混淆。

HMMC 命中后，经 `.text+19312c`、common ops `+188` 获取当前 VAP peer MAC 列表，最多 64 个。wifi_3_0 的 `.rel.data+2880` 重定位为 `dp_get_peer_mac_list@.text+2e59c`，common ops 起点为 `.data+26f8`；`+118/+120` 也分别对应 pdev/vdev context getter。peer getter 遍历 vdev peer 链，排除已删除记录，没有按组地址查订阅表。

**旧 ioctl 名字容易误导：** `set_me_denyentry` 存在，但其下层 `wlan_set_me_denyentry@.text+2ad08` 只是返回 0 的 8 字节空函数。有效的 cfg80211 ME-list handler 是另一条入口；返回成功不代表名单生效。

AP 也带有 `mcsctl`，其帮助列出桥 snooping、ACL、MDB 查询与掩码配置。这个本机程序的桥表也不是 HMMC 或 AC 白名单；`convertall` 帮助涉及 UDP 与全部报文的范围，不能理解成“为所有无线终端开启 IPTV 转单播”。

后续若在隔离环境或已有授权的 AP 本机控制台查看，可先用以下只读命令。**本轮均未向现网执行**，接口名需按实际设备确认：

```sh
ps | grep '[m]csd'
cat /tmp/mcs.conf
iwpriv ath0 g_mcastenhance
iwpriv ath0 g_igmpmcasten
mcsctl -g br-lan mdbtbl 64
mcsctl -g br-lan acltbl 32
```

getter 名取自该固件 WEXT 表，`mcsctl` 命令来自匹配二进制的帮助。若具体接口只开放 cfg80211，须改用其 getter；WEXT 查询失败不能直接解释成功能关闭。没有启用控制台或写入设置。

## 可重复核验

[证据清单](ap-multicast-evidence.json)固定 DMS、UMAC、qca_ol、wifi_3_0、mcsd 及原 AC 的完整 SHA256、相关代码和配置资源；[检查器](../tools/audit_ap_multicast.py)核验摘要、datapath 回调重定位，并执行 AP 能力/vendor 初始化、DMS 默认设置前段、HMMC 插入与包分类原始指令。

HMMC 覆盖掩码更新、8/9 项边界、命中/不命中及 deny-list 优先，共 5 个包分类用例；context getter 和内存清零使用本地桩。没有启动固件服务、内核模块或 socket；不验证 NSS 实物、无线空口或 IPTV 长期负载。
