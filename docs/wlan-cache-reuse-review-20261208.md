# WLAN 逻辑槽位、AP 缓存覆盖与提交 ACK（2026-12-08）

后续已将逻辑槽位释放提前至解绑，并保留独立AP缓存清理记录，见[WLAN运行解绑复查](wlan-unbind-runtime-review-20261208.md)。以下保留本批当时的结论。

本批移除 Go 在配置提交 ACK 后额外等待12秒才释放 WLAN 预留的行为，并修复旧提交 ACK 回写新批次的问题。只修改、测试源码，未部署、未重启或写入现网。**原生总摘要仍未接入；这不是整个 WLAN 删除/创建工作流已经等价的结论。**

## 原厂路径区分

原厂 AC 的 JCS 删除先 disable/发送、更新摘要，再删除服务记录。`wserv_db_entry_del@5ec8ec` 的绑定 hash 遍历进入 `_wserv_del_rd_hash_cb@5eae14`，后者在返回前将该槽位 used 清0、服务和 VLAN 置ffff，再请求 SQLite unbind；没有等待 AP 的物理删除定时器。完整 JCS、hash worker、发送 ACK 与驱动并未在本批一同执行，不能把这段静态链当成整条链的运行证据。

AP 端：

- `CWManageDelWlanByIdx@9eb90` 按射频及本地 WLAN 编号计算全局服务号，写 method2 缓存；`CWManageAddWlan@9d958` 写 method0 和新模型。AC51 开时两者都不自行启动旧10秒应用分支。这两个生产者本批只反编译核对，未执行。
- 实际执行 `CWSetCacheWlanServCfgByServId@696f4`：同一全局服务号复用同一缓存项，后续调用替换 method/key/payload；不是顺序保存所有历史删除。
- 实际执行 `effectCacheCfg@69aec`：最终 method0 先删冲突项和原模型，通知delete2，再写新模型并通知create0；最终 method2 删除并通知2；之后清缓存，notifyConfigChanged、写ACTIVE MD5、flush。模型和最终通知为替身，不能据此断言无线驱动已完成。

因此，同槽“删→建”在一次晚到的缓存应用中可以直接得到新模型；若回调在两条命令之间先发生，后续新建也能得到相同最终状态。给 AC 逻辑预留另外加12秒，不是这条原厂 AP 定时路径的一部分。

## 生产修改

1. 支持 checksum 的 AP 在本批 private41 ACK 后做逻辑槽位结算；legacy AP 在生产者命令 ACK 后结算。移除 `Ready=now+12s` 和计时门禁，不以330ms替换这个数值。
2. 同时去掉仅由该虚构等待到期触发的 c0 去重失效及遥测 stop/start。统计订阅和原有工作信道回调继续按各自生产者运行。
3. `commitSettlement` 记录 master generation、batch revision 和连接。提交 ACK、持久化重试及释放都验证这些字段；换主、备用、重连或新批次不能被旧结果完成。
4. 之前 `commitAP` 最后回写只检查 master generation：同连接里另一个操作调用 dirtyAP 后，旧 marker ACK 仍可能恢复结算记录。现在还检查当前 revision；loopback 测试实际挂住 ACK 后触发 dirtyAP，再释放 ACK，确认不发布完成或释放槽位。
5. 已收到 marker ACK、仅本地结算落盘失败时，保留 ACK 身份；超过普通30秒失败退避也只重试持久化。修复此前可能重发已确认 marker 的行为。失败的原始命令/marker 仍由原有传输策略重试。

`configuration.settled` 事件明确描述 controller batch acknowledged；它不是 AP 缓存、ioctl 或空口完成证明。当前也没有新增“驱动已生效”的产品承诺。

## 可复现证据

[脚本](../tools/audit_wlan_cache_reuse.py)和[原始结果](wlan-cache-reuse-evidence.json)：

- 96个 AP 原始 ARM 场景：全局槽位1/8/16，删→建、建→删、建→删→建、删→建→删及重复操作，冲突/无冲突、各种分段投递。
- 24个 AC 原始 MIPS 场景：槽位1/4/16、used开关、VLAN hash/SQLite通知失败，观察真实回调返回前的槽位字节和调用序列。原回调在通知失败时仍清内存；Go durable rollback 不能因此算作相同故障语义。
- 分配、libc、模型服务、冲突查询、hash/SQLite及最终通知均为明确替身，未执行物理驱动、线程或真正的 timer 服务。

[Go测试](../uacgo/admin/commit_interleave_test.go)从上述证据选择两个“删→建”投递顺序，用 loopback AP 模型真正接收 Go 命令；模型 ACK 后仍保留旧物理 VAP，控制器释放并复用逻辑槽位，显式投递缓存后新 SSID 成为最终状态。模拟缓存按原始结果补了可暂停投递，默认模型继续立即应用；这不是原厂完整协议解析或驱动执行器。另覆盖旧 revision ACK、epoch/连接/主备和落盘失败超过退避期的重试。

## 仍未对齐或未证明

**Go 仍在本批 ACK 后释放预留；原厂 AC 的逻辑 DB 解绑更早。** 完整 JCS 删除与发送 worker、两者之间的批次合并、无接收者、离线状态和异常持久化需要继续对齐；本批没有把“移除固定等待”声称为完整槽位调度等价。

AP 侧同槽缓存覆盖已执行，但 Add/Del 的完整解析、冲突查找内部、数据模块通知传播、驱动完成及所有型号/多跳仍未覆盖。RRM 与客户端观测仍须按实际报告验证，逻辑批次确认不代表物理射频已重载。

完整原生 RF/WLAN/IP 摘要投影和运行时接入仍是后续重点，见[摘要复查](native-checksum-stream-review-20261208.md)。本批不改变 JSON marker 算法。

## 验证

全量普通/race各864个顶层测试通过，含子用例1308项、2跳过、16包通过；148个合同的586个具名测试与两份全量JSON通过事件逐项匹配。`go vet`、纯Go构建、267个生产文件的双向索引及固件指纹检查通过；原始120个场景重跑与入库结果一致。日志位于忽略目录 `.local/ac100/mesh-review-20261208/slot-ack-*`。本批无产品界面改动，未重复浏览器回归。
