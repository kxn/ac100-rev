# V4 入口、回调、定时器追加反查（2026-12-07）

最新继续反查配置写入回调与模式切换：已修正配置更新未作废旧ACK批次、旧快照取得新代次、模式参与标记不退出及主链路/角色筛选遗漏。模式切换后连续64次master重发验证普通顺序且不制造新41。当前全量测试及race各880项通过、2项跳过，99项合同/378个具名测试通过。详见文末「配置写入与模式切换回调追加核验」。仍未部署，不能确认完全等价或现场长期稳定。

上一轮主备/重连/定时器交错复查又发现静态配置ACK、前后置master回调、RRM恢复三个并发缺口，已修；Mesh凭据旁路和延迟settlement也纳入同一代次边界。当前全量测试及race各863项通过、2项跳过，99项合同/371个具名测试通过。详见文末「主备重连与定时器交错追加核验」。仍未部署，不能据此确认完全等价或停止原厂AC。

上一轮继续核对上线/重连/主备切换的实际发送阶段：普通初始化改为WLAN/组播之后发55，再发漫游回调的66/c0及57；匹配checksum的master也重发运行控制，重发相同内容不制造新41标记。新增master批次代次与FIFO提交校验，旧ACK不能吞掉新回调，旧worker完成立即唤醒新批次。全量测试及race各849项通过、2项跳过，99项合同/365个具名测试通过；新增18组原指令向量。详见文末「长期漫游与下发时序追加核验」。本轮未部署，实体AP长期效果仍未验证。

前一轮动态生命周期反查已修正同服务跨 AP 的 PMK 错误过期、已接受 ACK 与重传到期的竞态、RSSI 终端老化以及 RD/WLAN 禁用回调。最新结果为全量测试及 race 各778项通过、2项跳过，85项合同/322个具名测试，原厂新增296组指令执行向量；详见文末动态生命周期追加记录。本轮仍未部署。

后续原生接口复查又补齐 private76/sub4/5 子 AP 接入、sub7 退出、主链路 AC 地址下发、legacy/子 router 的 master 回调及 ent 分发语义，并收紧工作信道并发快照。新增详情见文末；3007 组播结论已扩展为[原生接口与驱动报告](ap3007-native-multicast-review-20261207.md)，不能仅因 CAPWAP 白名单缺失推断整个固件没有转单播。

本次从原厂初始化注册根重新导出函数地址引用，再反查 uacgo 的实际接入、生命周期及配置生产者，修正发现的遗漏。基准仍为 V4 1.4.3 `uac`，SHA256 `ddc30fd8aa14e206eaa119e403a4ada64584bef84020c825b8c579bfa4153c68`。现网保持原厂 AC，没有登录修改配置、发送接管报文或部署修改。

## 反查范围与依据

重新在现有 Ghidra 项目执行 `ExportEntryReferences.java`。修正该导出器按外部符号地址识别注册根：针对性分析项目中保留的 `FUN_*` 名称不能导致真实注册入口被静默跳过。

完整初始化/反初始化导出中，保留模块及其基础设施对应 **60个根、363处非流程函数引用、349个目标函数**。清单包含数据库容器、清理线程、平台事件等，不能解释成349个独立业务策略。[入口清单](v4-entry-callback-review.json)记录根/目标函数摘要、注册指令字节、归类及 Go 对应文件；[检查器](../tools/check_v4_entries.py)与本次完整导出比对集合，没有只验证此前清单中已知的行。

AP更新的云版本上报、原AC系统时钟setter、内部UBUS/IPC及既定排除的认证/WIPS等，保留为来源或平台范围，不作为应新开到产品里的AC功能。Go的定时器、FIFO、单一配置源替代原厂线程/SQLite写队列；算法和协议分支分别核对。

## 本次修正

| 入口/原厂行为 | 原Go差异 | 当前处理 |
| --- | --- | --- |
| `cw_fsm_ac_timer_set@59cb34` / `timer_clear@59ca38` | 按timer ID同时保留多个计时器；Stop不能阻止已经启动、正在等AP锁的旧回调 | 单会话单FSM timer，重设即替换，取消/重设增加generation，旧回调不删除或推进新timer；发送重传计时独立 |
| `rdmngr_capwap_callback_cfg_status_request_listen@612030` | Config应答里主动塞08射频、0a速率 | 原函数为空；Config不发送期望RF配置 |
| `rdmngr_capwap_callback_join_req_listen@612038` | Join也主动塞08/0a | 原函数仅处理b2 AX默认值；现沿AP能力归一化保留默认值，不在Join提前发配置 |
| `_uac_wserv_pkt_config_status_req_listener@5e7d08` → `wlan_list_proc@5e78b0` | 把1e当期望SSID清单，并提前塞09/63服务配置 | 1e是AP存量报告：只处理op1且非空；legacy返回op2及上报原清单，cap4/51不删；没有上报不凭空发空删除；RF/服务配置由RUN生产者发送 |
| `cw_priv_wlan_list_parse@5cba28` | 编码count与条数不一致仍被接受 | 按count×33校验载荷；回归使用合法上报，不把.data中声称45字节但仅有41字节的内部样例当生产策略依据 |
| `cw_ac_data_manager_packet_event_process@58b9b8` | 封装子AP只查自己的发送状态，重传耗尽只拆子AP | 子AP15/17对物理CAP门禁映射为7；CAP升级忙时不能绕过；超时交由实际CAP的FSM处理，物理连接关闭后子设备跟随清理 |
| `add_standby_ap@541afc` / `standby_ap_list_thread@533c80` / `hash_node@533dac` | 完全依赖AP自行上报主链路，没有原厂兜底 | Join刷新时间，每10秒扫描；严格超过245秒仍未成为master时进入主链路同步；正常master移除；固定连接对象、generation与关闭处理防旧回调复活 |
| `_multi_link_enter_run_cb@663cf0` / `_multi_link_child_status_set@663af4` | role5封装router未跟随父CAP主备状态 | 首次进入RUN从父CAP视图继承；父CAP后续变化异步更新固定子会话，主链路进入触发重同步；普通无线RE角色保持各自规则 |
| `ac_passthrough_init@50fda4` 注册priority130的master回调 | 仅实现8d漂移，漏主链路建立校时 | 在RF/WLAN/报告生产者之后排入校时，复用全局TDCP ID与ACK FIFO，不等待JSON结果；普通收敛轮询去重，checksum相等的master回调仍触发校时，不重配未变RF |
| 组播relay字段 | UI显示为允许/阻止转发 | 更正为1=单播转发、0=组播转发，停用才不下发；说明32个单IP槽位和不支持网段，目标AP均未声明能力时明确提示 |

上一轮关于“空数据库必须发空1e”的结论已撤回。本次检查的是生产listener及其callee，不再以示例包的存在推导应答行为。[上一轮报告](ac-dynamic-path-review-20261207.md)与旧listener/gap文档已同步纠正。

## 验证

上一轮通过：全量Go测试16个包、745个测试项（含子测试；2项跳过不计为通过）；全量竞态检查、vet、纯Go构建；82项合同的307个具名测试实际执行通过。管理页全部JS语法检查及组播页面渲染语义检查通过；原厂MIPS599组向量、AP两个初始化函数隔离执行与来源摘要核验通过。所有网络回归均使用临时端口与合成AP，没有占用现网5246。

可重复执行：

```sh
python3 tools/check_v4_entries.py --references .local/ac100/alignment-20261207/v4-all-init-references.tsv
python3 tools/check_parity_map.py --verify-firmware
python3 tools/check_behavior_contracts.py --verify-firmware --run-tests
python3 tools/audit_dynamic_callbacks.py
python3 tools/audit_ap_multicast.py
python3 tools/audit_v4_pure_functions.py
python3 tools/audit_roaming_lifetimes.py
python3 tools/audit_reconnect_callbacks.py
python3 tools/audit_four_round_paths.py
python3 tools/audit_convergence_paths.py
python3 tools/audit_indirect_timer_paths.py
python3 tools/audit_callback_dispatch.py
python3 tools/audit_master_send_order.py
go -C uacgo test ./... -count=1
go -C uacgo test -race ./... -count=1
go -C uacgo vet ./...
```

Ghidra引用、函数摘要和具名回归是不同层次的证据；它们不构成任意输入的形式化等价证明。本次未进行实体AP长期漫游或IPTV空口试验。

## 组播白名单与IPTV

[独立组播证据](ap-multicast-evidence.json)及[AP原始初始化指令核验](../tools/audit_ap_multicast.py)支持以下结论：

| 问题 | 已确认结论 |
| --- | --- |
| 一个地址占一条吗 | 是。AC表固定32个槽位，IPv4或IPv6各占一项；停用项仍占AC配置槽位 |
| 报文如何编码 | private74：BE32数量，随后每项`relay8 + IP类型8 + IPv4[4]/IPv6[16]`，分别6或18字节；没有prefix、mask或起止地址字段 |
| 能按网段加吗 | 此接口不支持。仅在Go页面允许CIDR而展开，并不能绕过32槽位；本次明确拒绝网段输入，没有把数百个地址压成无法识别的报文 |
| relay=0是否阻止 | 否。原厂页面明确0=组播转发、1=单播转发；原Go的允许/阻止标签错误，已修正，既有JSON字段和值保持不变 |
| 当前3007能装32条吗 | **不能这样承诺。这版固件未实现该CAPWAP配置入口。** 1.0.12 Build20220530 Rel.37773对应DMS不声明general43，且初始化后的vendor表70/71/72/73/74均为空 |
| AP通用网页为什么写32 | 共用`ap-mini.js`含32条UI常量及组播页面，但显示受`mcast_enhance_support`控制；不能据静态网页资源断言具体编译版本的后端已启用 |

