# 易展 Mesh 动态路径复查（2026-12-07）

2026-12-08 已补复制事件的WLAN角色/频段/递归子节点处理，具体范围和未完成回调见[WServ复查](wserv-copy-review-20261208.md)。

2026-12-08 追加HDAP RF核验：修正窄字段对端继承、模板角色/关闭射频门禁及V4 RRM信道写入，原始隔离158场景、全量普通/race各1036通过。完整复制名称/重启、WLAN和Leave仍待对齐，源码未部署，见[射频复查](hdap-radio-review-20261208.md)。

2026-12-08 后续已接入原厂备份的普通CAP/完整HDAP身份迁移，并修复恢复与待登记Join交错时的状态丢弃（原始隔离330场景、全量普通/race各1024通过、2跳过）；[迁移复查](vendor-inventory-review-20261208.md)保留异常库和实体Mesh未完成边界。

2026-12-08 后续已补Go备份中完整HDAP身份对的导出、新目录恢复、编号冲突与中断恢复（全量普通/race各1005通过、2跳过）；原厂备份转换仍有peer迁移缺项，详见[HDAP复查](hdap-lifecycle-review-20261208.md)。

2026-12-08 追加核对了单AP本地开关的同步提交、master中的数据库更新顺序，以及启动库存恢复与普通Join的区别。随后补齐全局/本地关闭的普通子节点主动删除、离线role5经CAP Reset、持久化删除恢复、迟到配对ACK隔离及删除后两种转发Join重连。

本轮以已解包的 AC V4 UAC 和 XAP3007 V1 DMS 为主要依据，沿消息入口、主节点回调、射频回调、定时器及同连接角色变化反查 uacgo。修正均为离线源码修改，未部署、未重启现网、未切换 AP 回传方式。此次复查不能作为 Mesh 全量等价或新型号兼容性证明。

## 有线、无线与频段

3007 支持有线及无线回传。AP 的 `bh_db_is_need_build_backhaul@14aad0` 对两个无线频段都先调用 `self_device_uplink_wired`：确认已有有线上联时返回“不建立无线回传”。已用原始 ARM 指令执行 8 个隔离场景，覆盖有线/无有线及频段0/1/越界值；拓扑判定本身是明确替身，没有插拔真实网线。

