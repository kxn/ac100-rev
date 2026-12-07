> 2026-12-08 RF恢复续查：原始SQLite callback执行111场景；修正自动信道-1/65535转换、备份reselect瞬时标记重放、RF文本开关和SQL NULL分支。Go直接比较79个正常/9个失败场景；AX文本null的255状态、信道原始编码、主动重选消费及总摘要接入仍未完成。现网未动，见[RF恢复复查](radio-restore-review-20261208.md)。

> 2026-12-08 速率投影续查：补原生72字节速率摘要记录，52个原构包/getter场景逐字节对照；修复完整RF请求固定夹带默认速率，改用同批配置快照中的有效策略。RF后独立速率producer仍可能重复相同值，总提交仍是JSON marker，完整DB投影和驱动时序未完成，现网未动。见[速率复查](rate-projection-review-20261208.md)。

> 2026-12-08 原厂摘要续查：实际执行RF/WLAN注册、DB迭代及原MD5本体，新增384个逐段字节流对照和原生DB快照序列化模块。尚未构建admin.Config的完整原生投影，运行时仍为JSON marker；本批不能视为提交算法已替换，现网未动。见[摘要复查](native-checksum-stream-review-20261208.md)。

> 2026-12-08 配置提交续查：修正 private41 的 AP capability4/51 接收门禁，无该能力的AP在命令确认后结算，落盘失败保留槽位并支持同批恢复。原始AC sender执行128场景、AP入口/事件/定时器执行33场景；实际AC51选择约330–333ms短回调后应用。Go12秒本地槽位等待、原厂全量MD5及真实驱动完成仍未对齐，源码未部署，见[提交回调复查](checksum-commit-review-20261208.md)。

> 2026-12-08 频段继承与AP间接执行续查：修复复制时用旧频段校验、event8误触发JCS变频清理、模板频段/绑定刷新，以及型号默认频段先于WLAN回调的时序。AC原指令128场景串行执行5函数，AP private08间接缓存及显式提交288场景执行7函数；未部署，驱动/硬件及完整提交入口仍未证明，见[复查记录](frequency-inheritance-review-20261208.md)。

> 2026-12-08 单射频变频续查：补每 AP 频段控制、能力投影、common 重置后的请求覆盖、变频 WLAN 清理/自动绑定/直接 CAP 复制及根后代同步；原厂备份转换保留物理频段。隔离执行376场景，实际执行3函数；Go直接比较43个正常场景。未部署；完整setter、模板变频、AP驱动及长期行为仍未证明，见[复查记录](wserv-frequency-review-20261208.md)。

> 2026-12-08 CAP RF续查：修正直接CAP启用同步/无同频源ON分支，补CAP移动或父链清除前的受控RF保留、保存失败观察缓存及重启/再Join恢复。三个原函数552隔离场景，全量普通/race各1085通过；物理频段变化、RF字段完整传播和异常编辑仍待核对，源码未部署，见[CAP RF复查](cap-radio-review-20261208.md)。

> 2026-12-08 RF型号续查：补型号事件RF common重置、旧CAP enable序号继承、模式/默认带宽优先级及新能力保存校验；不兼容HW/FW不借用上报资料。三个原函数403隔离场景，全量普通/race各1078通过；CAP后续RF传播、物理频段变化及异常RD仍待核对，源码未部署，见[RF型号复查](model-radio-review-20261208.md)。

> 2026-12-08 型号Join续查：补型号变化role5→6时先按旧角色/旧CAP同步WLAN，再处理新CAP；避免普通同步错误保留关闭行。原Join指令144隔离场景，全量普通/race各1072通过；RF型号重置、物理频段变化和手工绑定仍待对齐，源码未部署，见[型号Join复查](wserv-model-join-review-20261208.md)。

> 2026-12-08 CAP回调续查：补父编号变化后的直接CAP绑定同步（含中间RE及role0源），保存失败不丢已接受事件，恢复成功清理旧事件。三个原函数隔离执行191场景，全量普通/race各1067通过；型号事件的旧角色中间状态、物理射频和手工绑定仍待对齐，源码未部署，见[CAP复查](wserv-cap-callback-review-20261208.md)。