对匹配DMS（SHA256 `18a94b5513a50f71151c6a95b8871125fa2b641000f9b14c0a95690dee75ff51`）在Unicorn中执行原始 `CWWTPGetAPCapabilities@81040` 与 `vendorPayloadsInit@7d540`：输出四个能力word为 `cf45e8ef 062a1427 00000724 00000000`；general43为0，private74处理器指针为0。对照46风暴抑制与66工作信道的指针非0，排除了整个表未初始化的误判。只对memset和日志使用本地桩，原“能力支持”叶函数也执行原始指令；没有运行固件服务或打开网络socket。

驱动UMAC中确实有组播转单播函数；另有一个最多8项、带掩码参数的deny-list。但它不是AC的32项白名单，不能据此把AC网段下发功能接到那里。本次没有找到该白名单入口通往这些驱动函数的路径，也没有用驱动函数存在来冒充可配置支持。

IPTV的节目总数不等于同时订阅的组播组数量。支持动态IGMP成员学习/组播转单播的完整路径，通常按正在订阅的组和接收者处理，无需把整套频道目录都放入静态白名单。对当前固件，应先把“上游向AP泛洪未订阅流”与“AP对实际订阅流的空口转发方式”分开判断；前者可在后续隔离环境检查交换机IGMP Snooping、查询器与IPTV VLAN，后者不能靠本次解除Go条数限制解决。本轮未改变任何现网组播配置。

## 原生接口追查后的追加修正

此次继续顺着 `serv_mngr_handle` → `serv_mngr_handle_for_child`、`serv_ent_handle`、`_multi_link_status_switch` 的实际调用链核验，没有只看初始化表中的函数名。

| 原厂路径 | 追加修正与验证 |
| --- | --- |
| `_multi_link_status_switch@6632bc` → `apmngr_pkt_ac_ipaddr_pkt_send@55a844` | 每次 master 回调前，general34 的 AP 先排入独立 ACK 的 msg7，包含 public1e IPv4 与 public36 IPv6；缺失地址族写零，绑定接口的 IPv6 仅取原厂筛选的 2000::/3。checksum 匹配、重复 cap51 报告也不能漏发；测试用回调生成的后续命令验证地址 ACK 的 FIFO 屏障 |
| `_multi_link_enter_run_cb@663cf0` | legacy 强制 master、role5 子 router 首次继承父 CAP master 时，也必须执行 master 回调；以前只更新了状态，回调可能遗漏 |
| `apmngr_multilink_switch_to_master@52d47c` | 与RF/WLAN的changed条件不同，AP管理配置每次master都发送。后续下发时序核验发现这不只限于管理/校时：55、57等运行控制也必须重发；当前已扩展失效范围并加代次保护，相同运行重发不触发新41。见文末追加记录。 |
| `serv_mngr_handle_for_child@598a54` | private76/sub4 的 MAC6+普通 TLV 调用 Join 注册链，成功后子设备直接进入 RUN，sub5 携带应答；这不是原有 private75 封装传输。role5 按父 CAP 状态及原有 checksum 返回 private40=2/3/4，缺 checksum 不凭空添加；不创建独立 Echo timer |
| 同函数 sub7/op1 分支 | 从现有 CAP 移除对应子连接，触发 reset/关闭旧 epoch；不能关闭其他 CAP 的设备。CAP 关闭也清理其子会话 |
| `serv_ent_handle@598998` | 原厂忽略每个回调的返回值，继续遍历全部优先级；Go 以前在 false 时提前停止。已改为全链执行，并验证 80/100/130 顺序及失败后继续 |
| 工作信道回调并发 | 原厂 RD 更新及工作信道生产者是串行链；Go 的快照计算与去重入队之间曾释放管理锁，旧快照可能晚于新快照下发。现在计算、预留签名及 FIFO 入队处于同一临界区，并发回归验证信道不会回退或重复 |

private 子 AP 处理先验证 CAP 的 FSM/序号/重复请求，再执行子设备链；单独的入站串行锁避免持有父 CAP 锁再等待子锁，从而与已有子命令发送的锁顺序冲突。重复事件使用父响应缓存，不会再次注册或触发子设备 RUN/master。新路径继续使用独立程序已经存在的设备许可及连接 epoch 边界。

上一轮原生接口修正验证：**16 个包全量测试通过，754 个测试项通过、2 项跳过；全量 race、vet、纯 Go 构建通过；84 项行为合同、311 个具名测试实际执行通过。** 回调来源证据为 196 个代码锚点；初始化根仍为 60 个、363 处引用、349 个目标。组播核验额外执行 DMS 默认 setter 的原始前段及驱动 HMMC 插入/分类函数；未启动固件服务或访问现网 AP setter。

上一轮构建：`.local/ac100/alignment-20261207/acd-native-reviewed`，SHA256 `f454cc51b086d3a45bc7f032e48e280904d84bfc346909e6f9d210d980dc08ea`。测试及来源摘要在同目录 `native-path-*` 文件中。代码未部署，实体 AP 的长期漫游、IPTV/NSS 与空口行为仍未实测；本报告不把覆盖清单或合成会话测试表述成任意输入的完全等价证明。


## 动态生命周期追加反查

继续沿完整入口导出的实际 callee 及表内回调核对，发现并修正以下差异。基准仍是上述 V4 镜像；V6 仅用于检查同一 PMK 分支的一致性，没有用 V6 行为覆盖 V4 策略。

| 原厂实际路径 | 原 Go 差异及当前修正 |
| --- | --- |
| `wsta_db_sta_assoc@63c5e0` → 旧位置 event1 → `wsta_roam_start_delete_timer@4805f8` / `wsta_roam_db_pmk_start_del_timer@4821f4` → 新位置 event0 → `wsta_roam_sta_assoc_callback@47f130` | 原 Go 按缓存来源 AP 判断是否撤销 PMK 删除，同服务跨 AP 漫游会保留过期时间；更换服务又可能遗漏旧位置离开。现在先启动旧位置删除，再以新槽位的逻辑服务 ID 比较；同服务即撤销，不同服务保持删除。直接解析槽位映射，配置未 settlement 时界面 ServiceID 为空也不会误删 PMK。旧 AP 判断的测试及 `v4-parity-audit.md` 中错误描述一并修正。 |
| `ac_msg_handle@59270c` → `cw_ac_retransmit_timer_stop@592648` | 原 Go 的 ACK channel 与 timer channel 同时 ready 时，可能重传甚至把已完成的事务判成最终超时。现在每次重传前检查已接受响应，最终超时与响应接受在同一逻辑会话锁下裁决；子设备最终超时仍归物理 CAP。ACK 与 NACK 均撤销该事务；不匹配响应不能撤销。 |
| `wsta_db_sta_assoc@63c5e0` + `_wsta_idle_timer_handle@63e1dc` + `wsta_db_sta_update_rssi@638934` | 原 Go 只有主动离开/AP 离线清理，遗漏300秒扫描。现只对关联时标记 general capability0、且非 role5 的终端，按独立 RSSI 存活时钟严格大于904秒时释放；不对所有终端粗暴套900秒超时。原有 DB 行的重复关联不重置该时钟，IP、设备和原生成员表刷新也不重置。仅-95到-1的有效 RSSI 刷新，非法值不能保活或覆盖真实信号；52中其他统计仍正常更新。 |
| `_stats_pkt_sta_request@6736f0` 的 MLO 缺测分支 | 原厂给缺测 peer/MLD 写-95也会刷新DB存活。Go继续区分缺测展示值与真实样本，仅补刷新内部存活时钟，避免仍活跃的MLO整组被新老化任务误删。 |
| `_uac_wsta_rd_disable@632a98` / `_uac_wsta_wlan_disable@632904` → `wsta_db_free_wlan_sta@63be18`；`_stats_rd_disable_cb@672c90` / `_stats_rd_enable_cb@672d08` / `_stats_wlan_disable@672e04` | 补齐RD/WLAN关闭及RD临时close/open的站点离开、PMK/统计保留周期、候选ready/BSSID失效。回调在成功入队后执行，不等待AP ACK，提交失败不清记录；按AP epoch、radio、WLAN筛选，MLO按原DB组释放，不能清到其他AP或新连接。没有额外发送原厂这条NULL release callback分支不存在的站点删除报文。 |

原厂 `apmngr_db_capacity_support(AP,1,0)` 的第二参数是能力数量，第三参数0才是能力号；并非 general1。该位只在关联时写入站点标记，role5明确跳过。本轮沿被调函数确认了这一点。

