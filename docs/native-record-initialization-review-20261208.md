# 原生记录新建、重连与 SQL 重载的来源边界

本批只做离线代码修改、原始指令隔离执行与 loopback 验证，未启动、部署或修改现网 AC/AP。

## 一次补齐的生命周期链路

- 原厂 `rdmngr_db_ap_connect@61e030` 在记录 ID 为 free sentinel 时，清零84字节 RF 记录，再调用 `init_comPara` 和 `init_state`；已有 RF 记录只更新运行状态，不重复清零 common 区。Go 首次创建 AP 时此前可能只建立用于下发的默认视图，没有建立有来源的 native RF 行。现在为能力完整、尚无显式 RF 行的新 AP 持久建立原生记录，再执行 Join AX 特性初始化和后续 checksum 更新。模板继承叠加在该基线上；已有 RF 行和重连不借用“新建”零基线。只有公共 auto0、没有原始信道来源的模板仍保持来源未知。
- 原厂 RF SQL 行回调清零本地记录；11、15、29三个 padding 字节与被忽略的20..21 error ratio 在加载后为零，`rf_chnl_reselect` 也不恢复。Go 启动及配置恢复此前会原样保留这些 live-only 字节及 reselection 动作。现在统一经过 RF 恢复边界，覆盖 AP RF 行、defaults、AP profile、group 和 template。AX raw2 经 SQL “on” 重载为1的现有规则也同步到保留来源，避免后续撤销 override 时复活旧字节。没有信道或功率级历史的旧配置不会因此被宣布为完整原生来源。
- 原厂 JCS WLAN add 清零517字节记录；modify 不能沿用该新建语义。Go 以前只标记明确解析的字段，导致新建 open 服务的一些已确定零字节仍“未知”。现在为新建服务建立真实零基线。PSK解析随后复制的443..445三个栈字节仍标未知；未获得源记录的旧服务修改也不会凭空填零。

RF 初始化与 model reset 分开：后者仍保留旧 RSSI 和 padding，不因本批而清零。RF 重载与普通配置编辑也分开：普通保存不会触发 SQL 重载或清掉在线状态。

## 证据与验证

[新脚本](../tools/audit_native_rf_connect.py)执行原厂 connect → common init → state init 三个函数的48个组合（新建／已有记录、AC/AX/BE、型号宽度、HDAP）。对已有记录验证 checksum common 区保持原始非零输入；对新建记录验证真实清零和初始化结果。[Go 用例](../uacgo/admin/native_record_initialization_test.go)逐字节比较其中新建记录的50字节 checksum 区与 enable。

另48个案例把含非零 padding/error ratio、不同原生信道和 raw2/FF AX 状态的记录，送入原厂 RF common SQL writer；实际输出字段再进入原厂 SQL row callback。Go 恢复结果与原记录逐字节比较。输出和函数指纹保存在[证据文件](native-rf-connect-evidence.json)。型号/AP查询、profile、索引映射、锁、libc及 SQL query/execute 为明确替身；默认功率为0，未执行浮点功率转换，没有运行完整 Join、SQLite worker、真实驱动或硬件。

相关 race 验证覆盖新建、重连保留、重启/管理恢复、全部来源容器、WLAN add/modify/PSK边界及原有注册、型号、AX、导入、HDAP用例，最终通过。首轮新增生命周期测试错误地在不支持DCS的AP夹具上直接访问DCS指针；修正夹具能力后重验相关集合。没有执行全量测试，也未重复未改动的全部固件证据。

## 仍未完成

这减少了因可证明初始化字节缺失而落回 `legacy-json` 的情况，没有移除所有 fallback。旧 Go 配置已丢失的 auto0/-1、绝对 dBm 与原生功率级的对应关系、在线 PSK 编辑栈字节等仍需对应的真实来源。完整 listener／manager 线程交错、paired RE、驱动执行与实机长时间 Mesh/漫游行为仍未全部证明，不能称为整个 AC 完全对齐。
