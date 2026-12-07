# AC 动态路径对齐与 AP 状态接口（2026-12-07）

本次对 uacgo 保留的 AC 功能逐链复核并修改实现，重点覆盖发送队列、原厂监听器顺序、主备配置状态、射频及 Mesh 间接回调。以 V4 1.4.3 为行为基准，按用户要求忽略现网 1.4.4 的小版本差异。没有切换现网 AC，没有启动生产 CAPWAP 监听，没有部署这些修改。

核查起点为 `85d4eca`。旧文档曾把 ELF `.data` 中测试报文当作生产应答，把部分旁路 TDCP 配置当作原厂射频路径；这些依据已纠正。协议编码、监听器可达性、状态变化和发送生命周期分别验证，不能用“存在解析器”代替处理逻辑。

> 后续完整入口反查又发现并修正了生产Wservice应答、单FSM定时器、standby兜底及Mesh传输/子设备主备回调；当前结论见[追加复核](ac-entry-callback-reaudit-20261207.md)。此前“空WLAN列表必须下发”的结论已撤回：1e是AP存量清单，必须按上报和cap4/51分支处理。

## 版本与证据

| 对象 | 依据 |
| --- | --- |
| 现网原厂 AC | 只读确认 TL-AC100 4.0，1.4.4 Build20240911 Rel.65759n |
| V4 行为基准 | 1.4.3 Build240715 Rel.80898n，SHA256 `ddc30fd8aa14e206eaa119e403a4ada64584bef84020c825b8c579bfa4153c68` |
| V6 对照二进制 | SHA256 `b12d1584fcafda2a71aa9038b41b7e1c5b893b350f3e6edf5105e445d024a912`；仅用于已存在的兼容功能和跨版本对照 |
| 当前在线 AP | TL-XAP3007GC-PoE/DC易展版 1.0，1.0.12 Build20220530 Rel.37773 |
| 同版本 AP DMS | SHA256 `18a94b5513a50f71151c6a95b8871125fa2b641000f9b14c0a95690dee75ff51`；Ghidra 项目 `xap3007-zero` |

[功能索引](uac-web-parity-map.json)覆盖 23 个原厂控制器模块、18 条保留功能链及全部 Go 生产文件。[行为合同](uac-web-behavior-contracts.json)关联原厂函数指纹、当前 Go 符号和实际执行的具名测试。两份文件的旧 `firmware` 字段标识 V6 基础资料；`active_behavior_reference` 明确当前 V4 基准，不能混为同一个版本。

## 接入、命令与重传

| 原有差异 | 修正后行为与源依据 |
| --- | --- |
| Discovery/Join/Config 按 `.data` 示例拼接 | 依据生产 listener 重建：Join 在全链前预置 public21；无条件发32，general58 才发8f，general74 才发1b；子能力按注册顺序95、2、44；删除测试专用字段。`serv_mngr_handle@599368`、`_apmngr_pkt_join_req_listen@555d80` |
| Config 把 private3d 当 AP 名称，软件位图和 ACPDT 内容错误 | 3d 为64字节账号+64字节密码；定时器使用该AP的配置并立即更新AC watchdog；private26 mask6f/value2e，均衡在第二个BE32字；ACPDT独立在200运行，1e按AP存量报告与cap4/51处理，不下发期望SSID清单 |
| 控制地址尾部被当成 UDP 端口 | 实际为已进入主链路的活跃AP数量；加入中的新会话和standby不计入 |
| 响应自行周期重传 | 原厂缓存响应，只在收到相同请求时重放；`ac_msg_handle@59270c`。分片发送队列不能解释成ACK重传队列 |
| 接入失败仍进入业务回调或继续回应 | Change State非零结果先进入FSM失败路径，不调用业务监听器；拒绝Join不发应答，结果7保留等待状态，其余拆会话。`ac_packet_is_right@5904a4`与`ac_msg_handle@59270c` |
| ACK未校验便进入业务监听器 | 先匹配pending序号、消息类型、结果，再分发有状态监听器；重复或旧ACK不改变新事务 |
| 调用方4秒超时撤销已入队命令 | 队列接收后由会话持有请求；调用方停止等待不会撤销原厂仍会执行的重传或打乱FIFO；断线仍终止 |
| 部分控制函数绕过统一队列 | LED、Reset、配置、统计、漫游、校时、JSON RPC、Mesh均共享每个物理CAP的不可变FIFO，并固定AP身份及连接epoch |
| 所有msg7均按同样方式等待和重传 | 59漫游结果、66/c0工作信道是单次无ACK通知；57漫游控制仍要求ACK。普通ACK请求重传受cap11控制，参数取物理CAP；private86固定间隔、零次重试及退避上限分别处理 |
| RUN期间缺升级/Reset门禁 | 首次15进入镜像忙状态，后续普通配置被门禁阻止；Reset17进入RESET，18应答删除会话；单次Reset写出后删除。JoinWait只接受3 |