同轮复核而未改变的路径包括：49/58/9c的处理优先级、V4候选非BSTM优先和4条上限、53的全局统计间隔与邻居老化、共同信道仅首次自动种入、ACS先固定预期数量再发送且不因入队失败缩小集合，以及FSM/ACS/Mesh旧定时回调的代次保护。原厂不匹配的合法响应仍可刷新Echo看门狗；Go保留这一行为，同时不让它完成当前命令或执行业务ACK监听器。临时漫游结果记录的10秒寿命/60秒清扫用于结果统计，未误加为漫游策略冷却。

### 原始指令执行证据

新增 [audit_roaming_lifetimes.py](../tools/audit_roaming_lifetimes.py)，在内存隔离的 Unicorn 中执行：

- V4 `47f130` 与 V6 `4d746c` 原关联回调，30组不同AP/radio、服务相同/不同/无效、缓存有无向量，验证按服务撤销删除。
- V4 `638934` 原 RSSI 更新函数，遍历全部256种int8输入；验证仅-95..-1修改RSSI和存活时间，其他值返回失败且不修改。
- V4 `63e1dc` 原老化回调，10组支持位、900/904/905/1200秒边界向量；验证300秒重设、删除及event1通知。

总计新增296组向量。只有被核对的分支执行原指令；数据库、时钟、内存分配及链表依赖使用合成桩，不能把这说成运行了完整原厂AC。VM不启动固件服务、不打开socket、不使用真实密钥。函数和全镜像SHA均固定；关联分支在两版指令中得到相同结论。来源清单现为214个代码锚点、19个注册literal和49条表记录。

### 当前验证与产物

16个包全量测试及全量race分别通过778个测试项（含子测试），各有2项跳过；vet及CGO_ENABLED=0构建通过。85项合同的322个具名测试实际运行通过，来源函数指纹与双向归类通过。完整入口集合仍为60根/363引用/349目标，与完整Ghidra导出集合一致。上一轮599组原MIPS纯函数/FSM门禁向量继续通过。

新增回归覆盖真正的配置生产者：模拟AP阻塞禁用命令ACK时，确认离开回调及PMK删除计时已发生；另测入队失败保持关联、连接代次和槽位范围、同服务跨AP及跨服务清理、904/905边界、RSSI合法性、MLO缺测保活和RD重建后必须等待新54。重传回归覆盖物理AP/子AP、ACK/NACK及错误序号。

最新构建：`.local/ac100/alignment-20261207/acd-dynamic-lifetimes-reviewed`，SHA256 `9b06c360309575daaf7f1a435133fecf015ef8f4761580e86b51d1b627ce9515`。本轮日志和原指令结果为同目录 `lifetime-*` 文件，`lifetime-validation.json`固定测试结果及源码摘要。

本轮没有登录或更改现网，没有启动对现网开放的第二个AC，也未部署构建。已确认的源码差异均已修正；尚未做实体AP长期运行/漫游验证，不能据此断言此前现场故障的根因唯一或现场症状已经消失。


## 异常重连与间接回调追加反查

本轮沿 `_apmngr_pkt_enter_reset_cb@554ae0` / `_apmngr_pkt_enter_run_cb@554d80` 的地址、端口和父CAP核对链，继续追查Go的轮询与回调交错；再从Mesh定时器及FSM拆除callee回查通知、计数和恢复入口。未改变现网配置，也未通过运行完整原厂AC来制造现象。

| 路径 | 已确认差异与修正 |
| --- | --- |
| 原厂按当前端点接受reset/run；Go `APs()` 跨会话锁收集快照后再合并管理库 | 旧快照可能在重连或master/standby回调之后合并，回退ConnectedAt、主备和配置去重状态；空快照还会错误下线刚接入的AP。现在收集前记录每AP revision，合并时只接收期间未变化的身份，额外拒绝更旧连接；实际信道和52/53/58回调同样推进revision，轮询之间也不能倒序覆盖。没有在Manager锁内读取Engine/AP锁，从而避免反向锁序。 |
| 生命周期通知离开Manager锁后进入ClientTable | 连接时间相同并不代表旧的standby/离线通知仍有效。现在ClientTable也记录通知revision，迟到通知不能释放后续master状态里的新关联；连接时间判断继续保护新连接。轮询兜底不再只延长PMK删除时间，而是进入实际终端离开链，包括关联、PMK和统计生命周期。 |
| private25实际信道及52/53/58统计的管理库写入 | `APStatus`值拷贝仍共享底层slice；回调修改可能改变已经导出的读取快照。相关写入改为复制slice后修改，且标记revision。既防旧快照覆盖新驱动事实，也防后来的写入改掉旧快照；覆盖信道、功率、负载及噪声。 |
| `mesh_pkt_tmp_re_roam_timer_start@4c115c` / `_mesh_tmp_re_roam_timer_timeout@4c1018` / `mesh_db_ap_entry_tmp_re_roam_timer_op@4b73bc` | 原Go虽然检查generation，但检查后释放锁，再读全局配置和入队。旧回调可能被新1800秒窗口插入，最终OFF排在新ON后。现在先读取全局配置，再锁内重新核验generation；窗口状态及目标FIFO提交同一临界区，开启也先提交ON再装timer，保持原厂先发包再计时的顺序。配置读取留在mesh锁之外，避免Manager/mesh锁反转。 |
| `cw_fsm_ac_teardown@59d0b0` 与 `cw_fsm_ac_session_delete@59d250` | 原厂自然拆除是清timer、移除会话、ent0、stat_dec、free；Go漏ent0，也没有完整回收Join/RUN占用。现在会话从表中移除后才发布离线及ent0，并回收本会话确实增加的计数，重复关闭不减新AP计数。Reset已发ent2，最终删除不补发ent0。private76逻辑sidecar没有原厂独立CW会话/占用，其sub7退出仍只发ent2，不伪造ent0。 |
| `cw_fsm_ac_data_check_recv_pkt@59dcd0` → `cw_fsm_ac_enter_run@59cfe8` | 普通Configure路径先发enter_run再变更State；DATA_CHECK恢复先变更State=RUN、增加RunCount，再发enter_run。Go原先用“当前还不是RUN”推断进入回调，会漏恢复路径的master通知及role5主备继承。现在显式携带本次进入RUN的标记，保留两条原厂路径自己的状态/计数顺序；普通后续状态上报不冒充进入事件。 |

本轮最初对DTLS alert提出疑点，但继续追到底后没有按猜测修改。`capwap_dtls_fsm_process@597b14` 在已建立状态只把应用数据继续交给CAPWAP；其他记录丢弃。`capwap_ac_session_handle@594168` 与 `capwap_packet_decrypt@595b34` 的错误/非应用分支未直接执行同样的AP拆除链。因此没有新增“收到alert立刻下线”策略，也没有把它计为已确认固件差异。异常重连仍依赖已核对的会话代次和看门狗边界。

### 原指令及交错验证

新增 [audit_reconnect_callbacks.py](../tools/audit_reconnect_callbacks.py) 对V4自然拆除和Reset最终删除函数各执行直接/封装两类内存布局，共4组：确认移除、ent0是否出现、计数回收和free顺序。`cw_fsm_stat_dec` 本体也执行原始指令。内存复制、容器移除、监听器和free使用本地桩，只验证被执行的控制分支，不声称验证了完整原厂运行时。

[audit_v4_pure_functions.py](../tools/audit_v4_pure_functions.py) 新增 `cw_fsm_stat_dec@59cd98` 的15个状态向量：状态7..13回收Join，只有13回收RUN。当前为5个原始叶函数56组向量，另有9个FSM门禁函数558组向量；上一轮PMK/RSSI/老化的296组也重新执行通过。所有原指令核验均在隔离内存中进行，未开socket、未接触现场AP。

新增回归通过可控阻塞制造交错：旧AP快照晚于新连接/主备/信道事实到达；旧standby通知晚于同连接新关联到达；旧Mesh回调停在配置读取中，新ON已提交后再恢复旧回调。验证最终身份、终端归属以及实际出队报文，不仅查看队列或timer对象存在。另测普通Echo/重传耗尽的ent0顺序和全部优先级、Reset只发ent2、重复关闭及未计数连接不减别的AP占用、DATA_CHECK恢复的master回调和standby父CAP下的role5继承。

最终代码验证：**全量普通测试及race各795项通过、2项跳过，16个包通过；vet、CGO_ENABLED=0构建通过。88项合同的333个具名测试实际执行通过。** 固件证据清单现为225个代码锚点、19个注册literal和49条表记录；完整入口集合仍为60根、363引用、349目标，和完整导出比对一致。生产Go归类仍为240个文件。

最新离线构建：`.local/ac100/alignment-20261207/acd-reconnect-reviewed`，SHA256 `ee419e139c2fff9fc295cad37a81ff2693058f8e8e75dbaa2c3ff97a3a08bf86`。同目录 `reconnect-*` 保存最终全量测试、race、合同、原指令执行及来源核验结果；`reconnect-validation.json`固定对应源码和产物摘要。前文构建及778项测试是前一轮历史结果。

本轮已发现且有固件依据的差异已修正；没有部署、没有启动面向现网的第二个AC、没有变更原厂AC或AP。仍未进行实体AP长期漫游/重连实测，不能把离线回归或代码锚点数量当作现场故障已经消失或任意输入完全等价的证明。

