# 当前速率数据库与完整射频下发复查（2026-12-08）

本记录为此前批次的历史边界；独立速率补发、30秒重试及RF后重复发送已由[速率编辑回调复查](rate-edit-callback-review-20261208.md)修正。

本批修改未部署，未重启或写入现网。继续从原厂配置摘要的数据来源核对，完成速率表的原始记录投影，并修复由此发现的完整射频请求差异。**总配置提交仍使用 JSON marker；RF/WLAN/IP表到原生DB记录的完整转换和运行时接入仍未完成。**

## 修正的下发差异

原厂 `rdmngr_packet_create@614988` 在完整ON构包中依次调用当前 rate DB 的 legacy/N/AC/AX getter。原有 Go `advancedRadioElements` 固定加入 `defaultRatePolicy()`，随后 `applyRates` 才补发自定义策略；最终值可能相同，前面的RF请求内容仍与原厂不同。对立即应用命令的旧AP，这还可能造成短暂的默认速率配置；本轮没有实机测量该影响。

现在 `reconcileRadio` 接受同批Config快照，完整RF请求直接使用该快照选出的有效速率策略。`applyRates` 和旧 `adminWservice.Radios` 适配入口也用同一选择函数。全局策略启用并命中AP范围时用指定值，停用、缺省或超出Go的AP/group范围时用默认值。AP/group速率作用域本身是Go扩展，不声称原厂有相同范围过滤。

原有RF更新后清除独立速率producer缓存的行为暂未改变，因此后面仍可能再次发送相同的自定义速率。本批消除了先发默认值的差异，**没有以此宣称整个速率编辑、RF主回调与独立producer的命令次数/调度已完全等价**。旧adapter API也不是实际Join中下发RF的证据；目前正常下发仍由RUN producer负责。

## 速率摘要的原始记录

`transfer_rate_db_to_rate_md5@55cb78` 将rate DB投影为72字节、18个大端32位word。legacy基本/支持速率分别为按原 `rate_position_get@55cb40` 表的位置组成的bitmap，表值为 `[2,4,11,12,18,22,24,36,48,72,96,108]`（500kbps单位）；这不同于报文里各制式数组的顺序。legacy组播速率保留原始数值，自动为有符号-1；N/AC/AX各保留三个有符号word。新增 `nativeRateChecksum` 与此逐字节对照。

该投影还不能直接替换整个AP摘要：原RF摘要对每个启用radio只加入rate前48字节，并在5G/AC支持时追加12字节，AX尾部并不因此自动纳入；其余RF、WLAN、IP表与region字段仍须按原回调组合。

## 原始指令和回归

[隔离脚本](../tools/audit_rate_projection.py)执行完整 `rdmngr_packet_create`、实际getter/RRC读取、原始byte copy、rate position查表及MD5投影；共41个函数代码范围，共52场景。输入覆盖13组不同策略，包括乱序legacy集合、自动值、显式组播和N/AC/AX索引；频段/能力组合为2G、无AC的5G、有AC的5G、AC+AX的5G。原始getter与copy在构包调用链中执行，未用Python getter代替原表读取。

AP/型号/能力、锁、容器/组装、admin-state callee、功率和终端dump是明确替身。捕获的是原构包器向 `cw_service_msg_add` 交付的速率结构，不是完整二进制CAPWAP包。型号扩展bitmap为0，尚未覆盖原厂对特定型号的组播速率覆盖分支，也不能由这些用例推断全部RF字段或驱动行为。

[证据](native-rate-projection-evidence.json)由[Go测试](../uacgo/admin/rate_projection_test.go)逐例核对72字节投影及a/2b/a0的原始字段。另用真实Manager和本地UDP AP模型检查首个完整RF请求包含正确策略，覆盖启用、停用、未命中AP范围；旧adapter的当前速率读取另有检查。主备、旧generation/配置快照失效和待ACK更新的既有测试仍参与全量回归。

下一步仍需构建其他数据库记录、保留无法从当前简化模型恢复的字段，核实配置编辑和绑定后的状态，再替换总提交。12秒本地槽位等待、实际驱动完成、paired RE和长期实机运行仍未完成，见[摘要流复查](native-checksum-stream-review-20261208.md)和[提交回调复查](checksum-commit-review-20261208.md)。

本批全量普通与race各844个顶层测试通过（含子用例1281项）、2跳过、16包通过；145个合同的566个具名测试均逐项匹配两份全量JSON通过事件。`go vet`、纯Go构建、265个生产文件双向索引及固件函数指纹校验通过。
