# AP 区域编辑、RF 回调与 Mesh 联动

后续已发现并修复本批区域遍历的 CAP/PAP 混用及物理子节点顺序，见[多跳 PAP 复查](mesh-pap-region-review-20261208.md)。本记录保留本批当时的证据范围。

普通 RF 编辑与区域 RAM 结果之间的覆盖范围、OFF 分支和旧快照提交另见[RF 写入范围复查](rf-edit-region-write-review-20261208.md)。

本批只研究 AP 配置、无线、Mesh 和相关长期运行状态。未访问、下发、启动或重启现网 AC/AP。USB 等外围功能不扩展；已有相关代码和历史记录保留。

## 本批修复

- 在线编辑按原厂分组/成员顺序逐个执行 AP 的 base/echo 提交，再进入该 AP 的区域编辑，随后才处理下一台。区域编辑独立于切主回放；单独改区域不重放全部 AP/RF/漫游配置。
- 区域实际 DB 与请求的继承值分离，按 AP entry identity 保留、备份和清理。先写实际区域，再执行 RF linkage，再提交 private98，最后更新 checksum 和申请定时器。RF linkage 或异步 SQL 失败不撤销前面的区域内存写；当前 private98 立即提交失败会停止该节点尾部。checksum 失败不申请最终定时器。
- CAP 按原厂 Mesh 子节点列表先序递归。已有节点重连/分组变化不重新排序，PAP 变化才移入新列表。没有能力65的节点跳过，型号不支持区域时回退0；子节点失败不阻止后续兄弟。
- V4 区域 RRST 叶子只查 table0，忽略 feature/status/current BW 和控制默认值。匹配信道时按 BW bit0 选择2或0；未匹配写 channel=-1、BW2。保留51词信道数组的零填充、region255的特殊处理。
- 区域 RF 重配设置 reinit，尝试两次操作。仅两次提交都被接受才发 RD-enable 回调，没有普通重配的 RD-disable 回调，不释放客户端/PMK。发送失败仍在回调之后写 common 的信道/BW；AP 后到的拒绝不回滚。
- Mesh 的优先级1 RD-enable 接收者可开启此前关闭的 RE radio，即使 CAP 自己的配置仍关闭。RE 先改 RAM、更新 checksum，再提交操作；接受后执行 WLAN 回调及状态 SQL 更新。最终 WLAN ADD 接收者仍检查当前 RD 状态，避免为关闭的 CAP radio 添加服务。
- 区域联动的 common 信道/BW 只写运行内存；它不覆盖持久 RF 配置，后续无关保存也不把它提升为持久配置。RE enable 的失败路径同样只留 RAM，接受路径仅持久化启用状态，不复制整个继承后的 common 块。工作快照显式复制 RAM 事实，JSON/备份不包含这些临时 RF 写。
- radio3 的160 MHz能力更新落在共享型号库及备用5 GHz频段；同型号/HW/FW视图共享结果，硬件版本隔离，旧报告不被原地修改。这个型号元数据写保持运行期有效。
- 修复两条旧快照交错：尚未提交的 master 工作读取当前区域 DB；新的 checksum 写读取当前区域/RF DB。已经挂起的 timer 和 WLAN DELETE 中间态来源保留各自快照，避免回滚新 DB 或破坏原来的删除时序。DELETE 的快照也显式保留 RAM RF 字段。
- AP inventory 指针发布统一在 Manager 锁内完成；区域编辑不反向取得 inventory 锁，避免新增锁顺序问题。

## 原始证据

固定 V4 `usr/sbin/uac` SHA-256：`ddc30fd8aa14e206eaa119e403a4ada64584bef84020c825b8c579bfa4153c68`。

`tools/audit_region_edit.py` 生成 `docs/native-region-edit-evidence.json`，共55个原始 MIPS 场景：32个区域叶子、4个 RF coordinator 分支、10个递归区域编辑分支、5个型号160 MHz setter、4个 common RAM setter。对原始 common setter 的实际执行确认只改变 RF 记录偏移10、12、13，没有 SQL 通知调用。

主要入口和反查点：

| 路径 | 原厂函数 |
| --- | --- |
| 区域编辑 | `apmngr_ap_edit_region_code@532a10`、`apmngr_set_ap_cur_using_region_code@5325e0` |
| RF 联动 | `rdmngr_rf_region_code_linkage@617978`、`rdmngr_db_rd_entry_region_code_linkage@620090` |
| RRST 与型号库 | `apmngr_get_linkage_chnl_bwMode@532bac`、`apmngr_get_linkage_support_160m@533034`、`apdb_set_supprt_160m_to_radio@60778c` |
| Mesh 回调 | `mesh_cb_for_rd_op@4bc630`、`_mesh_cb_child_rd_op@4bca58`、`_mesh_db_foreach_add_child@4b6a84`、`mesh_db_init@4bacb4` |
| RE 启用和 SQL | `rdmngr_rf_state_set@616fd8`、`rdmngr_db_rd_status_update@6206a8`、`rdmngr_db_sqlite_rd_status_update@619708` |
| WLAN 最终接收者 | `_uac_wserv_add_cb@5d8b64` |

持久化边界还核对了原厂 `apmng_set.lua` 的 native SET → AP SQL 更新、`apmng_rf.lua` 的 native SET → RF SQL 更新，以及 `userconfig.lua`/`config.sh`/`uac_cfg.sh` 的保存流程。不能只凭某个 setter 没调用 SQL，就推断整个产品没有另一路保存；本批结论限定为上述区域编辑及状态 SQL 的字段/顺序，没有执行完整 SQLite/flash 服务。

20个直接 `apmngr_callback_register@52aaec` 注册者继续反查了 event11/13：直接注册中只见 AP 名称变化的 cloud 通知和 cloud/NMS 添加完成通知，没有发现漫游/Mesh/RD消费者。未扩展实现这些云端功能；这不是排除了全部间接注册的证明。

原始执行中的 AP/model/RF DB查找、地址选择、容器、锁、分配、发送、timer、SQL等采用明确替身。RF coordinator 的回调分发/底层 sender也有替身；递归编辑场景中的 RF coordinator 是终端替身，另行隔离执行。新增 common setter 场景实际执行该 setter 的记录写，但不运行数据库后台线程。跨模块消费者的额外锚点是源码/指令核对，不计为完整链实际执行。

## 有限验证与剩余项

定向 race 检查覆盖 RRST 输入、RF→region 顺序、迟到 ACK、发送失败、逐层区域回退、关闭 CAP/开启 RE、仅状态持久化、旧 master 快照、旧 checksum 工作和 DELETE 来源。相关 base/LED/WLAN/原生 checksum/timer 分支也做了受影响检查；没有运行全量或全量 race。验证过程中发现的错误已按原始消费者和保存边界修正，再仅复核受影响用例。

静态索引和固定固件指纹校验通过，183条行为合同、299个 Go 生产文件已分类；静态工具的 `executed_tests=0` 只表示这次索引检查没有执行回归，不是设备等价证据。

还不能宣称所有 AP 功能完全对齐。优先继续检查：漫游/驱动/老化 timer 的间接交错、多跳 Mesh 的 CAP/PAP 实际拓扑表示、同时改区域和 RF/自动优化时的完整字段覆盖规则、其他入口仍用的 V6 普通归一化与 V4 差异，以及已知 legacy JSON checksum 后备路径和缺失的原始哨兵字节。真实 AP 长时运行尚无本批证据；原厂地址解析/分配失败及完整异步 SQL/掉电窗口也没有等价运行证明。
