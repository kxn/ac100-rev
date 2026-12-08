# RF恢复字段与原生记录复查（2026-12-08）

本批沿配置摘要的数据来源，执行原厂 RF SQLite 恢复 callback 并与 Go 的备份转换比较，修复下面的恢复差异。未部署、重启或写入现网。**这不是完整RF数据库投影接入，总配置提交仍是JSON marker。**

后续[AX回调复查](radio-ax-state-review-20261208.md)已补原始状态和两阶段持久化，并纠正旧恢复脚本漏载 `null` 常量的证据问题；以下比较范围同步更新。

## 已修正

- 原厂信道是signed16，自动值存为 `-1`，其原始字节为 `ffff`。Go原来原样读入，可能因负数或65535超出配置范围而拒绝本可恢复的自动信道。转换现在将这两个表示都映射为Go的自动值0，后续DSSS字段为0。
- 原厂 `rdmngr_db_sqlite_cb@61ae80` 识别 `rf_chnl_reselect` 列但不恢复该值，记录中的瞬时重选位保持0。Go原来将备份中的on保存成长期RF参数，后续完整下发可能重放；现在恢复时忽略该位。`chErrFrameRatio`也是被识别但未恢复的列，本批没有添加一个会改变原厂行为的“保留值”。
- RF开关列按原厂严格比较 `"on"`，不把 `"1"`、`"true"` 等字串当作打开。其他模块的转换规则没有据此推广。
- 任一RF列的SQL `NULL`使原callback返回失败，连“值被忽略”的已知列也一样。Go现在拒绝该行并中止转换，不再将NULL当成空字符串/0。

RF行转换拆到 [convertVendorRadio](../uacgo/admin/vendor_import_radio.go)，普通AP和模板均走同一入口。完整转换会将部分高级参数冻结在模板中、保留单AP标量覆盖；备份回归按实际继承读取，未以未合并的单AP行冒充完整配置。

## 原始执行和直接比较范围

[脚本](../tools/audit_radio_projection.py)实际执行原始 `rdmngr_db_sqlite_cb`，共 **111个场景**：32个完整行（16组参数×RSSI kick profile0/1），79个信道、被忽略列、AX sentinel及文本开关边界。SQLite列枚举、AP查询、profile容量、索引、libc和内存由明确替身提供，没有运行SQLite引擎、controller线程或AP。

[证据](native-radio-projection-evidence.json)保留原callback生成的84字节记录；该脚本中的其余4个初始化/更新函数只有指纹核验，实际追加执行范围见AX复查。旧脚本漏载null字面量，七行输出现已重跑更正。Go逐字段直接比较 **86个正常场景和9个SQL NULL失败场景**，包含七个AX文本null；native kick profile0的16个场景不计入Go等价范围。

[测试](../uacgo/admin/vendor_import_radio_test.go)还用完整的合成加密备份，验证-1/65535自动信道能够转换、继承后的DSSS字段不带重选位，以及SQL NULL在配置发布前报错。没有连接现网来验证这些行为。

## 尚未完成

1. **AX文本 `"null"` 不是SQL NULL或off。** 后续已补独立原始状态、Join/master阶段和重启恢复；旧Go布尔配置已丢失的来源无法自动恢复。原生摘要和完整数据库异步时序仍未完成，详见AX复查，不能直接用false拼出MD5。
2. 原生数据库的信道0和-1最终都可编码为DSSS自动值0，但它们的原始记录不同。后续 [RF 来源投影](rf-record-projection-review-20261208.md)已保留两种来源并修正 HDAP 继承分支；86例正常恢复现在整段50字节对照。旧 Go 配置缺失的来源不能猜测恢复，完整总摘要仍未接入。
3. 本批只修备份恢复不重放瞬时重选位。主动JCS修改在 `_uac_rdmngr_jcs_multi_modify@62c010` 提交后调用 `rdmngr_db_rd_entry_channel_reselect_reset@61fc7c`；Go主动RF设置仍需核对该动作的提交、消费和重连关系，不能以恢复用例声称所有重选行为已修复。
4. RF编辑/继承后的完整记录、所有异常/能力/主备交错，以及WLAN/IP表投影、paired RE和实际驱动完成仍待核对。12秒本地槽位等待已在后续 [WLAN 槽位复查](wlan-cache-reuse-review-20261208.md)移除；ACK后释放与原厂较早解绑仍有差异。详见[摘要流复查](native-checksum-stream-review-20261208.md)。

本批全量普通与race各847个顶层测试通过（含子用例1286项）、2跳过、16包通过；146个合同的569个具名测试均逐项匹配两份全量JSON通过事件。`go vet`、纯Go构建、266个生产文件双向索引及固件指纹检查通过。