生产发送链为：`serv_packet_send@59ada8` → `local_serv_packet_send@59a474` → `local_serv_packet_send_single@5994f0` → `cw_send_pkt_retransmit_set@588380` → `ac_send_packet_response_need@590548` / `ac_send_packet_retrans_need@590590` → FSM事件。不是仅凭报文类型猜测ACK语义。

## 主备、配置校验与持久化

`_multi_link_pkt_wtp_evt_req_listen@664354` 比较的是**控制器配置marker**，不是与AP上一次报告比较。已把预期checksum与观察值分开，并在接受private41配置命令时保存到 `config-checksums.json`。连续两次相同的旧checksum仍然不匹配，不会误当成已同步。

cap4分支要求private40，未声明主链路的AP不参与配置、漫游/RRM/工作信道集合；cap51分支可由报告进入master处理，并回答85。cap4的checksum-only报告不回答85；切换master的返回3/4和末尾changed=1按原厂处理，不把返回4当成消费标记。主链路变化即时触发配置同步。

`ap-identities.json`保存唯一AP编号及型号，重连/重启不会重复套用首次模板；从旧清单迁移时修复多个EntryID=0的冲突。Discovery仅对源代码允许的根CAP-XVR/router授权角色建立条目，普通AP/封装子AP在Join注册。型号协商首个51按版本、厂商、flags、必需射频字段校验；原始报告、准确硬件/固件键、FF默认固件及7f/90 RRST保存到 `apdb-reported.json`。型号0分配使用原厂 `uac_hash_update@5194d4`，不使用CRC替代。

升级重连在Join listener即比较软件版本字节，不必等RUN；相同FirmwareID不能冒充普通AP的软件版本一致，router/XVR及已校验大镜像保留源代码的确认例外。

## 漫游、射频及驱动间接回调

| 路径 | 当前处理 |
| --- | --- |
| V4候选准备 `48847c/488b7c` | 无BSTM站点在前，有BSTM在后，各组保留报告顺序；BSTM估速-1剔除，RSSI表入口有意产生的未知率-1仍按V4排序 |
| private25上报 `6143f0` | 仅首个25；radio在AP数量内，mode<14，255归零；使用rcInf全局合法信道/50dBm表及APDB逻辑最大功率，不能误用cap38物理RRM功率上限 |
| 驱动改变实际信道 | `rdmngr_callback_proc(4,...)` → `_wsta_roam_rd_chnl_changed_by_subdev@485e48`先更新工作集合再判断共同信道；实际报告覆盖配置值，未知/禁用/离线移除旧贡献 |
| 工作信道66/c0 | AP状态、射频报告、配置变化即时异步唤醒；c0按逻辑服务和AP本地WLAN槽位生成；完整内容+连接epoch去重；创建WLAN完成后再通知，不污染配置checksum |
| 射频重初始化 `62978c` | 只用原厂CAPWAP配置路径；OFF和完整ON连续入队，禁止在中间checkpoint OFF或人为等待1秒；关闭只发admin-state2。双频优选同样走3a，不按TDCP模型查询选择写通道 |
| private8d校时 | 漂移超阈值后83 TDCP校时，共享ACK/FIFO及全局非零事务ID，删除旁路重传计时器 |

AP端从注册表追踪而不是按函数名串联：

| 入口/注册 | 实际回调链 |
| --- | --- |
| `mesh_event_sock_init@17b2e0` | AF_NETLINK/protocol23 → `17a2a0` → RSSI `1780b4`、rate `1780fc`、BTM `1780cc` → `event_do_notify(0xc/0xf/0xd)` |
| `wss_sta_event_register@19188c` | 0xc→`190c48`，0xf→`190000`，0xd→`191184`；共13个订阅地址核对 |
| RSSI crossing | `mdCreateEvent(1,6)` → entry表`3d5450`项6 `18f4f0` →方向事件6/7 → `entry_dispatch@18efd8` → module2表`3d550c` |
| rate crossing | `mdCreateEvent(1,7)` → `18f43c` →方向事件8/9 → module2独立处理器 |
| FIT周期回调 | `wss_steer_start@199954`注册1000ms的`1a13a4` → ioctl读取RSSI → WSS低信号模型 → event34/sub0 |
| 低信号上报 | `smart_roam_register@9cd74`订阅34 → `9c330` → `CWManageLowRssiStaList@a6ba8` → 本地ffff00 → `CWWTPManageGenericRunMessage@70788` → assembler`67e4c` → msg9/private58 |
| 工作信道下行 | descriptor`3d0784` setter`99154` → event2c/type5/sub1 → `mapdCapwapMsgCallBk@153404` → `wss_channel_list_notify@18bf2c` → md6/0 → `192650` |
| 漫游结果下行 | descriptor`3d0b48` setter`98480` → event2c/type5/sub4 → `wss_candidate_list_notify@18c04c` |

