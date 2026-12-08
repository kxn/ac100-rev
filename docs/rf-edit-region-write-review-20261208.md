# 普通 RF 编辑覆盖区域运行值

只修改离线代码，没有访问、下发或重启现网 AC/AP。本批从 RF JCS、Lua RF 编辑和 SQL 更新继续追踪运行内存与持久配置之间的写入范围。

## 差异与修复

原厂普通 RF 编辑通过 `rdmngr_db_rd_entry_set` 覆盖84字节 RF 记录；正常页面/导入校验器构造完整输入。RF OFF 分支提前跳过这些 common 参数，只改变启用状态、更新 checksum、发送关闭操作并通知 RD0。

之前 Go 用信道/功率/模式/带宽等字段的指纹判断区域联动结果是否仍有效。如果区域联动在 RAM 中保留 BW2，而持久配置仍为 BW3，后续完整 RF 编辑携带 BW3、但只改变 Beacon 等不在指纹中的字段，旧的 BW2 仍会覆盖本次输入。这与原厂整块覆盖的写入范围不同。

本批：

- RF HTTP 编辑明确标记本次是 common 写入还是仅 enable 写入。写入意图在验证后的配置事务中消费，不保存为可重复执行的配置；未通过验证的请求不改变区域 RAM 事实。
- 普通 common 写入结束对应的旧区域 common 覆盖，即使这些输入与持久配置相同；OFF 保留当前有效 common 值，并随 enable 修改更新它的基准。不再复活早已被独立 RF 输入取代的区域事实。
- OFF 不再执行额外的 RRST 普通归一化/同伴联动，避免关闭一个 radio 时改动另一个仍开启 radio 的信道。原厂 OFF 的 RD 回调仍由已有发送路径处理。
- 保留空的运行期 RF 写入记录，使已经拿到旧区域快照的 RF worker 在提交时读取当前 DB。重复 BW3 等持久输入也可能把 RAM BW2 改为 BW3，这时唤醒 RF worker；这种仅 RAM 变化不扩展成全部主 AC 回调重放。
- OFF 不把区域的临时信道/BW写入持久配置。运行期写入记录和意图不进入 JSON/备份。

## 原厂证据与有限验证

固定 V4 `usr/sbin/uac` SHA-256：`ddc30fd8aa14e206eaa119e403a4ada64584bef84020c825b8c579bfa4153c68`。

`tools/audit_rf_edit_database.py` / `docs/native-rf-edit-database-evidence.json` 执行8个场景。实际执行 `_uac_rdmngr_jcs_modify@62978c` 的字段选择/哨兵构造和 `rdmngr_db_rd_entry_set@61fad4` 的整记录写，不用终端替身代替该 setter。完整形状输入在 RAM BW2 上写入 BW3、Beacon201；同样输入带 OFF 时保留 BW2、Beacon100，只改 enable，并跳过 linked modification。

JSON节点、AP/model/RF查询、索引、锁、信道检查、enable-only setter、checksum、sender、同伴修改和回调分发是明确替身。8个场景中的6个稀疏原始 JSON 输入用于记录原厂 unset/FF 字节，不能把它们解释成 Go HTTP 的相同输入语义。Go HTTP 有自己的参数展开；尚未表示的原始哨兵字节仍是剩余工作。

同时核对原厂 `apmng_rf.lua` 的完整参数要求、native SET 和随后按字段更新 RF SQL 的步骤，以及 `rdmngr_sqlApi.lua` 的更新范围。这是文件核对，没有运行 Lua/SQLite 全部调用链。

定向 race 检查验证普通编辑覆盖、OFF 的 RAM/持久化区别、OFF 不调频同伴、过期事实不复活、重复输入唤醒、旧快照提交及实际 private08 带宽。相关同频/关闭不重放 WLAN 回调、原始 auto0 编辑分支也通过。没有运行全量或全量 race。

剩余重点仍包括 RRM/自动优化与区域/普通编辑交错的完整覆盖范围、V4 RRST 信道校验与当前 V6 普通归一化路径的关系，以及直接驱动/定时器间接生产者。原始 JCS 的 channel check 在本 oracle 中被替代，不能据这些结果宣称 RRST 校验、完整84字节或所有 RF 入口已等价。也没有本批真实 AP 长期运行证据。