无线回传的正式配置项为模式1“高带机量”，使用 5 GHz；模式2“双链路”，使用 2.4 GHz 与 5 GHz。3007 AP Web 的 `bhSetMode values=1,2` 与[官方手册 2.1.2](https://service.tp-link.com.cn/download/20226/TL-XAP3007GC-PoE_DC%E6%98%93%E5%B1%95%E7%89%88%20V1.0%E7%94%A8%E6%88%B7%E6%89%8B%E5%86%8C%201.0.0.pdf#page=26)相符。未发现可单独选择“只用2.4 GHz”的正式配置项；不据某个允许建立2.4 GHz链路的分支推断所有情形都可维持2.4 GHz单独回传。

原厂 AC 默认回传模式是1。Go 界面现采用相同默认值、只展示1/2；导入配置中显式的0仍原样发送，因为原厂 JCS setter 也会保存并转发0，不能擅自把它改成1。

22:19（Asia/Singapore）只读观察：楼上2、楼下均 RUN，均为 Mesh-capable 普通 AP；两者 `mesh_parent` 为空、Mesh子节点表为空。当前为 AC 分别管理的两台有线 AP，没有观察到它们互为易展主子节点。有线受管和“保持易展子节点身份走有线”需要区分；本轮未进行实体回传切换实验。

## 已修正的差异

| 路径 | 原厂依据 | 修正 |
| --- | --- | --- |
| WAN 状态初始化、主节点下发及续发 | `mesh_global_config_init@4ba47c` 默认2；`mesh_wtp_packet_send@4bcc94` 最后调用 WAN sender；`mesh_wan_status_send_interval@4bdac4` 每600秒重装；sender `4c4ff4` 选 main44/sub2、角色1/2/3，ACK请求、private76/sub24 | 增加运行时 WAN 状态、接入时下发、600秒续发和显式状态通知入口。入队与状态读取在同一锁内，旧 ACK 不覆盖新状态；实际master身份与普通配置代次分开，无关设置不重放WAN、不丢弃其ACK；该状态不计入配置提交身份，也不通过宿主机路由猜测联网情况 |
| Config Status 的角色限制 | `_mesh_pkt_config_status_req_listen@4c0628` 只处理角色1/2/3/4/6/8 | 普通非Mesh角色、封装路由角色5、sensor角色7不再获得该响应里的Mesh凭据 |
| 管理密码与回传凭据联动 | JCS 更新分别比较各字段；回传 sender `4c4084` 仅 CAP，密码 sender `4c3aa8` 为 CAP/RE；Config 响应仍是 policy/password/backhaul 顺序 | 修改管理密码不再重发回传凭据；运行时回传与密码分开发送，仅发送变化部分。RE 在 Config 阶段仍得到完整凭据，运行时回传变化由 CAP 传播 |
| master 控制的角色与顺序 | `4bcc94`：CAP成员列表、CAP开关、适用角色auto、回传模式、WAN状态；CAP-router/XVR由全局开启时强制开启本地Mesh开关 | 限定成员/开关/auto接收角色，补齐主路由/XVR覆盖规则；保留单独ACK请求的顺序 |
| 子节点换上联的配对查询 | `4c2520`：已知候选且 `kind==1`、global auto、CAP临时窗口三者之一成立 | 移除人为的 `kind<=1` 限制；已知节点可按原条件跨 CAP 请求。保留程序显式成员撤销、退役身份的授权边界 |
| 临时授权的发送失败分支 | 同一 listener 对 subtype20 的 sender 返回值不作条件判断，RE先向自身、再向CAP尝试发送；sub13表示策略许可 | 排队失败记录错误，但不再改写为原厂没有的策略拒绝；第一次失败也不跳过第二个目标。许可结果不被误当成两端已经安装规则或已ACK |
| 临时漫游窗口和关闭 | `mesh_jcs_global_set@4bf6c0` 在 global auto 变化时关闭各CAP窗口；auto sender角色mask为 `0x15e0000` | 全局auto变化取消旧1800秒窗口并使旧超时回调失效；发送使用相同角色范围；引擎关闭后迟到回调不能再装新timer |
| 同连接角色/CAP切换 | AP role/cap回调按新的数据库角色选择控制目标 | 角色或父CAP变化使旧生产器失效并唤醒重算；Mesh缓存加入role/parent，变化后不再生成旧角色的新命令。原厂回调在等待ACK前已提交的FIFO命令仍保留，迟到ACK不能覆盖新代次 |
| 退出双链路后的射频数据库状态 | `mesh_set_rd_cfg_to_re_handle@4bea34` 和 `FUN_004bde50`：copyFlag0保留子节点已有信道/功率/模式/带宽，只继续处理容量等字段 | 引入 `mesh_radio_state` 保存被释放频段的当前值，随配置备份/恢复持久化；独立RF输入变化或型号/硬件身份变化使旧保留值失效。支持重复切换模式、后续CAP修改、替换身份，不倒退到更早的独立草稿 |
| 未处理频段的射频复制 | V4 `4bea34` 只处理freq0/1 | 不再因“双链路”条件把其它频段当作5 GHz复制；不因此宣称V4已支持所有新频段的Mesh |
| 全局启用后的已知节点恢复 | `4bf514` 等待60秒；`4bf1a4` 扫描120秒；`_mesh_auto_pair_task@4baec0` 每秒查询已知idle候选，只有旧CAP出现在候选链路中才逐个pair；`4bcc94` 在恢复期下发空RE列表 | 增加显式 `recover_known` 启用选项、全局扫描API与同一锁保护的状态机；恢复标志和RE表在每次master回调采样，标志改变不使整批主节点配置失效；仅在全局关闭→开启时消费恢复选项，不持久化为可重放命令 |
| 发现窗口到期及取消 | `4bd8f4` 使idle0→expired4、结束恢复；30秒后pairing1→failed3，300秒后清表；停止请求先取消等待 | 增加120/30/300秒分段、替换/取消、配置恢复后清理；计时基于本次回调时间。启用的离线CAP也计入扫描范围；没有CAP时保留原厂恢复标志未被回调清除的边缘状态，允许显式停止 |
| 扫描期间的混合上报 | `_mesh_pkt_wtp_event_req_listen@4c2520` 在扫描状态且存在sub1时进入发现DB路径，跳过普通sub16重操作；空发现列表也选择该分支 | 加入发现回调，修正先前可能提前配对的路径；sub16缺失时不建立候选，存在但无对应MAC时按原厂默认router/允许策略处理 |
| 候选链路更新与离线 | `mesh_db_discover_list_add@4b9528` 接受同MAC多路径；`_mesh_db_discover_link_info_compare@4b68a0` 有线优于无线、其它比较有符号RSSI；较弱同CAP链路提前返回，不更新元数据 | 取消重复MAC整包拒绝；每CAP保存较优链路，保留其它CAP路径；弱报告不改变许可状态。CAP离线、换连接、转为RE删除其链路，最后一条删除时清理候选；回调与轮询合并都执行清理。只有原厂接受的Mesh角色Join使pairing1→joined2 |
| 跨CAP链路顺序与手动选择 | `4b9528` 保存扫描中实际链表顺序，并非全局按RSSI排序；同CAP较优替换保留选择标志，新CAP有线链路清除旧标志。`4b9418` 在首个有线链路处停止查找，只设置所选标志、不清旧标志 | 按原始插入/替换分支保留链路顺序与标志，补扫描期idle候选的选CAP接口。原始指令序列确认-80/-60/-40三CAP先后出现时顺序为CAP2/3/1，不能自行换成最强CAP3 |
| 扫描后的按CAP分组配对 | `_mesh_collect_pair_list@4bc18c` 选首个手动标志，否则首链路；每CAP50条，第一组溢出终止整个收集。`mesh_jcs_trigger_pair_all@4bbfb8` 逐CAP提交，失败继续下一CAP，成功后标记pairing | 补全全网pair-all入口和候选界面。先持久化显式许可，再同锁内入队；不等待前一CAP的ACK再提交下一CAP，不将入队/ACK当作Join或拓扑完成。保留程序已有显式成员撤销边界 |
| 无目标地址及恢复结束时序 | `4c14ac` 有效但空地址集合返回成功、调用方仍推进pairing；`mesh_db_re_auto_add_state_set@4b92bc` 仅加锁改位 | 原厂角色/能力/主备过滤后无目标时推进候选状态；实际排队失败则不推进。取消此前恢复位变化时对所有CAP的master代次失效和重放；下个真实master读取新的恢复位/RE表，扫描到期不额外重发Mesh及其它主节点控制 |
| 管理修改与master初始化分离 | `mesh_jcs_global_set@4bf6c0` 顺序为变化开关21、变化回传10、变化密码15、变化auto14、请求里出现的回传模式23；master另有11及24。Lua `do_settings` 补全缺省enable/SSID/key/auto/mode | 公开HTTP保存后、返回前按字段阶段遍历目标AP同步提交；不等待后台worker或前一批ACK，不合并连续保存。普通编辑不附带成员表、其它开关和WAN整包。部分JSON修改继承旧设置；相同模式只要经过Mesh设置接口仍通知，HTTP重复保存的通知序号不计配置身份、不额外制造checksum提交 |
| sender返回与ACK边界 | `local_serv_packet_send_single@5994f0` 提交manager event后返回。master在同步提交失败处返回，global setter各字段sender返回值独立忽略 | 单次生产器先提交全部适用FIFO命令再等ACK；同步提交失败时master停止，设置字段继续。异步否定ACK不撤销后续已提交命令，也不套用通用策略的30秒业务重发。已提交与已确认状态分开，旧编辑等待超时不覆盖同master的新编辑 |
| HTTP、master回调与通用设置交错 | `uac_mesh_init@4c01f4` 注册优先级125的真实master回调；`apmngr_ap_edit_mesh_switch@52dc54` / `apmngr_set_ap_mesh_switch@52d9f0` 在global关闭时不发本地开关 | 实际OnMaster同步入队，紧随的checksum resync不重复Mesh批次；ACK按实际master/编辑隔离。通用AP设置移除重复21，防止global关闭后被本地true重新开启。无Mesh配置时仍发送关闭、auto关闭和默认模式1；成员表来自已知数据库，不因global关闭一律清空 |
| 全局开关与AP本地数据库位 | `handle_global_mesh_switch@4c46d8` 在通知前按mask0xe0000更新CAP数据库；`mesh_switch_set@4c0f38` 关闭清全部CAP，开启只强制role2/3；AP editor global关闭时返回、省略字段保留、role2/3强制1 | 全局设置在同一次持久化写入中更新已知在线/离线CAP的本地位；普通CAP重开后不恢复旧true。AP设置入口保留被global门禁挡住或省略的本地位，路由/XVR角色强制开启。未改写其它档案字段 |
| master强制本地位的存储顺序 | `4bcc94` 在RE列表sender成功后调用 `apmngr_db_ap_mesh_switch_update@53cde8`，再调用21；DB更新只存字节并通知SQLite，不触发master或checksum | role2/3在成员表提交成功后落盘；成员表同步失败不存，后续开关提交失败仍保留。内部更新不使其它AP回调代次失效，不额外生成配置提交；发布的新签名使用更新后的数据库位，后台不重复初始化 |
| 单AP编辑的同步提交与迟到ACK | `apmngr_set_ap_mesh_switch@52d9f0` 比较存储字节，变化时先更新DB、调用21，返回时尚未等待ACK；sender按main44和CAP角色选择目标 | 单AP HTTP保存后、返回前入队变化的21；关闭global或字节不变时不发。为每AP增加独立编辑序号，关/开/关等重复值的旧否定ACK不能覆盖最后一次编辑。关闭后的普通子节点清理见下方主动删除行；HDAP常规关联删除后续已补，完整生命周期仍待核对，不能将此行视为整个setter等价 |
| 启动库存恢复与普通Join分离 | `mesh_db_init@4bacb4` 的两次foreach恢复CAP和其它角色，才调用 `_mesh_ap_entry_init_from_ap_entry@4b8a2c`；普通 `mesh_cb_for_ap_join@4bd590` 不调用本地开关setter | 启动读取库存后恢复role2/3本地开启，以及已有RE父CAP的本地开启，并在New返回前落盘；不创建未知父节点、不恢复在线状态。普通Join/重连不执行此项启动恢复；重复启动不重写已满足的位。此前将该visitor称为Join路径的判断已纠正 |
| 关闭时保留发现状态 | `mesh_stop_re_auto_add_proc@4bf600` 只取消恢复等待；global setter仅在开关变化且recover置位时调用 | 普通关闭保留发现/恢复状态，带recover关闭仅清恢复标志和等待，不清正在进行的发现与缓存；配置恢复仍清理旧运行时状态 |
| 管理密码校验 | 原Lua `check_web_password` 为6..15字节、`^[%a%d%p]+$`，与Mesh开关无关 | 不再接受空格，关闭Mesh时提供的非空密码也按原规则校验；未提供时保留旧值 |
| 界面含义 | 原厂 `re_auto_switch` 是易展子节点自动漫游 | 将“自动接入已知AP”改为“子节点自动切换上联”，保持已有 `auto_add` JSON字段兼容 |
| 全局/本地关闭时主动删除 | `_mesh_del_all_re_router`先Mesh DB后AP DB；`4bf6c0`旧global且未recover时在字段发送后收集子角色4/5/6/8；`4be838`先CAP自身MAC解除配对，再删除子AP | 按相同触发条件执行主动库存清理；role5关闭优先，即便recover为真也删除。普通子节点释放身份号、档案、RF/WLAN拥有记录、正向成员记录及客户端位置；保留服务全局开关和显式拒绝规则。HDAP常规关联删除后续已补，完整生命周期另列未完成 |
| 删除回调与最终Reset | `apmngr_ap_delete@52e7d8`：地址选择、DB删除、Leave1/Delete3/free-id、同步删除，最后Reset1/3；`mesh_cb_for_ap_delete@4bd6f8`：global开时child-MAC解除配对后删Mesh DB | 将数据库身份删除与传输存活拆开；已接收FIFO保留，删除后的新业务/上报被隔离，最终Reset仍能ACK；Reset入队失败不撤销既有命令；AP DB删除失败跳过删除回调但仍Reset。离线role5使用存活CAP的75转发，不创建可见AP库存，不误复位父CAP |
| 删除与异步回调、重连交错 | 原厂同步数据库/回调顺序；Go异步传输及多JSON文件另需隔离 | 删除日志按连接截止时间恢复中断写入，较新Join不受旧日志影响；旧上报/轮询不能复活库存，待配对任务停止后迟到ACK不能重授许可。公有75/私有76的新Join可替换仍待旧Reset的已删子会话，旧transport清理/ACK不能删新连接 |
| 最后一个无线绑定删除 | `_uac_wserv_ap_del_cb@5dcd80`→`wserv_db_ap_del@5f1a28`→`_wserv_rd_del@5e9ba0`清绑定，不清服务全局enable | 用`bindings_explicit`表示空手动绑定，保持服务启用且不分配任何WLAN，避免空数组变全部AP。原厂备份导入、页面显示/编辑/保存同步保持该含义；关闭限速时禁用依赖输入，允许保存原始零值 |

原厂 WAN 通知在 3007 经 `master_handle_ac_wan_status_event@188e04` 进入 FIT/主控状态检查；状态变化时广播控制器信息，必要时更新 CAP 信息，属于实际拓扑输入。新 `POST /api/mesh/wan-status` 接受 `{"wan_status":0..3}`，对应原厂 `ac_mesh_wan_status` 的运行时入口；`GET /api/mesh` 返回当前状态码。本轮没有调用现网的写入口，也没有给状态码额外附会未经确认的联网含义。

## 核验范围和证据

[离线执行脚本](../tools/audit_mesh_paths.py)及[原始函数指纹/结果](mesh-dynamic-review-evidence.json)记录 **1031 个隔离原指令场景**：18组master调用、18组global关闭master调用、116组全局/本地开关门禁、1组初始化回调注册、20组全局开关数据库修改/通知、20组AP删除协调器、8组本地数据库字节写入/SQLite通知成功与失败、145组启动恢复/阶段及重复初始化、72组本地关闭回调与关联AP身份、72组Mesh删除回调与3组全局role5删除器、12组WAN值/能力、1组WAN timer、9组Config角色、216组配对查询、8组射频copy flag、11组发现/恢复timer、48组候选状态/链路比较、6组恢复任务循环、6组混合上报分支、8组旧CAP候选筛选、8组实际链表更新、33组选CAP/分组收集、29组Join角色及空目标、8组分组发送/恢复位setter、37组全局setter字段/恢复/删除触发条件、90组master提交失败边界、8组AP有线门禁。数据库、地址选择器、内存/组包、timer注册和send是明确替身；master记录的是sender入口，不等于所有入口都经过能力过滤后发出了包。全局setter场景中的foreach与`apmngr_ap_delete`仍为明确替身，只验证删除触发条件、调用次序和参数。另20组单独执行了原始`apmngr_ap_delete@52e7d8`协调器，覆盖角色0..8、在线/离线和DB删除失败；确认先active-dec/DB删除，成功后leave1/delete3/free-id，再同步删除和Reset1/3，role5经父CAP定向。这20组中的DB删除体、回调体、地址选择和网络发送仍为替身。另72组执行`mesh_cb_for_ap_delete`，覆盖角色0..8/global/发现/子列表，确认CAP先删子再删Mesh DB、子角色global开时先child-MAC解除配对；3组执行`_mesh_del_all_re_router`，确认Mesh删除先于AP删除且失败停止。Go实际库存清理另由HTTP/本地UDP路径验证，不能由原始协调器的替身推断。新增72组单独执行 `close_ap_mesh_switch_cb@4be838`：原始函数先在发现期清CAP链路，按子角色与global条件提交携带CAP自身MAC的解除配对调用，再调用子节点删除，并查找/删除子条目+0x298指向的关联AP。此处删除callee、DB查找和发送仍为替身；本次Mesh删除提交时Go只补普通子节点，后续HDAP创建及本地关联删除见独立报告；不能把这72组原始回调执行当作整个HDAP生命周期已实现。未运行完整原厂AC、AP服务、内核驱动或无线硬件。

Go 回归使用本地 UDP AP 模型，覆盖实际出队的凭据/控制顺序、周期续发与通知、查询队列满、旧generation/旧连接、等待ACK中角色切换、取消窗口与关闭、射频多次切换及导出恢复。新增全局恢复60秒等待、扫描分段状态、原CAP选择、混合上报分支、同CAP有线优先、实际跨CAP链表顺序、手动选择和分组配对边界、CAP回调/轮询离线及换连接清理、恢复位变化不重放master回归。新增部分设置、重复保存、运行时字段顺序、负ACK后不截断已提交命令、无业务重发、旧等待不覆盖同master新编辑、WAN待ACK跨无关配置代次及关闭时密码校验回归。新增全局关闭/重开/后续master及离线CAP本地位持久化、AP编辑global门禁/省略字段/路由角色强制位回归。新增真实HTTP/Manager.Run等待ACK中连续保存、多AP字段阶段、实际master及紧随resync、不依赖worker的提交、请求取消后已保存命令继续入队、关闭时发现状态保留、通用设置不重复开启、无配置时清理AP残留开关回归。新增master成员表/开关提交失败时DB写入边界、内部DB更新不额外触发master、后续角色变化读取已存本地位、Manager.Run等待旧ACK时连续本地切换及重复值旧否定ACK隔离回归。另覆盖真实New读取库存、global开/关、各类RE父节点、未知父节点不创建、重启幂等及普通Join不误调启动visitor。新增普通子节点主动删除/Reset、库存与资源释放、新Join重新准入、断写恢复、离线role5和迟到配对ACK回归；公有75/私有76在旧Reset待ACK时立即Join及迟到清理不误删新连接亦有覆盖。最后一个手动绑定删除后HTTP、持久化及原厂导入保留全局enable而不分配WLAN。截至本轮Mesh主动删除提交，全量普通与race各 **954通过、2跳过**；`go vet`、纯Go构建、Python语法检查通过。该提交的108个行为契约中的453个指定测试均逐项匹配对应全量普通/race通过事件。后续HDAP入口/双身份修复、990/2全量回归及113合同/468具名测试见[HDAP复查](hdap-lifecycle-review-20261208.md)。

本次页面回归使用只读历史API快照和拦截的模拟写请求，未连接现网写入口。`tools/check_admin_ui.py` 的两套能力配置各检查34页（分别36/79次模拟写），脚本错误为0；新增启用但未绑定AP的服务显示、编辑、保存及关闭限速时零值字段禁用检查。候选上联选择、无线/有线选择限制、pair-all和停止/启动扫描交互继续通过。

既有公有75转发、私有76/sub4虚拟Join、主备继承、重传及父传输断开回归继续通过。没有用这些测试替代原始分支检查。

全局恢复接口：`POST /api/mesh` 可在全局关闭→开启时携带 `recover_known:true`；`POST /api/mesh/discovery` 接受 `{"action":"start"}` 或 `{"action":"stop"}`，扫描期间/保留期状态由 `GET /api/mesh` 的 `discovery` 字段返回。恢复等待期间手动start与原厂相同为成功但不跳过等待。`POST /api/mesh/discovery/select {"mac":"...","cap_ap_id":"..."}` 标记上联；`POST /api/mesh/discovery/pair {}` 配对当前可配对候选，返回分组任务，个别排队失败体现在对应job.error，成功组不受影响。既有逐AP操作作为程序扩展保留，不能替代全局接口来证明原厂全局工作流。

边界仍需明确：本轮覆盖了上述全局恢复扫描/自动配对管理流程，同时保留程序已有的显式成员撤销策略。原始函数执行中的数据库/计时/网络服务为替身，不是整个固件或驱动的连续运行。真实有线/无线切换、混合多跳与不同新AP型号仍未做实体试验。因此，不能宣布“Mesh已经完全对齐”。


## 后续仍需逐项核对

这些不是已完成项，不能据本轮测试将整体目标标记完成：

- 全局/本地关闭的普通子节点主动删除已实现，覆盖库存、资源、回调与新Join；仍未完整覆盖原AP删除回调注册表的每个模块、原厂组地址集合/批次与失败后网络worker的所有交错，不能据普通子节点用例声称所有AP删除行为等价。
- 子条目+0x298是`hdap_peer_id`（`apmngr_db_hdap_add@5402a4`创建的关联AP身份，SQLite恢复也写该字段）。后续已补Join方向门禁、双身份常规创建、独立控制器重启恢复及本地关闭查找/删除peer的路径；模板、ID及名称按原厂顺序处理。尚未覆盖完整RF/WLAN联动、所有Leave/try-delete和配置迁移，不能据此声称完整关联生命周期已完成，见[HDAP复查](hdap-lifecycle-review-20261208.md)。
- 本轮验证了跨AP的字段阶段顺序；每一字段内原厂组表、地址集合及网络worker的精确遍历顺序尚未证明与Go的EntryID/MAC排序相同。实际master只核对了Mesh优先级125回调，不能推及整个master回调系统全部对齐。
- 未配置Mesh的控制默认值已补齐，但没有凭空生成原厂默认回传凭据；不能据关闭控制包证明未配置时Config凭据完全相同。
- 实体有线/无线回传切换、多跳、新AP型号驱动回调与长时间连续运行仍缺实机证据；本轮未触碰现网以获取这些证据。