## 四轮长期运行行为追加核对

按四个不同方向连续核对，保留V4固件为控制行为基准；共享统计库的变更也对照了V6原函数。以下结论来自原函数及被调用者，不是根据测试能通过反推原厂行为。现网未登录、未改动，未启动面向现网的第二个AC。

| 轮次及角度 | 原厂路径与核对结果 | 修正或验证 |
| --- | --- | --- |
| 第一轮：AP上报与驱动事实进入漫游估速 | `_sta_caps_calculate@48a928`调用`stats_db_sta_get@66cb40(...,0)`，必须有当前统计flag2。`stats_db_sta_start_del_timer_by_mac@66d4d0`清ready位并安排905秒删除；`stats_db_sta_update_cnt_target@66d0d8`只撤销删除，保留PHY但不恢复ready。V6对应`7adca8/7ae6b8/7ae310`相同。 | Go原先将保留下来的每频段PHY视为一直可用。新增独立`StatisticsReady`；跨AP/服务移动按原event1→event0链清ready，新52后恢复，历史PHY最大值仍保留。重复同位置关联不会额外清ready。核对private25模型/信道校验、54增量VAP、53/58负载更新及radio/VAP重建门禁，没有按猜测增加上报之外的“就绪”。 |
| 第二轮：延迟定时器与缓存清扫 | `_wsta_roam_pmk_idle_timer_handle@480eec`和`_stats_sta_idle_timer_handle@6689c4`先读实际时钟，再遍历到期记录，执行后重设60秒；`balance_thread_callback@45aaf8`睡眠300秒后执行`balance_cnt_wtp_delete_timer_callback@45b128`，清扫使用当时真实时钟。 | Go原先把延迟执行时间向下取整到理想扫描点。三个缓存统一使用实际执行时间，并从本次执行重新计时。保留两次回调之间不提前清扫的原语义。边界测试明确执行中间回调，另测PMK75秒、统计910秒、均衡1001秒实际延迟执行。修正了旧回归中“未执行回调却假定已执行”的时序假设。 |
| 第三轮：异常收包、失败重传和重连清理 | `cw_fsm_ac_run@5a091c`及`run_recv_pkt@5a03e0`的合法收包重设Echo、耗尽拆除一致。继续追`cw_ac_retransmit_timeout_handler@591828`→`ac_retransmit_packet_send@59157c`，原厂重传失败仍重设timer并占有当前事务。 | Go原先重传写出失败立即返回，后续FIFO项可开始。现在继续持有原事务和序号，直到ACK或耗尽拆除；每次重传重新核验FSM，成功后发SEND_PKT事件。初次写出失败仍按初次发送分支返回，没有误改成重传。测试覆盖一次写失败后恢复ACK、持续写失败最终耗尽，以及已有ACK/timeout竞争与物理CAP/子会话边界。 |
| 第四轮：漫游完整决策、分发与多周期运行 | `_wsta_roam_pkt_wtp_event_listener@489380`按49→58→9c；`stats_db_sta_get_nbr_set@66ddac`检查邻居年龄及AP/radio/VAP就绪；`_roaming_nbr_select@4871bc`执行V4排序及伪关联；`_roaming_nbr_packet_create@487610`生成候选/AP集合及bitmap。 | 复核非BSTM先行、5G/2G分组、最多4个候选、未选中邻居仍加入接收集合、59一次发送及FIFO顺序，未确认新的控制分支差异。新增48小时虚拟时钟、5760次真实ClientTable→Manager回调循环，逐次检查PMK、ready恢复、候选和bitmap；末尾断连后清除PMK/统计/邻居分配。该测试没有模拟真实空口，也不等于48小时实体AP运行。 |

同时追查`_wsta_roam_sta_tmprcd_idle_timer_handle@480df0`、`_wsta_roam_idle_tmprcd_delete@4818c0`及`_wsta_intelligent_roam_sta_stats@484d2c`：临时记录用于关联结果的耗时、目标及RSSI统计，10秒阈值由60秒扫表处理；没有把它错误当作禁止再次漫游的冷却时间。原厂内部诊断累计计数不作为Go产品的控制策略，既定平台/诊断范围仍按入口清单归类。

新增[audit_four_round_paths.py](../tools/audit_four_round_paths.py)隔离执行固定镜像中的原始MIPS代码，共**1608组向量**：V4及V6各768组ready读取/离开flag变化，两个实际时钟清扫各24组，失败/成功重传及耗尽分支24组。扫表visitor也执行原指令；容器、锁、时钟、timer、free和网络发送使用合成桩。验证的是列明分支，不能声称运行了完整原厂AC或覆盖了任意调度交错。原镜像、函数区间和摘要均写入`four-round-original-mips.json`。

本轮新增3项具名行为合同，并把48小时虚拟生命周期加入原V4/V6策略合同；源码、测试及来源相互关联。新增回归见`admin/four_round_review_test.go`、`cweng/four_round_review_test.go`和`mobility/statistics_test.go`。完整来源入口集合仍为60根/363引用/349目标；生产Go文件数量未增加。


本轮最终验证：**全量普通测试和race各802项通过、2项跳过，16个包通过；91项合同的338个具名测试全部执行通过；vet、纯Go构建及差异空白检查通过。** 来源指纹清单233个代码锚点、19个注册literal及49条表记录通过。完整初始化清单继续与完整Ghidra导出比较集合；没有只复查新增的函数。原有56组叶函数、558组FSM门禁、296组PMK/RSSI/老化、4组拆除原指令向量也重新执行通过。

最新离线构建：`.local/ac100/alignment-20261207/acd-four-round-reviewed`，SHA256 `b1a6ea96184d5cb1b5b614fc20732babd9959417680515a1616f2396c8bd41c7`。同目录`four-round-*`保存最终测试、合同、入口集合、原指令执行及产物摘要，`four-round-validation.json`固定本轮源码和验证文件摘要。前文`reconnect-*`及795项测试属于上一轮历史结果。

本轮确认的控制行为差异均已修正。实体AP的驱动/空口和实际长期调度尚未进行现场验证；“48小时”指虚拟时钟推进，不能据此认定现场故障根因唯一、现场故障已消失或所有输入完全等价。既定平台、诊断和原厂缺陷修正范围继续分别记录，不将它们冒充原厂逐字节复刻。

## 收敛复查：追加六轮

上一批四轮的确认差异类别数为`1、1、1、0`。这个顺序来自不同检查角度，不能当成相同样本下的缺陷率曲线。本批继续更换入口反查，结果为`1、1、1、0、0、0`：前三轮又确认三类差异并修正，后续三轮未确认新的控制差异。因此结论是**已检查路径有局部收敛迹象，尚不能声称全项目或实体AP运行完全收敛**。没有因为末轮测试通过就跳过来源核对。

| 累计轮次 | 角度与原厂依据 | 结果 |
| --- | --- | --- |
| 第5轮 | `_stats_pkt_sta_request@6736f0`及V6`7b4a30`，继续追`wsta_db_sta_update_rssi`和`stats_db_sta_update` | 原厂按MAC及当前radio/WLAN匹配52，不额外比较当前关联AP。Go多了AP相等条件，导致另一台仍在线AP的迟到匹配统计不能更新现有RSSI/保活或PHY。现按原条件消费，不移动关联；未知/断连终端、不同radio/WLAN以及旧连接仍受各自门禁保护。该行为不等于把收到统计视为重新关联。 |
| 第6轮 | `rdmngr_working_channel_send_by_ap_id@613fe8`在工作集合mutex内拷贝当前24字节集合，再提交66；对照Go工作信道生产者和旧配置任务恢复路径 | 前一批已防止旧AP状态快照倒序，但调用方传入的旧配置仍可参与后一次位图计算。现在通知函数不接收调用方配置，当前配置、AP、Mesh关系和WLAN映射在同一Manager锁内取值并提交66/c0；在发布时评估服务日程，不修改持久enabled值。真实FIFO回归先发新位图，再恢复旧策略任务，验证实际报文没有回退或重复。 |
| 第7轮（等价性结论已更正） | `stats_db_init@66b778`→AP Leave注册`stats_db_callback_wtp_leave@669ce4`→`66837c`→`_stats_sta_ap_leave_handle@66894c`；radio/WLAN reset→`66832c/6682dc`→`6688c4/66883c` | 当时按末端visitor实现了Go的保留行位置reset及epoch/revision隔离。**后续执行整段原定时器/异步/hash链发现原厂参数多一层指针，不能由visitor单测推导实际整条路径按真实位置清理。** Go继续使用真实位置隔离，现合同改标standalone-go有意差异；不再列作原厂完整路径等价。原AP Leave事件1和standby区别的核对仍有效。 |
| 第8轮 | `ac_msg_handle@59270c`的合法应答、计时停止、FIFO释放顺序；`cw_fsm_ac_run@5a091c`、自然拆除与Reset删除；物理CAP和public75子会话路由 | 未确认新增控制差异。继续保留合法不匹配应答刷新Echo、匹配事务才完成业务、ACK与到期共用锁、物理CAP拥有子命令重传时钟及FIFO边界。没有取消既定非法输入校验或连接代次保护。 |
| 第9轮 | `_roaming_nbr_select@4871bc`、候选排序/过滤callee、`_sta_caps_calculate@48a928`、`stats_db_sta_get_nbr_set@66ddac`及支持字/邻居更新 | 未确认新增控制差异。核对5G/2G次序、伪关联容量/均衡回调、4候选上限、历史PHY与当前ready、邻居替换/年龄、结果位图及一次发送。没有将原厂结果统计临时记录改成漫游冷却。 |
| 第10轮 | 统计就绪/保留、AP/RD/WLAN回调、300秒终端老化、60秒缓存清扫、245秒standby提升及1800秒Mesh恢复之间的状态交叉；原始回调注册和callee复查 | 未确认新增控制差异。新增一周虚拟时钟，5040次跨AP关联、420次radio重建，逐次通过旧AP的匹配52刷新当前行，检查归属、RSSI、PHY就绪、同服务PMK及候选持续产生；另测已断连行位置reset、AP Leave、standby和旧revision。它不是一周实体空口运行。 |

