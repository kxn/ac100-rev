# 物理频段继承、模板与 AP 间接执行复查（2026-12-08）

本批接续 [单射频变频核验](wserv-frequency-review-20261208.md)，仅修改源码与隔离工具，未部署、未重启、未改现网。

## 发现并修复

1. **配置复制用旧频段校验新参数。** 原厂 `rdmngr_api_for_apmngr_copy@612640` 调用真实 `rdmngr_db_rd_inherit@61c77c`，复制父级72字节 common，包含所选频段，重写目标RD id，保留运行态尾部，再发 DB update2。Go 现在先选目标的对应频段 profile，再校验和复制 RF；额外源 radio 仍按目标数量跳过，关闭源 radio 保留目标旧值。
2. **配置复制误进 JCS 变频监听器。** 原厂上述继承不经过 `rdmngr_callback_proc(2,old,new)`；event8 后续有独立 WLAN 复制监听器。Go 增加 `managementCopy` 来源区别，普通 RF/继承编辑保留变频监听器，配置复制按 event8 处理。否则即使源、目标都有同一条关闭服务绑定，额外清理也会让原厂本应保留的行消失。
3. **首次模板继承丢失物理频段。** 允许存储和继承模板中的0/1频段，按所选 profile 计算默认值/能力；关闭源 radio 不继承。首次登记复制到独立 AP 档案，后来编辑模板和重连不会改写这些旧 AP。普通、HDAP 预建/继承及原厂模板备份转换均接入此字段。
4. **模板编辑和服务刷新使用了错误的 RF 视图。** 已知型号模板变频时按新 profile 重置 common 后叠加请求，OFF 保留旧频段；其独立 WLAN DB 以 role0 走 ALL/AUTO 清理和自动绑定。无线服务后续刷新按模板存储频段排序，不借用库存 AP 的初始频段。模板计划和 AP 实际绑定相互隔离，保存失败不发布结果。
5. **型号更新可能沿用旧备用频段，WLAN 回调也可能读到旧视图。** `rdmngr_db_ap_model_update@61dd98` 调用 `apdb_get_dft_radio_freq_by_id`。Go 现在显式写新型号默认频段，覆盖原来继承的频段，并在 WLAN model listener 前更新能力投影。针对旧role5→新role6、2.4G/5G分别绑定不同服务的用例，确认不会把新2.4G radio误映射到CAP的5G服务。

6. **多radio修改提前展示了最终CAP频段。** 原bulk setter在每次 `rdmngr_db_rd_entry_set` 后立即调用callback2，再处理后续RD。Go现逐条推进能力视图并让后代读取中间状态。新增关闭自动服务、CAP两radio互换频段的用例：子AP的2.4G旧行先失配被清除，后续源行关闭时不能重新加入；5G相同行可保留。最终投影一次完成会错误保留2.4G行。本组只核对该静态顺序与既有单回调/复制规则，未执行整个bulk JCS解析及跨AP顺序。

## 原指令证据

[AC 执行工具](../tools/audit_frequency_inheritance.py) / [128个场景](frequency-inheritance-evidence.json)固定 V4 UAC SHA256 `ddc30fd8aa14e206eaa119e403a4ada64584bef84020c825b8c579bfa4153c68`。实际连起来执行 inherit/copy 两个监听器、get_status、rd_inherit、rd_update 共5函数，覆盖两radio的源enable组合及两端频段组合。索引/容量/型号/锁/内存/队列是替身。原函数核对完整72字节复制及尾部保留，Go逐场景比较频段/enable，并另检查公共参数继承；不宣称 Go 内部结构与原始72字节格式相同。7个指纹里 model_update、WLAN copy 只是引用锚点，不计作这组实际执行。

## AP 收到 private08 之后

本次从 `CWVendorInfo_custom_radio_param@3cff90` 的 **type8、offset0x58→0x91f30** 追到间接 apply，未把它漏作普通无符号函数。XAP3007 DMS SHA256 `18a94b5513a50f71151c6a95b8871125fa2b641000f9b14c0a95690dee75ff51`。

[AP 工具](../tools/audit_ap_radio_cache.py) / [288个场景](ap-radio-cache-evidence.json)实际执行7个 ARM 函数：private08 parser、间接 apply、mode/width 转换、RF cache getter、method setter、`effectCacheCfg`。模型/列表/协议字节读取/分配/锁/终端通知等明确替代。

执行确认：private08 apply 先改 RF cache、标记 method1，尚未执行模型写入。之后由隔离工具显式调用 `effectCacheCfg`，原指令按 RF write→table notify→reload→config notify→MD5→flush 顺序提交并清空缓存。Go 输出逐场景与实际执行的输入字节比较，包括16/20字节形式、网络序客户端上限、模式/带宽和 RSSI 字段位置。

接收分支使用的是 **`gACCapabilities`，即 AC 的能力位**，不是 AP 自报位。AC bit25 会覆盖旧式 RSSI kick 值，word1 bit19 选择两段相同的缓存写入路径；本组覆盖两侧分支，但只将相容输入形式与 Go 编码对应，尚未证明所有 Join 能力组合的协商结果。该覆盖由原厂 AP 自己执行，不能据此推断现场漫游异常由此引起，也不因此调整漫游参数。

## 验证与未完成范围

全量普通/race各1268项通过、2项跳过、16个包通过；140份合同的556个具名测试均在两份完整JSON日志中确认通过。vet、纯Go独立构建、固定固件指纹和双向索引检查均通过。合同检查器新增 `ap-binary`，只接受已登记 AP 固件，验证整包及函数/间接表指纹。

以下仍不能称完全对齐：完整模板JCS/字段校验、跨AP/异常中间状态、模板型号没有能力库存时的原厂APDB查询、历史Go模板缺少WLAN数据库时的原厂槽位恢复、不同HW/部分/损坏型号与6G物理频段、异常SQLite/异步队列失败、原厂全量配置摘要、private41入口到提交调度、paired RE专用提交分支、模型通知回调到驱动ioctl及实际硬件执行、实体回传切换与长期运行。本批的 cache commit 是显式隔离调用，不能替代这些路径的证明。
