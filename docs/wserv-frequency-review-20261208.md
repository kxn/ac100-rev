# 单射频变频与 WLAN 回调复查（2026-12-08）

后续已接入模板频段、独立copy来源及AP private08间接缓存核验；本页保留上一批范围和数字，最新进展见[继承与AP执行复查](frequency-inheritance-review-20261208.md)。

本批修复源码，未部署、重启或改动现网。新增控制入口为现有 `POST /api/radios` 的 `frequency_band`（0=2.4 GHz，1=5 GHz），只接受该物理 radio 的 APDB/private51/sub15 确实提供的频段。它不同于 AP 的 cap92 / privatebc 整机射频角色模式，也不同于易展回传模式。

## 原厂依据与本批修改

- `_uac_rdmngr_jcs_modify@62978c` / `_uac_rdmngr_jcs_multi_modify@62c010`：ON 分支改变 `freq_band` 先检查 multi-radio 支持，再调用 `_uac_rdmngr_para_adjust_by_freq@626ff4`，随后解析请求里的公共参数。OFF 是提前返回的独立分支，忽略频段和其他公共参数修改。
- 变频 wrapper 清理三个额外字段，再调用 `rdmngr_db_init_comPara`，保留旧 enable。公共参数初始化的原指令证据沿用 [型号 RF 复查](model-radio-review-20261208.md)。Go 切换前先选新频段能力，重置 common，再叠加实际请求；信道、模式、客户端上限和功率等级不从旧频段恢复。独立 EDCA 队列保留。
- `rdmngr_callback_proc(2, old, new)` 在 RD 数据库写入且记录发生变化后触发；`uac_wservice_init@5e01a0` 注册 `_uac_wserv_rd_change@5dc1d0`。监听器首先比较频段，不变不处理。
- 变频 radio 清除全部 WLAN 绑定；后续物理 radio 仅清除自动绑定，早于变频 radio 的绑定不清。自动服务之后按新频段序号扫描全部 radio，服务关闭也参与逻辑 DB 自动绑定。新频段 WLAN 容量可以不同，先清旧行再验证新行。
- child4/5/6/8 改从直接 AP-manager CAP 同步；其余角色执行自动绑定，CAP1/2/3 再从原根同步全部有效后代。复制失败的返回值由原厂忽略；不根据 RUN 或 master 状态跳过逻辑 DB 修改。物理命令仍有独立传输门禁。
- Go 保存变频后的 AP 能力视图，保留原始频段和备用 profile；原始上报、库存轮询和 Join 不会把已选频段覆盖回型号初始频段。观察不是 RF 编辑事件，型号更新不重放 Web 变频监听器。
- 配置、逻辑绑定与投影库存只在保存成功后一起发布；失败恢复原库存，DELETE/commit 尚未完成的实际 WLAN 槽位继续保留。恢复已存数据库不重放编辑回调。这是 Go 的持久化保证，不声称原厂使用相同事务。
- 原厂备份转换补保留每 AP 的 `rdmngrTable.freq_band`；缺列不编造频段，0/1 以外的现存物理频段明确拒绝转换。该批暂未接入继承模板的频段编辑，后续进展见页首链接。

## 原指令证据

`python3 tools/audit_wserv_frequency.py` 使用固定 V4 UAC SHA256 `ddc30fd8aa14e206eaa119e403a4ada64584bef84020c825b8c579bfa4153c68`。

[证据文件](wserv-frequency-evidence.json) 共 **376** 个隔离场景，实际执行三个原厂函数：

| 函数 | 场景 | 原指令覆盖 |
| --- | ---: | --- |
| `_uac_wserv_rd_change` | 216 | role0..8、变更radio1..3、频段不变/改变、分配失败、复制失败，含清理/自动绑定/复制/后代/摘要顺序 |
| `wserv_db_rd_unbind_due_to_freq_change` | 128 | 自动标记组合、全清/自动清、服务/WLAN查找失败和 SQLite 通知失败；通知3先于unbind，通知失败仍解绑 |
| `_uac_rdmngr_para_adjust_by_freq` | 32 | 频段0/1、旧enable0/1、AP/profile查找失败、NULL输入，核对独立字段哨兵和传给common初始化的enable |

8 个锚点有函数指纹，但只有上面三个函数实际执行。型号/DB/allocator/SQLite/checksum/网络及 common 初始化均为明确替身。Go 直接比较其中 **27 个正常角色/射频路径和16个正常解绑结果**；其余故障场景只说明原指令行为，不能宣称 Go 已等价模拟 SQLite 或内存分配失败。

## 验证与边界

全量 `go test -count=1 -json ./...` 与 `go test -race -count=1 -json ./...` 各1127项通过、2项跳过、16个包通过；545个合同具名测试均在两份完整JSON日志中确认通过。`go vet ./...`、`CGO_ENABLED=0 go build ./cmd/acd`、原固件指纹检查与双向索引检查通过。137份合同只绑定已列的分支，不构成完整等价证明。

Go 回归覆盖能力选择与功率单位、同频段保存、OFF 忽略 common、新容量小于旧绑定槽位、请求覆盖重置默认值、关闭服务逻辑绑定、CAP 复制、失败保存不发布、库存/生命周期观察、备份恢复和转换。

完整 JCS/bulk setter、AP DMS/驱动变频执行、原厂模板频段继承、UI频段选择、RF多字段编辑门禁、完整配置摘要和全部异常生命周期未由本批证明。原厂 SQLite 通知/回调与 Go 最终下发序列的全面等价仍需继续核对，不能据本批测试通过宣称 Mesh 全量或长期实机行为完全对齐。