新增[audit_convergence_paths.py](../tools/audit_convergence_paths.py)，执行固定镜像的原始MIPS，共**308组向量**：V4/V6站点统计入口各32组（AP存在/不存在、MAC存在/不存在、AP相同/不同、radio/WLAN匹配/不匹配）；AP/radio/WLAN离开visitor各80组（含已失活flag及已有删除时间）；66原发送函数4组，验证在锁内拷贝当前集合并以无ACK方式提交。原厂实际函数体执行原指令，数据库、锁、时钟、报文构建/发送使用合成桩；不会启动原AC或打开网络socket。调用方栈内参数、字段偏移和是否进入RSSI/统计callee由hook断言，不只比对函数哈希。

更正：上述240组离开visitor向量绕过了实际异步wrapper，仅能证明末端函数对直接输入的位置字段如何匹配，不能证明其生产实参正确。脚本现显式输出`visitor_only=true`及`async_wrapper_equivalence=false`；完整参数链证据见下一节。308组向量数量不变，证据解释已收紧。

本批修改均留有具名合同和实际报文/状态回归。当时记录的三类差异中，第7轮的位置reset在后续长期回调复核中改判为Go有意差异，不再计作原厂完整路径等价；其余两项来源结论保留。全部工作离线进行，未登录、更改或部署现网AC/AP，也未启动面向现网的第二个AC。


本批最终验证：**普通全量测试和race各831项通过、2项跳过，16个包通过；94项合同的347个具名测试全部执行通过；vet、CGO_ENABLED=0构建和差异空白检查通过。** 来源指纹清单244个代码锚点、19个注册literal及49条表记录通过；完整初始化集合仍为60根/363引用/349目标，和完整Ghidra导出比对一致；生产Go归类仍为240个文件。上一批1608组原指令向量及更早的56/558/296/4组向量也重新通过。

最新离线构建：`.local/ac100/alignment-20261207/acd-convergence-reviewed`，SHA256 `09ea09ce81b0d048aba9fdefbe5453a80cb3e5d3b3aea7368fcac5dcb7ecb915`。同目录`convergence-*`保存最终测试、来源核验、原指令结果与产物摘要，`convergence-validation.json`固定本批源文件及证据摘要。此前802项测试和`four-round-*`属于上一批历史结果。

本批验证及构建属于历史结果，第7轮完整路径等价结论以下节更正为准。未进行实体AP长期空口验证，仍不能把有限范围内连续三轮无新增差异解释为全固件穷尽等价，或认定现场手机漫游问题已消失。现网保持原厂AC运行。

## 长期回调复核：穿透定时器、包装层与容器

**本次不能给出“完全对齐，可以停原厂AC”的确认。** 追加核查发现原厂一条异步参数缺陷，纠正上一批完整路径等价的推断；另外修正Go的TDCP长期编号循环边界。没有部署、接管或修改现网，也没有用现场AP验证下面的合成堆地址。

### 原厂异步统计参数缺陷与更正

此前单独执行`_stats_sta_{ap,rd,ssid}_leave_handle`时给了真实位置结构的指针，visitor确实按AP/radio/WLAN比较并改905秒expiry。但实际链为：

1. `stats_db_callback_wtp_leave@669ce4`或RD/SSID reset分配位置结构，作为`_uac_timer_add@5251d4`的arg传入。
2. 原timer factory把该**堆指针**原样存到timer `+0x68`，`__work_thread@524780`读取它并作为A0调用async callback。
3. `stats_db_callback_wtp_leave_async@66837c`、RD `66832c`、SSID `6682dc`把A0保存到自己的栈槽，再把**该栈槽的地址**传给`uac_hash_for_each@519244`。
4. 原hash把第三参数原样交给visitor。visitor用`lhu 0(arg)`等读取字段，读到的是堆指针的字节，而不是堆里保存的真实位置。

新增[audit_indirect_timer_paths.py](../tools/audit_indirect_timer_paths.py)连接并执行**原timer factory、原work thread一次迭代、原async wrapper、原hash和原visitor**。没有在foreach桩里替它解引用或修正参数。18组向量覆盖三种scope、三个合成且按4字节对齐的堆地址、真实目标/指针字节目标两种记录。真实目标保持原flags/expiry；若行位置恰好等于指针字节，则被重设，证明可能漏清目标或改到其他行。原free回调也在worker尾部执行，并核对释放的是最初arg；已检查timer取消/周期flags的分支结构。没有假定现场堆地址等于测试地址，也没有把它认定为现场漫游故障根因。

时间轮tick、列表/ID分配、锁、时钟及libc复制依赖使用合成桩；PIC GOT从镜像读取，未解析的strncpy导入使用明确intrinsic；不运行完整AC、不开socket。执行的是参数传播与回调控制分支，不验证真实线程调度或空口。

Go保留已有的按真实AP/radio/WLAN、连接代次和通知revision清理行为，避免按堆指针字节误处理其他位置。该合同现标为**standalone-go有意差异**，三个回归改名`TestGoScoped*`；生产注释也明确它不是原厂完整异步路径等价。撤回“第7轮已证明原厂会按真实位置重设这些保留行”的结论。其余52入口及工作信道发送的原指令证据不依赖这条有缺陷的包装层，结论保留。

### 已修正的TDCP长期计数边界

`ac_passthrough_send_packet_handle@50b3a8`内的共享`g_send_tdcp_request_id@76898c`是有符号32位：`addiu@50b4d0`后由`blez@50b4d4`将非正数重设为1。因此`0x7fffffff`之后是1。Go原先`atomic.Uint32.Add`只跳过0，会继续产生`0x80000000..0xffffffff`。现改为CAS分配，保持原厂正数范围和共享序列，RPC/通知/校时均受同一规则约束。

同一脚本执行原完整TDCP发送函数，7组初值验证全局字段、实际private83结构中的编号及函数返回一致。Go回归覆盖边界值、16个并发分配者跨边界无重复，以及实际FIFO中校时获得1、后续NotifyJSON获得2并分别完成CAPWAP ACK。此边界是来源明确的差异，不是此前现场漫游异常的已证实原因。

### 其余长期及间接路径复查

| 回调族 | 本次核对与边界 |
| --- | --- |
| `__tick_thread@524d70` / `_uac_timer_add@5251d4` / `__work_thread@524780` | 追到时间轮、取消位、周期/重设位、实参保存、callback及free。Go使用独立timer及generation；本次原指令执行包含factory/worker，tick仅静态检查，不声称验证真实调度。 |
| PMK/统计60秒、均衡300秒清扫 | 重查实际执行时钟、905秒保留、900秒发现记录、重关联撤销删除；原MIPS边界向量重新执行。没有再次回算到理想扫描点。 |
| 300秒终端空闲回调 | 继续按capability0、排除role5、RSSI存活时钟和严格大于904秒处理；IP/原生展示信息不保活，MLO缺测标记与真实RSSI分开。 |
| `_stats_sta_sample_timer_handle@669c2c` / `normal_sample_timer_handle@667ebc` | 追到历史数组、累计计数和样本新鲜位；采样清bit4，不清估速所需ready bit2。sample-time-changed注册的消费者追到cloud模块，不能把诊断采样缺口推断成漏发漫游控制。Go历史记录不是原厂全部诊断数组的复制。 |
| `rdmngr_thread_callback@613f8c` → `rdmngr_working_channel_set_collect@613b28` | 核对后台集合比较、锁内拷贝、一次无ACK下发；Go当前配置/日程/AP/WLAN映射快照和FIFO回归继续通过。原厂指数退避sleep由Go唤醒/轮询替代，发送调度并非逐时刻一致。 |
| private25驱动事实 → RD回调 → 漫游/工作信道 | 核对模式、信道/功率/型号门禁、实际信道覆盖、disable/enable后统计与VAP就绪重建、成功入队后的离开回调及失败不清记录；未确认新的正常控制分支差异。 |
| ACS容器完成/超时、RRM业务等待 | 核对预计AP集合、旧连接报告、timer代次、无样本默认值及mode参数先于扫描；容器与业务等待保持分离。没有将ACK等价于收到扫描结果。 |
| standby245秒 / Mesh1800秒恢复 | 重查10秒扫表、严格245边界、旧session不能提升新连接、全局自动开关和旧timer不能覆盖新ON；既有可控交错回归重新执行。 |
| 系统时钟变更回调 | `_apmngr_systime_callback@52a25c`、`_autorrm_systime_callback@4aa5d8`对应重启/LED/RRM日程重新评估；Go逐次按当前时区/时刻评估并保留发生项去重，单调生命周期timer不因墙钟校正错误重算。 |
| AP升级timer thread | `apupd_timer_thread_callback@64bd14`唯一op0追到向云端上报硬件/固件，属于既定cloud范围；不是漏掉的AP镜像下载重传。AP实际下载、ACK、断连和任务超时仍走独立升级FSM回归。 |
| 原生RPC/通知/校时 | 复查共享编号、能力门禁、CAPWAP ACK与JSON回复分离、断连取消；本次修正signed编号循环，未把异步回复当作驱动事实或站点关联。 |

