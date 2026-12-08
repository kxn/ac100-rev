# 配置提交与 AP 间接回调复查（2026-12-08）

本批修改未部署，未重启、改配置或切换现网。以 AC V4 UAC 和 XAP3007 DMS 原始指令为依据，继续从提交 sender、定时器、事件注册与间接 callback 追到缓存应用。本批不能作为完整配置摘要、驱动执行或长期实机行为已对齐的证明。

后续[WLAN缓存与槽位复查](wlan-cache-reuse-review-20261208.md)已执行同槽缓存覆盖和AC逻辑解绑回调，移除Go额外12秒hold并补ACK revision门禁。逻辑结算仍不等于物理驱动完成，完整原厂DB释放/发送时序还未对齐。

## 已修正

原厂 `apmngr_pkt_checksum_pkt_send_by_id@55b500` 只选择 master 地址：先查询 AP capability4，无接收者再查 capability51；两者皆无时成功返回而不发送。实际 sender 发送 message7/private41、16字节摘要、ACK模式1。此前 Go 对所有 AP 都发送 private41，并等待缓存提交；现在仅对支持能力的 AP 发送。注意这里是 **AP 上报的 capability4/51**，不同于下节 **AC 宣告的 capability51**。

对无该能力的 AP，所有配置生产器命令确认后即可执行本地 WLAN 槽位结算。失败生产器或旧 master context 不得完成；结算落盘失败继续保留预留，同批重试成功恢复 acknowledged。结算后的状态发布增加 batch revision 校验，避免旧结算覆盖后续批次。

Go UDP 测试模型区分 immediate 和 deferred 两种行为。旧 deferred 模型现在明确提供合成的 controller-facing cap4/master 视图，不把该视图当作完整 wire Join 协商证据；Engine 的主备协商另有测试。慢 AP 不阻塞正常 AP 的测试改查正常 AP 实际收到命令且批次完成，不再用一个不支持的提交 marker 计数代替成功。

## AP 的真实入口、事件和定时器

`CWVendorInfo_ac_cfg_md5@3cf264` 的 type 是 **0x41**，apply 指针是 `0x83290`。之前频段复查的待办中将此入口误记为 private9c，已更正；private9c 是另一条扫描报告路径。

原始 ARM 指令证明：

1. private41 忽略空输入、无 AC capability51 和与 ACTIVE 模型摘要相同的输入。它比较的不是 pending cache 摘要。
2. 摘要变化时写入缓存，安排 `notifyMapdToEffectCacheCfg` 回调。原公式 `((ticks/3)*1000)/ticks` 在 tick rate 60/100/1000 时分别为 333/330/333 毫秒。
3. 回调发布 event0x2c，payload 首个 uint16 为6，长度140。发布失败按 ticks/10 延时后重试。
4. `mapdCapwapRegister@15177c` 真实注册该事件的 `mapdCapwapMsgCallBk@153404`。派发时读取**当前** AC capability51：支持时直接调用原始 `effectCacheCfg`，不再启动10秒 timer；不支持时取消并重装10000毫秒的旧分支定时器。
5. 重复 pending marker 可能再次请求短 timer；隔离 scheduler 没有证明原 stAddTimer 是否去重。回调应用当时最新缓存，不保存首次 marker 的快照；已 ACTIVE 后相同 marker 不再安排。
6. 排队期间 AC capability51 改变，会改变后续 Mapd 分支。因此不能只由收到 private41 时的状态推断最终执行路径。

Go 的真实 Join response 已宣告 AC capability51，测试从生成的0x32响应读取该位，与三个正常时钟场景核对，证明所宣告能力选择的是短回调后直接应用路径。

## 执行证据及范围

- [AC sender 证据](checksum-dispatch-evidence.json)：[脚本](../tools/audit_checksum_dispatch.py)执行三个原始 MIPS 函数，共128场景，覆盖 cap4/cap51、master、查址/发送失败及发送 timer 的 stop/reset 顺序。Go直接比较其中8个正常组合。地址选择服务、packet容器/组装、网络和计时服务为替身，故不能据其推断所有网络故障交错相同。
- [AP 回调证据](ap-checksum-commit-evidence.json)：[脚本](../tools/audit_ap_checksum_commit.py)执行14个原始 ARM 函数，共33场景，包括真实事件注册、publisher、Mapd case6及RF cache commit callee。计时/投递、队列、协议读取、模型存储和最终 reload/notify 是替身；未运行真实线程、模型服务、ioctl或无线硬件。
- 固件函数指纹、新 Go 测试和实现符号加入行为合同及双向索引。全量普通与race各 **840个顶层测试通过（含子用例1274项）、2跳过、16包通过**；143个行为合同的562个具名测试均逐项匹配两份全量JSON通过事件。`go vet ./...`、`CGO_ENABLED=0 go build ./cmd/acd`、固件指纹校验和双向索引检查通过。两个原始指令脚本重跑结果逐字节匹配入库证据。首次race发现Mesh测试绕过锁直接调用内部save helper，现改用真实HTTP配置入口；定向race及全量普通/race随后通过，未将该测试修正计作生产行为差异。

## 尚未完成的对齐

**不能将 Go 的12秒槽位等待解释为原厂 AP 的执行定时器。** 后续已核验同槽缓存覆盖和逻辑解绑，移除此本地等待；没有改成另一个猜测延时，详见WLAN复查。Go在本批ACK后释放、原厂DB解绑更早的差别，以及物理驱动完成仍未解决。

原厂 MD5 由注册的 checksum callbacks 组合 RF、rate、WLAN、IP pool 与能力相关字段；Go 当前提交 marker 仍来自 Config/Connection/batchRevision 的 JSON 摘要，**并未逐字节等价**。字段集合、顺序、disabled/role/capability门禁与批次合并仍需核对并修正，不能将16字节长度相同视为算法等价。

paired RE 专用分支、全部模型通知和驱动 ioctl、物理 WLAN 删除/重建完成条件、真实 Mesh 回传切换与长时间实机运行仍需继续核对。本报告只证明上述明确路径和修复，完整目标保持未完成。
