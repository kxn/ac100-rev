# 原厂配置摘要字节流复查（2026-12-08）

后续[运行接入复查](native-checksum-runtime-review-20261208.md)已将完整来源的总摘要接入实际private41发送；缺失来源仍明确走旧JSON路径，提交timer尚未替换。下文是该serializer批次当时的状态与证明范围。

本批是完成原厂摘要替换所需的序列化和原始指令证据。**运行时 `admin.commitAP/checkpoint` 尚未改用此模块，当前仍是 JSON marker；不能据本批声称提交算法已对齐。** 未部署、重启或写入现网。

后续 [RF 来源投影复查](rf-record-projection-review-20261208.md)已补未过滤配置到50字节 RF 记录的转换、SQL 来源与 Known mask，并修复型号重置保留 RSSI、native0/-1 的 HDAP 分支及 Mesh 冻结来源。WLAN/IP 与总运行提交仍未接入，不能将 RF 子链路的摘要对照扩大为整个摘要完成。

再续 [WLAN 恢复回调核验](wserv-restore-projection-review-20261208.md)执行原 callback101场景，修复导入时文本/整数开关、部分 ushort 低8位恢复和 SQL NULL。该批尚未生成完整 WLAN checksum 记录。

后续 [IP 原生状态核验](ip-state-projection-review-20261208.md)已补 IP 槽位、28字节输入、FIFO编辑与恢复重建。151个有效恢复/边界及4条171步动态轨迹直接比较原记录、collector与 IP-only MD5；总摘要的运行时替换仍未完成。

再续 [WLAN core与恢复复查](wlan-native-core-review-20261208.md)已补217字节来源投影、71个SQL场景和144个JCS/SQL重载场景，修复Go启动/管理恢复没有按原SQL规则重建字段的问题。PSK编辑的443..445三字节来自未初始化栈区，未知时不填零；完整聚合与运行提交尚未接入。

## 实际执行的原厂路径

[隔离脚本](../tools/audit_native_config_checksum.py)执行原厂 `rdmngr_init@617ee8`、`uac_wservice_init@5e01a0`，捕获其真实 `apmngr_callback_register` 输入，两个 callback 的优先级都是110，指针分别是 `613130` 和 `5ddcc8`。注册比较、原始链表插入和遍历均执行原指令；按这两个模块的初始化顺序，RF 在 WLAN 之前。原厂 main 中射频初始化早于 WLAN；本工具没有运行完整 main，也没有执行其余所有模块的初始化或证明全局注册表穷尽。

`apmngr_checksum_caculate@52b030` 实际调用 `apmngr_callback_proc@52a504` 的 case5。RF 和 WLAN 的数据库迭代器、贡献函数、rate读取及IP表迭代均执行原指令。进一步接入原本体 `MD5_Init@51be78`、`MD5_Update@51beb4`、`MD5_Final@51bfd8` 和 `Transform@51b350`；正确设置 PIC t9、原始 GOT 与 padding，只有 memcpy import 使用 libc 替身。最终原厂MD5与 Python 标准MD5对同一贡献流的结果逐例比较。

数据库表由合成的原始大端记录构造，非现网数据。分配、锁、配置读取、AP/型号/能力查询、原生编号映射、模块依赖服务和线程创建均为明确替身。两个初始化函数的前置 DB 服务成功，不代表已运行原厂SQLite、消息worker或操作系统服务；所有外部直接callee有显式地址白名单，新callee不能默认为成功。

## 摘要的内容和顺序

- 射频按模型radio顺序取已占用、有效且启用的记录，RF迭代器最多收集8条。每条加入 RFEntry 的 `[8:58]` 共50字节，再加入rate前48字节；频段1且型号支持11ac时，追加rate `[48:60]`。记录中未参与摘要的身份/运行字段不能因完整JSON变化而凭空参与。
- **role5只跳过WLAN摘要回调，仍计算RF贡献。** 不能把整个AP摘要一并跳过。
- WLAN只遍历启用radio，按radio、WLAN本地slot顺序。无cap63时跳过关闭/未使用服务；有cap63时加入4字节enable并允许关闭行参与。SSID MLO能力使4字节MLO开关先参与。
- 复制服务配置后，将原来的默认VLAN字段替换为该radio-slot绑定的VLAN。然后从core偏移300加入0xce字节；cap43时为0xd9字节；最后加入大端32位radio ordinal（radio-1）和1字节slot。
- WLAN结束后，cap43使32个IP表槽中活动行的 `[4:32]` 参与；不是只散列界面中的地址字符串。最后，cap65使AP region字节参与。
- 模型记录的原始padding也属于被散列区间，不能只拼接可见字段。合成记录使用非零字节填充，避免全零padding掩盖偏移或长度错误。

这些是本批观察的正常数据库路径。原厂 callback 失败、重试、部分列表构建失败，以及数据库状态异常下的部分摘要尚未加入Go适配；新模块只接受有效快照，不能用正常用例替代这些故障语义。

## Go 模块与回归边界

新增 [V4ChecksumDatabase](../uacgo/cweng/config_checksum.go) 对已有原生DB快照计算原厂字节流与摘要。[Go回归](../uacgo/cweng/config_checksum_test.go)逐段比较[384个原始指令场景](native-config-checksum-evidence.json)，同时核对最终摘要。组合覆盖role0/5/6、cap43/63/65、MLO、两个射频的四种启停组合及11ac支持开关。两个RF和四个服务记录、多个IP表槽均用原始字节，WLAN包含关闭/开启服务和绑定VLAN。

**这不是从 `admin.Config` 转换的完成版。** 下一步仍需按原数据库的初始化/编辑/继承/绑定语义构建完整快照，保留被散列的字段和padding，并核实所有有效注册器。随后才能替换 `checkpoint` 的 JSON marker，并验证重连、重复提交、跨批删除/创建和主备交错。当前模块没有改变实际下发字节或定时器。

12秒本地槽位预留已在后续[WLAN复查](wlan-cache-reuse-review-20261208.md)移除；Go的ACK后释放与原厂DB较早解绑仍有差异。真实驱动完成、paired RE分支、实体Mesh回传切换和长期运行仍为未完成项，见[提交回调复查](checksum-commit-review-20261208.md)。

## 本批验证

原始指令384场景全部完成；Go逐段贡献及最终摘要对照通过。全量普通与race各841个顶层测试通过（含子用例1275项）、2跳过、16包通过；144个合同的563个具名测试均逐项匹配两份全量JSON通过事件。`go vet ./...`、纯Go构建、265个生产文件双向索引及固件函数指纹验证通过。测试不接触现网，也不代表真实AP驱动或全部异常回调已验证。