本次新增25组原指令向量（18组完整异步参数链、7组TDCP），旧的直接visitor证据明确降为末端字段证据。**源码核对的结论和有意差异必须一起看；测试通过、代码锚点或有限原指令向量不能支撑“整个固件完全对齐”的承诺。**

本次最终验证：**普通全量测试和race各834项通过、2项跳过，16个包通过；95项合同的350个具名测试全部执行通过；vet、纯Go构建及差异空白检查通过。** 来源清单257个代码锚点、19个注册literal、49条表记录通过；完整初始化集合60根/363引用/349目标仍与完整Ghidra导出比对一致；生产Go归类240个文件。原有308组末端/入口向量（含降级解释的240组visitor）、1608组及更早原指令向量重新执行通过。

离线构建：`.local/ac100/alignment-20261207/acd-indirect-timers-reviewed`，SHA256 `737cafeb70f6f9a20633577bb95c1bd692a72de00d90dffbd8ec4fd5eba640a1`。同目录`indirect-timer-*`保存本次测试、来源及原指令结果；`indirect-timer-validation.json`记录最终源码和证据摘要，明确`equivalence_confirmed=false`、`cutover_clearance=false`。此前`convergence-validation.json`是历史快照，其第7轮推断已由本次更正，保留原文件便于审计。

## 回调顺序与收敛追加复核

本次从三个角度继续反查：注册/分发顺序、运行中取消/重设、自重连与迟到状态。第一项确认并修正一类主干顺序错误，其余两个方向未确认新差异。这只是本次不同角度的检查结果，不能与之前各轮直接计算缺陷率，也不能将此次主干问题解释成仅剩小边界。

### 已修正：原注册器降序分发，同级保留原初始化顺序

原`serv_msg_mngr_register@599c78`的`599ce4`及`serv_ent_mngr_register@599eec`的`599f74`比较新值与已有值；遇到较小值才调用`uac_list_insert_before@51b0a0`，否则继续向后遍历。结果是**unsigned16优先级降序，同级稳定保留注册顺序**。原`serv_mngr_handle@599368`、`serv_ent_handle@598998`从链表first逐项next调用，不因回调失败截断。Go原先使用升序，之前报告中「80统计先于90漫游」的判断错误，现明确撤回。

新增[audit_callback_dispatch.py](../tools/audit_callback_dispatch.py)执行原register、原first/next/insert/remove、原get、原dispatcher及原unregister，包含跳板原指令。64组向量覆盖三优先级的全部排列、相同值、0/65535、消息/ent、成功/失败返回，以及注销两次只释放一次。没有在Python容器或桩里替原厂排序；合成的是分配/free、实际业务callback、子设备路由及Join result分配。期望执行轨迹保存在`uacgo/testdata/v4-callback-dispatch.json`并由Go回归读取，修正前Go能直接复现失败。V6对应`66ea08/66ecec`的比较分支也静态核对为降序；本次64组执行向量专属V4，不冒充V6执行结果。

另一层是**相同优先级的模块初始化顺序**。原`main@40a2c0`先注册multi_link，再RD，再wsta，最后才到roam。Go公开的注册helper调用顺序不同；仅将排序符号翻转仍不够。因此内置监听器增加来源模块顺序：同为100时multi_link先于wsta，同为90时RD先于roam；拆开的9c处理固定在原roam的49/58之后。Go扩展回调不虚构原厂模块位置，扩展之间保留自身注册顺序。脚本检查原main直接JAL的顺序并固定main摘要，**没有执行会启动平台和云服务的main**。

修正后的实际含义：

- 同包关联100先进入站点DB，漫游90随后判断，统计80最后更新；漫游使用此前统计，不提前消费同包的新52/54。
- 同包private25驱动信道变化先进入RD状态，再处理58触发；不能因helper调用顺序用到旧信道。
- 同包主备40先更新主备及关联门禁，再处理站点关联，切到standby不能重新留下关联行。
- private0b的priority1发现最后处理，关联许可使用此前的发现表；旧测试的「同包发现先于许可」断言随来源更正。
- Discovery/Join/Config响应元素也按真实listener次序排列，旧测试的升序响应预期已更正。Join的86参数是`ac_msg_handle@59270c`在`serv_mngr_handle`之前读取的传输预处理，已从伪priority0监听器中移出，保证任意业务监听器都能看到本次重传参数。

6项新增具名Go回归除原轨迹对照外，还执行实际混合报文、两种helper注册顺序、master→standby→master混合关联、最早Join监听器观察86，以及2048次断连/重关联、4096个实际接收事件，跨16次8位序号回绕。该循环没有推进一周墙钟；此前一周虚拟时钟测试仍保留并在本次全量重跑，不混称实体长期试验。Mesh测试补入实际Join预解析已有的父地址字段，避免合成上下文缺字段掩盖真实顺序。

### 取消、重设与重连的后续检查

同一脚本新增24组原`__work_thread@524780`执行向量：callback开始前已取消、callback内取消、callback内重启、周期与取消位组合。检查已取消不调用业务callback、最终ID释放/free恰好一次、重启/周期从当前tick重新计时且不提前free。工作队列、时钟、锁、wheel插入与ID分配为合成依赖，不声称执行原tick线程或真实调度。Go既有generation/会话对象边界、FSM单timer、ACK/timeout互斥及Mesh恢复的可控交错回归继续通过，未确认新差异。

继续对照`cw_fsm_ac_teardown@59d0b0`、`cw_fsm_ac_session_delete@59d250`、standby245秒及Mesh1800秒回调、PMK与RSSI离开路径：旧session不移除新session、旧poll/离线通知不覆盖新master、子会话跟随物理CAP、Reset的ent2不额外重复ent0、占用计数在回调后释放。原296组生命周期和4组拆除向量重新执行，相关实际FIFO/状态回归重跑；未确认新的异常重连分支差异。上一轮统计异步指针缺陷的25组原指令向量也重跑，Go的有意位置清理差异仍明确保留。

本次验证：**普通全量测试与race各840项通过、2项跳过，16个包通过；96项合同/356个具名测试执行通过；vet、纯Go构建通过。** 来源指纹266个代码锚点、19个注册literal、49条表记录通过；完整入口60根/363引用/349目标继续与完整Ghidra导出比对；生产Go归类240个文件。

最新产物及摘要记录在`.local/ac100/alignment-20261207/callback-order-validation.json`，二进制为同目录`acd-callback-order-reviewed`，SHA256 `e73757581537b1d4a6577f531d91a8da427851c2eb05aceb6d26bc4adc94dbe9`；`callback-order-*`保留原指令、测试与来源报告。原先`indirect-timer-*`等产物属于之前源码，不能替代这次包含顺序修正的构建。

本轮没有登录、改动、部署或启动面向现网的第二个AC。就已检查路径而言，修正后两个后续方向没有新增差异，有局部收敛迹象；但此前顺序错误涉及实际漫游主干，不能认定现场故障根因或长期实体效果已经确认，也不给出“全固件完全对齐”的承诺。

## 长期漫游与下发时序追加核验

本次重点是发送入口及入队时机，而不是只检查payload能否编码或测试是否通过。又确认并修正普通主链路初始化顺序、匹配checksum的运行控制重发，以及Go旧批次/ACK竞争。没有部署或接管现网，没有登录或改动原厂AC/AP。

### 原厂master回调与实际发送阶段

`multi_link_reg@663b60`与上一节消息/ent注册器的类型不同：这里是**signed8降序**，`lb@663bb4/663bb8`及`slt@663bbc`直接证实。保留模块的顺序为Mesh125、AP管理121、频段/均衡100、RD与ARP90、WLAN80、统计控制10、DHCP10、智能漫游10，校时的130被视为-126排在最后。统计与漫游的同分先后来自原main先初始化stats再初始化roam。

`_multi_link_status_switch@6632bc`先设置主备状态，master地址下发成功后逐个调用callback；其中管理或统计callback返回失败并不截断后面的callback。地址下发本身失败会提前返回，本次原指令向量也覆盖该分支；Go队列预算/背压仍属于独立程序资源范围，不以这些向量宣称其任意资源失败时完全等价。

具体发送路径与修正：

