# V4 AP 射频校验、继承与 RRM 写入

本批只处理 AP 射频业务，未连接、下发、部署或重启现网 AC/AP。活动参考仍是固定 V4 `usr/sbin/uac`，SHA-256 `ddc30fd8aa14e206eaa119e403a4ada64584bef84020c825b8c579bfa4153c68`。

## 已修正的差异

1. **普通编辑误用另一版本的归一化。** V4 `_uac_rdmngr_check_rd_chnl@6294a4` 的 RRST 分支调用 `apmngr_get_linkage_chnl_bwMode@532bac`，只比较返回信道，不使用返回带宽，也不改输入 common 块。查询失败接受输入，查询成功但信道不等则拒绝。Go 的 V4 普通编辑现在按此校验，使用当前 AP 区域事实；不再把合法 BW3 改成 leaf 的 BW2 或 control default BW0。OFF 仍走此前的 enable-only 分支。

2. **继承时额外修改了配置。** 原厂 V4 `rdmngr_db_rd_inherit@61c77c` 复制配置字段，HDAP 有单独的窄字段关联；这里不调用 RRST region leaf。Go 的 V4 继承去掉 V6 table0/control-default 归一化，保留被继承的信道/带宽。显式 RF DB 行仍在其后覆盖；原 V6 路径保留。

3. **RRM 的信道回退与普通编辑混用。** V4 `uac_rdmngr_chnl_pwr_modify_by_rdid@62f37c` 先对候选信道校验；失败后恢复旧 RF 信道，继续带宽/功率修改，不是把候选改成默认信道，也不是整个 RF 报错。Go 的 V4 RRM 先按当前区域校验并回退，再执行 HDAP 转换和模式/带宽处理；功率仍继续提交。V6 normalizer 不再介入这个分支。

4. **RRM 以数值变化代替带宽应用标志。** 原厂明确收到 `bw_apply` 时，即使带宽等于旧值，也执行模式兼容处理。例如模式9、旧/新 BW3、型号不支持11ac，仍会写 mode7/BW1。Go 的 V4 路径改用应用标志，保留 V6 原有变化门禁。V4 协调器 `rrm_set_to_all_ap@4ac130` 将 `chnl_apply` 与 `bw_apply` 设为同一标志；TPC-only 不因此套上 V6 的带宽更新，且保留 native auto0 与 auto-1 的区别。

## 原厂执行证据

- `tools/audit_rf_channel_validation.py` → `docs/native-rf-channel-validation-evidence.json`：56个局部场景，实际执行校验器及 RRST region leaf，输入32字节前后不变。48个 RRST 场景覆盖 region7/8/255、channel-1/0/36/149、BW0/2/3/5；3个无可查行场景记录查询失败仍接受；另5个非 RRST/null-mutex 场景只作诊断。Go 的新校验器逐行对比前51个 RRST 场景，**没有据此实现或证明完整 non-RRST mutex/UI 分支**。
- `tools/audit_rrm_channel_merge.py` → `docs/native-rrm-channel-merge-evidence.json`：109个场景实际执行 RF modifier、上述校验器/leaf、84字节 DB setter 和 data-sync 函数。data-sync 在这份 V4 中本身就是返回0的8字节空操作。覆盖候选接受/回退、独立 channel/BW 应用标志、模式/带宽、型号11ac能力、重复带宽以及 reinit/checksum/send1/send2 失败。Go 逐行对比已表示的信道、模式、带宽，另以 RRM planner 检查回退后宽度和功率继续提交。
- 继承引用已有 `tools/audit_hdap_radio.py` / `docs/hdap-radio-evidence.json` 的 `ordinary` 原始执行结果：复制配置、保留运行尾部。新增测试比较 V4 继承保留48/BW3、V6 仍取36/BW0。本批没有重跑完整 HDAP 原厂生成器。

上述执行的 AP/model/RF 查询、区域选择、型号能力、索引/锁/libc、SQL 通知、reinit/checksum、发送、回调分发和 linked peer 修改有明确替身。原始校验器与 setter 的实际执行范围在各生成器首部说明；完整服务、驱动、AP 和网络没有执行。RRST oracle 也不能替代尚未恢复的型号 mutex 原始字符串。

失败顺序还有一个需要保留的区别：原厂 RF 写入后 reinit 或 checksum 失败，会在同伴修改前返回；网络 send1/send2 失败则仍会到 linked 修改。不能笼统地把所有发送失败都变成“不修改同伴”。本批原始执行记录了这些分支，**尚未重构 Go 的全部 own/peer DB 提交及递归顺序**。

## 定向验证及剩余范围

只运行与修改相关的 admin 定向 race 检查：原厂 oracle 对比、HTTP 拒绝/保留带宽、V4/V6 继承、RRM planner、V4 TPC-only、收集失败保留、RF 成组提交与结束边界、HDAP 信道/重连继承，以及之前的普通编辑/OFF RAM 写入范围。未跑全量或全量 race。索引检查只验证文件/符号/测试发现与固件哈希，不作为执行全部测试或完全等价的证据。

本批减少了 V4/V6 入口混用，但尚不能宣称 AP 业务完全对齐。后续重点是 own RF 写入、checksum、同伴递归修改之间的逐步 DB 快照和失败顺序，完整 non-RRST mutex/channel 校验，以及区域修改、RRM 与定时器/重连回调交错的间接生产者。没有新的真实 AP 长期运行证据。