`eventMngNetlinkFunc@1f19f4`与`staRoamEventIndicate@1fbdc8`属于另一条NMS上报，不能当作上述58入口。用户态注册链已闭合；没有声称穷尽内核里每种事件的生成条件。

## Mesh 数据库及间接回调

Mesh策略、根CAP、直接父节点和连接状态从临时Session移到可跨连接查找的数据库视图。回调查其他AP不再用TryLock失败等同离线，避免持锁回调时误判正在运行的子AP。

- Join76/sub10是 `flag + 父MAC`，并非子MAC。封装Discovery使用父CAP传输回包，不创建子会话或改变父FSM。
- 76/sub16是计数加每项13字节的重操作报告，原先的81字节是另一类发现记录；按状态/策略分成pair2和unpair9，经ACK队列发送。
- enable15、临时许可20、成员add8/delete19经过统一队列。拓扑6/7只修改同CAP的已知节点，不凭遥测创建AP。
- RE换CAP时给旧CAP删成员、新CAP加成员；其原有孩子留在旧CAP。CAP变RE时清除旧子树并断开固定旧会话，晚到状态不能把它复活。
- 角色变化开启原厂1800秒临时RE漫游窗口，向CAP子树发送14；定时器按generation防旧回调，期满按全局AutoAdd恢复。
- Config5只下发凭据：条件1b、密码f、回传a；RUN按成员11、enable15、auto14、回传模式17顺序发独立请求，不在每次首次RUN重复Config凭据。
- 射频联动按频段内序号映射；2射频CAP/3射频RE依据回传模式、信道域复制/保留，模式和带宽按子AP能力降级，最大客户端数钳制；保留子AP无关字段。父配置、角色和子AP状态的变化进入同一配置重算路径。

## 验证方法与边界

正常Go测试使用临时UDP端口、合成AP和固定输入，不启动原厂服务。`audit_v4_pure_functions.py`另在Unicorn内存中执行**固定摘要的原厂MIPS指令**：4个纯叶函数41组向量，以及9个FSM收发门禁558组向量；输入结构及返回哨兵为合成数据，网络socket为0。这找出了Go此前JoinWait额外接受0的差异，现已修正。

可重复执行：

```sh
cd uacgo
go test ./... -count=1
go test -race ./... -count=1
go vet ./...
CGO_ENABLED=0 go build -o ../.local/ac100/alignment-20261207/acd ./cmd/acd
cd ..
python3 tools/check_parity_map.py --verify-firmware
python3 tools/check_behavior_contracts.py --verify-firmware --run-tests
python3 tools/audit_v4_pure_functions.py
python3 tools/audit_dynamic_callbacks.py
python3 tools/audit_dynamic_paths.py
python3 tools/audit_v4_reference.py
python3 tools/audit_ap_reporting.py
```

上一轮检查记录：`go test ./... -count=1`通过16个包、723个测试项（包含子测试；2项显式跳过，不计为通过）；全量`-race`、`go vet`、纯Go构建及全部管理页JavaScript语法检查通过。76项合同的295个具名测试实际执行通过；AP只读工具2项单测通过。Mesh策略重启恢复与接入失败分支均已包含在最终全量竞态回归。

指纹清单包含AC/AP二进制、168个代码/数据锚点、19处相对指针注册及49项回调表。指纹只校验来源，具名测试只覆盖实际执行输入；跳过的V6分支不计作V4执行证据。

本次处理的是uacgo现有产品范围内的AC行为；此前已排除的RADIUS/Portal/WIPS传感器/远程审计/云及原AC Linux主机服务没有重新启用。保留已有的PMK空输出修正、跨站点陈旧候选修正和射频NACK后恢复WLAN保证；它们是明确的健壮性差异。控制器身份/绑定IP来自当前独立程序配置，不复制原厂写死192.168.1.253。Mesh显式成员许可/退役身份仍遵守用户配置。