| 触发/原厂依据 | 此前Go差异 | 本次处理 |
| --- | --- | --- |
| `_uac_wserv_ap_enter_run@5e76c0`先WLAN，再IGMP/白名单；`_stats_ctl_pkt_send_cb@6744dc`先于`_wsta_intelligent_roam_ctl_pkt_send_cb@489930` | 普通初始化先发漫游控制，随后才创建WLAN及发送55，组播白名单也在WLAN之前 | Mesh移至保留master阶段前端；均衡独立置于RD之前；普通路径先RD/ARP，再WLAN/组播，再55、DHCP，最后漫游回调的66/c0及57。未改原先独立验证的全局模式切换9d先于RF路径。 |
| 智能漫游master callback每次显式调用`rdmngr_working_channel_send_by_ap_id` | 早到的后台66/c0写入去重缓存，可能吞掉稍后漫游callback应发的那份通知 | 主链路回调有自己的发送标记，每一代显式再发当前位图；后台变化仍按当前配置/日程/锁内快照去重，不恢复旧信道。之前“所有重复位图都不允许”的断言过强，现回归要求背景通知加一份当前master副本，两份都必须是最新位图。 |
| 管理callback失败后原dispatcher继续下一项 | Go管理或频段设置失败会直接退出整次reconcile，后面的统计/漫游可能根本不发 | 继续后续独立master生产者；失败状态仍保留，Go的失败配置批次不发送提交41。上下文取消仍停止工作。 |
| `_stats_ctl_pkt_send_cb`、智能漫游、管理、均衡、Mesh等callback不以changed参数跳过；RD/WLAN本身按changed分支处理 | 匹配checksum只重做管理/校时，已应用缓存会挡住55/57等运行控制 | 每次master事件失效相应运行控制缓存，保留匹配情况下RF/rates/WLAN签名。普通2秒轮询不重复这次重发。 |

NMS的云关联/全局开关分支仍按既定cloud范围排除，Go本地TDCP诊断流程不能据NMS优先级冒充所有条件完全一致。后台工作信道线程与Go唤醒/轮询、Go逐项ACK等待也仍是不同的调度结构；本次证明的是列明发送分支、FIFO顺序及重发条件，不是原厂所有并发交错或逐毫秒时刻。

新增[audit_master_send_order.py](../tools/audit_master_send_order.py)：ARP90在RD之后、DHCP10在统计之后分别核对，Go原来合并在一个防护发送函数，现拆成两个阶段，保留统一防护状态及旧所有权迁移。实际报文回归同时检查RD→ARP→WLAN→55→DHCP→57。

16组向量执行原signed8注册器、原链表、原master dispatcher、原统计callback、原漫游callback及参数wrapper；覆盖changed0/1、模式1/2、管理失败、统计失败及地址失败。源描述符的priority常量从固定initializer结构读取后用合成描述符表达，initializer本身只固定来源摘要，未执行其平台初始化。DB、能力、配置、分配、其他业务callback与实际发送入口为明确桩。记录的是callback/send-entry顺序，不是假称原厂已发送网络包或已测ACK时延。

### 匹配checksum的重发不能制造新checksum

`_multi_link_pkt_wtp_evt_req_listen@664354`的cap51分支即使memcmp相等，仍调用master switch并以changed0传入；随后仅当changed非零才调`_multi_link_checksum_send@663190`。脚本另执行完整1336字节listener的匹配/不匹配两组向量；master switch和checksum scheduler在这两组中为明确跟踪桩。结果为匹配时仍进master、回复85=0、**不安排新checksum**；不匹配才安排checksum并回复85=1。原tail再次置changed1的行为保留，不将它误读成“每个匹配报告都应发新41”。本工具新增总计18组向量。

Go运行控制重发过去会经过`dirtyAP`增加batchRevision，可能让相同配置生成另一个41；这会使cap51设备的checksum报告再次触发一轮配置。现保存master失效前的payload版本，只有实际内容变化才标记配置dirty；相同内容仍真实重发，但不生成新的配置提交标记。不是用“去重整个master callback”掩盖问题。

实际UDP回归使用声明capability51的合成AP：先完成一轮配置，再连续16次发送相同private41；每次走真实入站listener和master callback，检查55/57各17次、提交41始终只有初次的一次。它验证了上述反馈边界，不代表现场AP确实已经发生过该反馈或它就是手机故障根因。

### 迟到ACK、旧批次与唤醒

仅删除缓存还不够：旧worker可能正在等ACK，新master事件失效缓存后，旧ACK完成又将它写回，吞掉新一轮重发。当前按AP连接和独立master generation固定整个批次，在Manager锁内核验后通过无session锁的QueueAP入FIFO；缓存和提交/settlement结果也只允许当前代次写回。已经入队的请求仍由会话持有，不通过取消破坏原FIFO重传生命周期。

旧批次在管理、RF/WLAN阶段边界停止后续发布，不再发运行控制或提交41。若配置wake在旧worker等待ACK时已被管理循环消费，完成通知会比较master代次并立即重新唤醒，避免再等2秒ticker；这一点用真实Manager.Run和被扣留的AP ACK验证，新55在释放旧ACK后700ms内到达。它是Go并发调度保护，作为standalone-go合同，不冒充原厂线程的逐句复制。

9项新增具名回归还覆盖WLAN→55→66→57→41实际报文、匹配checksum不重发RF/WLAN、迟到55 ACK不消费新master事件、旧context不能发布控制或commit、管理失败不截断55/57且不提交失败批次，以及128轮master重发/每轮两次普通poll。128轮精确检查每轮一组55→66→57，跨多次CAPWAP序号回绕；它是事件循环，不声称推进了128天或运行了真实空口。

本次最终验证：**普通全量测试及race各849项通过、2项跳过，16个包通过；99项合同的365个具名测试执行通过；vet、纯Go构建、差异空白检查通过。** 来源指纹278个代码锚点、19个注册literal、49条表记录通过；完整入口60根/363引用/349目标继续与Ghidra完整导出比对；生产Go归类240个文件。原有88组注册/worker、25组异步参数/编号、308组末端/入口、1608组ready/清扫/重传、296组生命周期及4组拆除原指令向量均重新执行通过。

最新离线构建：`.local/ac100/alignment-20261207/acd-send-timing-reviewed`，SHA256 `d2472ceee1f570f913615303a7dcdc891e5642a8b05d3418fc1ef529056591b7`。`send-timing-validation.json`固定本次源码和证据摘要，`send-timing-*`保存测试、来源与原指令结果。上一轮`callback-order-*`属于此前源码，尚不包含本次下发阶段与重发修正。

此次又找到了有实际影响的生命周期/发送差异，因此不把“上一轮问题少”解释成已经完整收敛。本次列明差异已修正；实体AP长期漫游、上报及空口效果仍未验证，不能据离线结果宣布现场故障已消失或整个固件完全对齐。现网继续保持原厂AC。


## 主备重连与定时器交错追加核验

本轮继续以固定V4镜像为依据，离线追查主链路回调、changed-checksum重同步、备用/离线/换连接、RRM恢复与等待ACK的交错。现网原厂AC/AP未登录或修改，没有启动接管进程。上一轮的运行控制代次保护没有覆盖全部静态配置生产者；本轮仍查出了遗漏，因此不能将上一轮的测试通过解释成已经完全收敛。

### 原厂路径及本轮发现

- `_multi_link_status_switch@6632bc`先更新主备状态，再遍历注册回调；`rdmngr_multilink_callback_rdmngr_add@616a80`在changed非零时重新发送RF。`_uac_wserv_ap_enter_run@5e76c0`同样从master回调进入WLAN/组播生产者。Go的射频/WLAN等待ACK会跨越下一次回调，不能让上一轮完成标记抵消新一轮changed失效。
- `_multi_link_pkt_wtp_evt_req_listen@664354`先触发master回调，changed时再调用`_multi_link_checksum_send@663190`更新checksum并启动AP管理定时器。Go中的OnMaster会先唤醒worker，OnConfigurationResync再清缓存。复现证实：worker可以在二者之间启动，原有generation没有在后一个回调变化，导致该worker继续下发55/66/57/41。
- `rrm_timeout@4a8f58`唤醒`_rrm_task@4aef30`的任务状态机，恢复/重置另沿`rrm_reset_ap_pwr_para_all@4ad18c`及`rrm_ap_pwr_para_reset@4b3614`执行。Go的RRM恢复清缓存函数此前既不改变generation，也不撤销上一提交的settlement；迟到的速率/VLAN池ACK会重新写回失效缓存。这是Go并发适配缺口，并非宣称原厂使用同样的generation或12秒计时结构。

修复前，本地UDP模拟AP稳定复现三个直接失败：旧RF ACK恢复radio签名、旧WLAN ACK恢复service签名、前置master唤醒的任务在后置resync之后继续发运行控制/41。补修后继续从RRM定时器旁路反查，速率和VLAN池的两条RRM恢复交错仍失败，随后已修正。

### 修正范围