> 2026-12-08 WLAN修改续查：补默认VLAN/自动频段修改的解绑、重新选槽与后代同步，并持久化未知能力待办，允许有效离线/待机事件和库存轮询重试。原指令197场景，全量普通/race各1061通过；物理射频、CAP/型号及手工绑定回调仍待对齐，源码未部署，见[修改复查](wserv-refresh-review-20261208.md)。

> 2026-12-08 WLAN创建续查：补显式模板槽位继承、确认后自动绑定（含关闭服务）、HDAP双端和首次子节点同步；原厂备份保留普通AP/模板原WLAN编号及VLAN。原指令141场景，全量普通/race各1054通过，源码未部署。普通绑定/频段变化、未建模模板及异常重连仍待核对，见[创建复查](wserv-creation-review-20261208.md)。

> 2026-12-08 WServ续查：补完整AP复制的WLAN槽位/VLAN、role5公共前缀、递归后代及指定槽位搬迁；旧预留不再用于漫游/PMK和准入。原指令128场景，全量普通/race各1045通过，源码未部署。创建模板、其他绑定回调与完整Leave仍待核对，见[WLAN复查](wserv-copy-review-20261208.md)。

> 2026-12-08 复制续查：补源名称（HDAP双端setter）及成功落盘后向固定会话排队Reset；无效批次/保存失败不发Reset。WServ绑定同步和完整reboot callee仍待对齐，详见[复制核验](ap-copy-review-20261208.md)。

> 2026-12-08 追加HDAP RF核验：修正窄字段对端继承、模板角色/关闭射频门禁及V4 RRM信道写入，原始隔离158场景、全量普通/race各1036通过。完整复制名称/重启、WLAN和Leave仍待对齐，源码未部署，见[射频复查](hdap-radio-review-20261208.md)。

> 2026-12-08 原厂备份身份迁移：已补普通AP/CAP、完整HDAP关联及编号0，CLI和HTTP恢复均保留库存；兼容旧备份，恢复本地Mesh初始化位。另修复恢复插入待登记Join后，库存时间误压真实状态/快照/Mesh回调的路径。原始隔离执行330场景，全量普通/race各1024通过、2跳过；未部署现网。孤儿/损坏库、关联RF/WLAN、完整Leave及实体Mesh仍未完成，见[迁移复查](vendor-inventory-review-20261208.md)。

> 2026-12-08 HDAP备份续查：已补Go备份的完整配对身份元数据、全新恢复、编号冲突重映射、旧备份兼容与中断恢复；首次真实Join复用身份和配置，不重套模板。离线工具验证恢复/重启各两条离线关联、零会话；全量普通/race各1005项通过，源码未部署。原厂备份转换中的peer迁移、单端异常库存及RF/WLAN/完整Leave仍待补，见[复查记录](hdap-lifecycle-review-20261208.md)。

> 2026-12-08 HDAP名称续查：按原厂setter补双端名称传播与不变基础名分支，label/settings只去一次展示后缀；修正空RF列表经HTTP变nil导致RRM/控制签名误判。原始隔离执行308场景，全量普通/race各990项通过，源码未部署。另已离线复现：新目录恢复Config保留两条档案，但丢失HDAP关联库存；备份补齐及RF/WLAN/完整Leave仍在继续，见[复查记录](hdap-lifecycle-review-20261208.md)。

> 2026-12-08 HDAP续查第二批：已补双身份的MAC/ID/名称顺序、模板初值、提交后创建回调、离线peer恢复及本地Mesh关闭关联删除；第二端Join复用身份，私有peer保留CAP和封装角色，Discovery不猜peer。HDAP原始隔离执行增至298场景；全量普通/race各986项通过，源码未部署。关联RF/WLAN、命名修改、完整Leave/迁移仍待核对，见[复查记录](hdap-lifecycle-review-20261208.md)。

> 2026-12-08 HDAP第一批记录：修正Join忽略Board7/8对端方向的遗漏，直连及两种转发入口均在库存/初始化前拒绝错误方向。新增286组原始指令隔离场景，核实双记录写入及失败分支；全量Go/race各974项通过。该门禁当时不代表关联身份已创建，双条目后续进展见上，见[复查记录](hdap-lifecycle-review-20261208.md)。