离线检查不能证明此前现场故障已经消失；本次没有进行真实多AP长期运行/走动漫游或故意触发现场PMK/11r失败。旧2026-11-29至11-30日志418,977条中，34条最终命令超时为24条TDCP、9条射频、1条Reset，没有漫游结果最终超时；不能把已修正差异直接称为旧故障的唯一根因。

## 最新备份与配置导入

已从原厂 `system.download_conf` 下载、解密转换最新备份：4条AP记录、8路射频、7个服务、19个客户端名称，保留V4高性能模式1。私有备份、登录会话及实际查询结果仅保存在忽略目录 `.local/ac100/reaudit-20261207/`，未应用到运行服务。

同时修复导入 `chnl_5g1_set` 时误追加默认信道的问题；回归确保第一/第二5GHz域精确保留，合法配置不会因默认值混入而超限。

## AP 状态查询：受管模式可以通过原厂 AC 透传

实际调用并收到两台在线AP的响应：

```json
{
  "method": "do",
  "apmng_passthrough": {
    "passthrough_to_subdevice": {
      "sub_device_mac": ["02-00-00-00-00-01"],
      "is_first": "true",
      "need_result": "true",
      "request_info": {"method": "get", "network": {"name": "lan_status"}}
    }
  }
}
```

外层请求发往原厂 `/stok=<登录会话>/ds`；`sub_device_mac` 选择真实AP。外层 `do` 是透传操作，内层 `get` 才是AP执行的查询。AC的 `apmng_passthrough.lua` 对接 `ac_passthrough` JCS，AP通过TDCP/private83返回独立结果；Go也已有 `Engine.RequestJSON`，不需要另占一个AC身份。

| AP内层查询 | 本轮结果与意义 |
| --- | --- |
| `device_info.name=info` | 返回型号、硬件/软件版本，已实查 |
| `network.name=lan_status` | 返回 `lan_1.phy_status="1"`，两台都链路up；只表示通断 |
| `network.name=lan` | 返回管理IP/掩码/网关/DNS，已实查 |
| `wireless.table=radio_entry` | 返回射频参数，已实查；读取而不触发扫描/重配 |
| `wireless.table=sta_list` | 返回AP原生客户端表，已实查；原生RSSI/速率单位见[AP上报复核](ap-reporting-review.md) |
| `hosts_info.table=host_info` | 返回主机信息，已实查 |
| `method=do, system.read_logs={page,num_per_page}` | 原AP页面使用的只读日志动作，本轮实查成功；它使用do，不能笼统把所有do认作配置写入，也不能开放任意do给诊断工具 |

已增加固定GET白名单工具 [vendor_ap_readonly.py](../tools/vendor_ap_readonly.py)。无`--ap`时只列AC已有AP；指定AP后默认查询设备信息和LAN链路，支持按profile补查射频/客户端/主机表。密码通过交互输入或`AC_VENDOR_PASSWORD`，不放在命令行或输出中；输出为新建私有JSON文件。

```sh
python3 tools/vendor_ap_readonly.py \
  --url http://192.0.2.1 --username root --ap 1 \
  --profile lan-link --profile radios --profile clients \
  --output .local/ap-readonly-snapshot.json
```

示例地址和AP编号需替换为实际值。工具已使用现有原厂登录会话验证两台AP的8项查询，全部成功；另有2个回归检查内层GET白名单和异步请求按同一ID取结果。它不发送发现、Join或CAPWAP接管报文。

### 关于怀疑的100兆网口

**本轮没有取得两台AP的实际协商速率，不能确认或排除100M。** 同版本3007 DMS的 `lanStatusReadJson@1c497c` 逐端口调用 `linkStatusCheck`，然后把返回值转成 `!=0` 的布尔值写入 `phy_status`，没有速度/双工字段。故这里的`1`不是1Gbps。`network.wan_status`在这两台受管AP上也没有有效的`nego_rate`，不能把其WAN状态当作有线上联状态。

下一步取得确切速度应读取接入交换机相应端口的**当前协商速度/双工**，或在取得AP诊断shell后读取实际物理网口/PHY状态；不要拿管理IP、端口最大能力、Wi-Fi PHY协商值或吞吐测试值代替。对这版3007而言，现有LAN JSON查询缺少该字段已由返回内容和AP生成函数双重确认。shell/驱动的查询方式还需依设备实际网口映射核对，本轮没有开启telnet或改变管理模式。