| 缺口 | 当前行为 |
| --- | --- |
| 静态RF/WLAN/速率/VLAN池没有完整代次边界 | 在入口固定generation，提交FIFO前和ACK后发布状态/签名时校验；旧批次不能继续提交恢复ON、WLAN附加元素或后续radio/pool，也不能污染新连接的结果 |
| OnMaster与OnConfigurationResync之间的唤醒窗口 | resync本身也递增generation，作废两个回调之间启动的批次；旧worker结束沿既有完成通知立即唤醒最新批次 |
| 备用/离线/新连接的异步通知 | 生命周期回调与轮询合并两条入口都作废旧代次，避免只保护其中一种来源 |
| WLAN槽位与延迟提交 | 旧ACK不能新增当前staging；settlement释放槽位的检查与操作在同一Manager锁内；RRM恢复撤销旧settlement并唤醒配置重建 |
| 外围发布旁路 | Mesh外层不能沿用旧acknowledged状态声称新凭据已发送；Go本地诊断的入口/完成发布及提交后的补采样也检查代次。这部分不冒充完整原厂云/NMS行为 |

已提交的不可变FIFO报文继续保留。原厂serv_packet_send接受成功后，调用者返回或等待超时并不撤销报文；本轮没有以取消全部待发包来隐藏交错。新增queueMasterCommand不获取Session锁，避免Manager锁与入站回调的Session锁倒序。

### 修后继续反查

继续阅读`add_standby_ap@541afc`、`standby_ap_list_hash_node@533dac`和`standby_ap_list_thread@533c80`。原厂在锁内摘除到期项、释放锁后再提升；不能凭“刷新Join可能与提升交错”就声称原厂保证两步原子，也未擅自改动245秒严格比较和10秒扫描语义。复查Go的过期扫描仍绑定旧Session，换连接/关闭的会话不能借旧回调接管新连接。

漫游上报入口继续在Manager锁内按连接和ConfigurationActive验证来源、生成不可变结果并提交目标FIFO；结果完成通知只清理相应job ID，不重新决策。工作信道回调仍取当前配置/分配快照，旧master context不能额外声称已发送当前66/c0。上述修后复查没有再找到新的、已复现的差异；范围限于本次检查的入口和交错，不能外推为所有驱动回调或任意长时间运行完全等价。

### 验证与边界

新增`uacgo/admin/master_interleave_review_test.go`的6个顶层用例、14个计数测试项，使用本地真实UDP/FIFO并手动延迟ACK，覆盖RF、WLAN、速率、VLAN池、两阶段master回调、备用、换连接、RRM恢复/settlement和过期Mesh凭据。不是实体AP的长期运行测试。

全量测试及race各 **863通过、2跳过**；vet、纯Go构建及diff空白检查通过。行为合同仍为 **99项、371个具名测试实际执行通过**，代次与恢复合同明确标记为standalone-go。动态来源指纹为281个代码锚点；入口清单仍为60个根、363处引用、349个目标。

重新执行原MIPS发送/校验和18组、分发88组、间接定时器/TDCP25组、ready/实际时钟/重传1608组、漫游生命周期296组及teardown4组向量。执行范围分别受各工具报告约束：容器、时钟、网络等callee为合成实现，没有运行完整固件，不把这些数字当作任意线程交错等价证明。

本轮构建为`.local/ac100/alignment-20261207/acd-interleave-reviewed`，SHA256 `e995a34f85cb41f58c7f4e118f023a69fbcdb10350ec32d581c092c654256dd4`；验证日志和摘要为同目录`interleave-*`。原有Go调度/等待ACK结构、已记录的原厂指针缺陷处理等明确差异仍在，实体AP长期漫游与空口表现未验证；没有给出现网切换放行结论。


## 配置写入与模式切换回调追加核验

继续沿上一轮的代次边界向外围追查，发现配置写入回调本身也是一条遗漏入口：自动模式、共同信道和漫游参数更新不必经过master/resync，因此上一轮仅靠这些事件增加generation仍不够。全程只读取本地原厂镜像和代码，测试使用临时端口及合成AP；现网原厂AC/AP未登录、修改或接管。

### 原厂依据与实际复现

| 原厂入口/阶段 | 本轮Go缺口与修正 |
| --- | --- |
| `wireless_network_mode_change_handle@484624`先写当前模式、reset ACS，再依次遍历`_wstat_roam_update_wireless_network_mode_to_ap@483c44`与`local_wsta_intelligent_roam_set_params_cb@489ae4` | 原Go在持有旧配置的worker等ACK期间，允许自动模式/共同信道/漫游参数写入，但没有作废该worker。旧模式随后继续发WLAN、55/57及41。成功持久化实际AP控制输入后，现在增加配置代次并作废旧master批次、旧settlement，立即唤醒最新配置；已接受FIFO保留 |
| Go的`snapshot`在读取AP/启动worker之前完成 | 配置更新可发生在snapshot之后、worker pin generation之前，导致旧快照取得新代次。快照现在携带独立dispatch generation，在启动与reconcile入口都校验；过期快照不能发旧RF/运行控制/提交 |
| 全局模式切换与`_wsta_intelligent_roam_ctl_pkt_send_cb@489930`是不同生产者 | Go的ModeTargets此前永久保留，完成一次切换后仍把后续普通master的漫游放到55之前，兼容模式还多发9d。现在本轮9d/57成功后移除其参与标记；NACK/超时保留重试，旧代次不能移除新切换标记 |
| `_wstat_roam_update_wireless_network_mode_to_ap`使用master-only地址和角色mask`0x15f0000`，具体过滤在`apmngr_db_get_addr_by_capacity@536828` | Go此前只检查Online，把备用AP、封装router及sensor也记入全局切换参与者。现在按ConfigurationActive和角色0..4/6/8筛选，防止这些设备后续接入时继承过期切换优先级 |

前三个窗口分别用实际本地UDP/FIFO与延迟ACK复现；全局参与筛选另有备用、封装router和sensor三个失败分支，随后均已修正。这里的generation、配置快照校验和ACK后状态适配是Go并发保证，不宣称原厂线程中也存在同名字段或相同锁结构。

`configurationDispatchKey`覆盖AP管理、RF/WLAN、漫游、上报、组播等控制输入，独立于用于RRM配置冲突的`wirelessConfigKey`，因此不会漏掉不改变RF身份的漫游阈值/统计周期更新。名称、位置、客户端备注/上报名称、程序资源和未来RRM计划不进入此失效身份；显式网络模式忽略未使用的自动状态字节。专门验证这些无关编辑不会丢掉已接受的RF完成记录，也不会导致RF重发。没有因任意Version变化一律取消任务。

模式切换专用路径保持`9d →57`先于后续RF重配置；普通master仍为WLAN/组播、55、漫游66/[模式1的9d]/57。兼容模式的明确独立silence覆盖保留既定Go功能。没有把两种来源强行合并成一套固定顺序。

### 修后继续检查

检索了生产代码全部`m.config`写入：运行期自动模式、共同信道、RRM结果和管理写入经过统一持久化入口；剩余直接赋值属于构造/启动默认值，或仅取得Service指针，没有再发现绕开新代次边界的实际运行期写入。

继续追查ACS timer、扫描上报和RRM收集/恢复：Go ACS计时回调仍以当前状态和deadline校验旧轮次，重连上报须匹配当前连接。原厂`_wsta_roam_pkt_chnl_scan_report@489024`在ACS活动时收取可查到的AP报告，没有按被冻结的Expected名单另做过滤；本轮未擅自添加这一原厂没有的限制，也未把“看似更安全”当作对齐证据。RRM的已接受发送继续保留原FIFO语义，错误回调不重新执行旧策略决策。

新增7个顶层、17个计数测试项，包含模式切换后64次matching-master循环。每次均检查55在57之前、兼容模式不额外发9d、不新增41；这是事件重复与迟到ACK测试，不是64次现场主备切换或实体AP长期负载验证。修后上述定向反查未再找到可确认的新遗漏；结论限于所查入口和交错。

### 最终验证

- 全量测试及race各 **880通过、2跳过**；vet、纯Go构建和diff空白检查通过。
- **99项合同、378个具名测试实际执行通过**；并发适配仍明确归为standalone-go。282个回调/函数锚点、19处注册literal和49项表记录校验通过；入口指纹仍为60根/363引用/349目标，本轮没有重新导出Ghidra全图。
- 新增`tools/audit_mode_transition_paths.py`执行原`484624`的12个正常/非法模式/DB与foreach返回分支，验证模式写入尝试、reset ACS及两次foreach的先后。DB、UCI/system、reset和foreach callees为合成；foreach只记录函数指针，未执行回调，不证明AP报文内容、角色过滤、跨AP ACK时序或完整模式切换等价。
- 重新执行原master/校验和18组、间接定时器/TDCP25组、ready/实际时钟/重传1608组及漫游生命周期296组。各工具的原指令边界和合成callee限制保持不变。

本轮二进制`.local/ac100/alignment-20261207/acd-policy-reviewed`，SHA256 `ba395322184c7037828fe54a790c1d6edc10d63124dc936659de805a6a041ae0`。测试、来源和构建摘要在同目录`policy-*`。代码未部署；原厂全局遍历与Go每AP worker/等待ACK的结构仍有差别，既定原厂缺陷处理差异仍在，实体AP长期漫游和空口表现尚未验证，不能据此宣布任意输入完全等价或放行停原厂AC。