> 2026-12-07/08 Mesh续查：恢复扫描、选CAP配对、射频状态保留、管理字段/master拆分及启动恢复已补；本次新增全局/本地关闭的普通子节点主动删除、离线role5经CAP Reset、删除日志恢复与旧回调/配对ACK隔离、公有/私有Join在旧Reset期间重连。最后一个手动WLAN绑定删除后保留服务启用而不扩大目标；页面同步支持未绑定状态。1031组原始指令隔离执行、Go及race各954项通过；源码未部署。HDAP关联身份生命周期、原厂组发送及实体Mesh切换仍需核对，见[本轮报告](mesh-dynamic-review-20261207.md)。

> 2026-12-07切换前核验：已补配置写入/旧快照失效，修正模式切换参与标记的生命周期和主链路/角色筛选。切换后64次master循环通过；当时全量测试/race各880项通过、99项合同/378个具名测试通过。见[追加核验报告](ac-entry-callback-reaudit-20261207.md)。后续实体AP接入状态见[部署记录](go-live-status.md)，仍不能确认完全等价或现场长期稳定。

# 原厂 UAC/Web 与 Go 对应核查

2026-11-27。本表描述当前源码；本轮复核开始时实验环境运行 `f0ebf98`，本轮整改与验证见 [复核记录](controller-revalidation.md)。本轮没有以原厂运行结果、假 AP 或外部设备试验推导调度策略。算法的入口、计算和时序依据见 [策略对照](mobility-parity-audit.md)，版本哈希及165个函数指纹见 [静态清单](mobility-firmware-evidence.json)。

[原厂目录](original-feature-inventory.json)列出23个 AP 控制器模块，[双向索引](uac-web-parity-map.json)记录保留/排除范围、Go对应文件、回归入口和参考代码。`python3 tools/check_parity_map.py --verify-firmware` 检查模块遗漏、未归类的 Go 源码和文件失配；[可执行行为合同](uac-web-behavior-contracts.json)及 `tools/check_behavior_contracts.py --verify-firmware --run-tests` 进一步绑定原函数/地址/哈希、Go符号和实际执行测试，旧配置源污染由正式启动行为用例验证。

| 保留功能 | 当前 Go 对应与本轮整改 | 主要依据/回归 |
| --- | --- | --- |
| 发现、DTLS、Join/Configure/RUN、心跳、重连 | cweng；会话epoch、同序号应答、重传/取消；统一 FIFO 将提交与ACK分开 | cweng生命周期/command_queue测试 |
| AP身份、名称、位置、设置、模板、分组、复制/替换 | management、options_capability、ap_names；自动IP分组、批量CSV命名及统一名称存储，Mesh和升级分支保留 | 原apmng_set、5da88c/5f70f0；group_strategy/management测试 |
| AP重启、复位、定时和升级 | operations、upgrade、firmware；镜像/型号校验、传输/重连/实际版本分开 | upgrade/schedule测试 |
| 无线服务 | Open/PSK/WPA2-WPA3、隐藏、编码、隔离、限速、MLO、时间计划、组播 | apmng_wserv；service_wire/reconcile测试 |
| AP/频率/精确射频绑定、VLAN、池、删除提交 | auto_binding、assignments、wlan_state、vlan_pool；cap92虚拟位序与原模型模式列表一致 | 729de0/6fa788；auto_binding/assignments测试 |
| 射频模式/带宽/信道/功率/时序/人数/性能开关 | radio_*；RRST改原有序策略，默认和AX两阶段初始化；UI模式编号名称修正 | 73abf0/5dd2d8/7301dc/7304f0；radio_*测试 |
| EDCA八队列、型号场景和命名规则 | edca；补规则目标、频段冲突、解绑和Join语义，修正队列默认/范围 | 74108c/725b88/741dd0/8ec530；edca测试 |
| a/b/g/n/ac/ax速率表、DCS、RSSI限制、公平调度 | rates/radio_advanced；按AP能力控制命令与表单 | apmng_rate/apmng_rf；rates/radio_advanced测试 |
| 双频优选、RSSI频段引导 | band_navigation与射频Reject；删除额外SSID/VLAN/射频状态门禁 | 633a60；navigation_interlock测试 |
| 关联许可、容量、负载均衡 | admission、mobility/balance；原返回码、即时DB更新、0b发现和原计数时钟 | 744b70/4f6f54；admission/balance测试 |
| k/v/r、PMK、无缝漫游调度 | mobility纯计算+admin适配；V4/V6策略族分别选择活跃选择器、原表/排序/回退、完整分包/AP并集；删除ACK冷却 | JAL4e713c、4e5638、4e46c0；mobility测试 |
| RRM信道/功率优化、规则和计划 | 每条规则独立选择V4 DCA/TPC或V6 SCA/TPC；分别保留测量阶段、分组、功率边界及失败保留；冻结集合和统一RF写门禁 | V4 4aef30→4b07f8/4b1750，v4-rrm-evidence.json；V6 527c70→so+ab44→5094/677c；rrm测试 |
| AP/射频/SSID/客户端状态、名称、下线、导出和历史 | 52/53/54/c6/bd、BSSID索引、终端识别；MLO内部peer与展示折叠分离，迟到/缺测不造事实 | 74a4b0/7b4a30/7b1e44；client*/bssid/terminal测试 |
| Mesh配置、授权、发现/配对/增删/拓扑、子AP会话 | mesh；成员持久化、独立子会话共享父传输队列、错误归属和父断开清理 | apmng_mesh；mesh_*测试 |
| AP执行的DHCP/ARP/ND防护、绑定/扫描、风暴/代理和USB | protection/storm/APOptions；旧新能力、容量及混合地址，完整编辑与下发 | 原相应AP模块；protection/arp_scan测试 |
| 控制接口、选择性AP DHCP | 绑定接口；Go DHCP精确TP-Link标识、普通终端静默、Mesh Discover特例 | dhcpserver测试；普通客户端DHCP/DNS/NAT只在实验工具 |
| 配置/Web/恢复 | 一个正式配置来源；旧SQLite WLAN/RF和JCS不参与启动；API、能力表单、持久化/恢复/失败状态 | main真实进程UDP污染旧库回归；config_store；UI 2能力/11页/50表单 |

## 不属于产品的原厂内容

- AC Linux的网络/VLAN/系统管理、机器监控、本机无线同步；只保留程序监听接口选择。
- RADIUS、Portal、认证状态/认证管理/PPSK认证、云管理、网络运维、WIPS/Sensor、远程审计/统计推送、抓包/FTP日志。
- AP蓝牙已按用户要求删除产品配置、HTTP路由、表单、运行状态和能力展示；参考协议编解码不代表开放功能。
- V6默认兼容模式2；本次按独立V4 1.4.3证据补入固定高性能模式1、自动模式0的数量触发/兼容态回退/信道重分配，以及共同信道ACS，需明确来源标记，见[版本边界](v4-high-performance-reference.md)。
- 共享Lua/SQL字段不自动算功能。rail字段明确不支持；central字段无当前有效消费链；calibration文件是批量命名。依据在策略对照中逐项说明。

## 证据的限度

源码推导/边界向量、Go UDP状态回归、HTTP表单提交、AP ACK、配置回读和实际空口效果是不同证据。本轮源码审查和回归不意味着穷举所有参数/型号，亦不意味着形式化等价证明。升级包缺失的flash profile容量/默认值不能拿重建QEMU配置补成“原厂值”；V4也未据此认定等价。本轮代码验证与部署状态单列在复核记录；多AP真实互通和硬件长期行为仍应另记兼容性结果。

历史设备测试保留在 [go-live-status.md](go-live-status.md) 和 Git `587d414` 的旧表；旧“最少联动”“ACK冷却”“可切换网络模式”和BLE完成记录已被本轮范围/源码结论取代。

## 原AC备份迁移的版本边界

新增[离线迁移与缺项核对](vendor-backup-import.md)。完整静态型号库84型号/102硬件版本已逐字段对照原加密库；现代AP另按报告与固件索引协商库处理。V4.0配置格式2.0.2备份的19个客户端名称从认证DB的独立表保留，其他认证和AC Linux配置排除。该备份的固定高性能mode1现已保留；模式控制/共同信道/候选/估速按官网V4 1.4.3选择，PMK已双版对照并单列V4 NULL缺陷修复，不宣称完整1.4.4逐函数等价。转换未部署。

V4/V6的入口、候选、估速和PMK审查见[跨版本复核](cross-version-mobility-review.md)；确定固件缺陷与保留疑点见[异常行为清单](firmware-mobility-quirks.md)。
