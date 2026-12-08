# 普通 RF 提交、异常响应和型号重连

本批仅离线修改、执行原厂固定函数和 loopback 验证，未部署、重启或操作现网。

## 已修正的完整子链路

`_uac_rdmngr_jcs_modify@62978c` 在更新 RF DB 和 `checksum_update(...,0)` 后，提交 OFF、调用 RD callback0，再提交完整 ON、调用 callback1。原函数没有等待 AP ACK 的分支。此前 Go 虽然已把 WLAN callback 提前到提交阶段，仍会等待本 RF ACK 才推进下一个 RF；ON 拒绝后额外发一次简化 ON，并在30秒后重试整批。

现在普通 RF 与已实现的 RRM producer 一样，先完成当前请求的命令和回调提交，允许后续 RF/控制策略继续入队；只由传输层处理真实 ACK/重传。OFF 与 ON 的实际结果汇总为同一次原生事件的诊断，拒绝、发送失败和提交失败不制造恢复 ON 或轮询业务重试。提交失败仍严格控制后续 callback/命令：OFF 未提交则不执行 OFF/ON callback，ON 未提交则只保留已经接受的 OFF callback。期望 checksum DB 在 RF 提交前更新，WLAN callback 才负责请求自己的 checksum timer。

每次提交保存独立身份、连接和 master generation。排队中的工作与已完成的配置回执分开缓存：旧模式的待确认提交不能使新模式跳过 RF 下发；匹配的已完成配置仍可复用。晚到 ACK 不能确认替代事件，也不再清除较新的 rate/service 状态。已接受提交不随观察方取消而被撤销。连接结束和 AP 删除清理其所有者；新连接已有的匹配摘要初始化状态不会被旧连接清理或旧 ACK 覆盖。

对于不支持 checksum 的 AP，本地批次明确观察普通 RF 或 RRM 的实际待确认事件；生产函数返回不等于 ACK。拒绝和提交失败不会伪装成全部确认，更不能据此释放持久 WLAN 清理记录。

型号变更的 event12 RF reset 会在缺失 RD 上停止，但后续 connect listener 仍会为新暴露的 RF 分配并初始化记录。Go 此前只在首次创建 AP 时初始化，漏掉了这种重连。现在按旧型号能力与已存在配置行确定真正新增 RF，再执行已有原生初始化；不将旧 Go 缺失来源的记录冒充新建记录。父 CAP 的 enable 继承仍按完整目标射频列表计算同频序号，新增第二个5G不能错误继承第一个5G。新型号不包含的旧 RF 行保留在 DB，但不作为 RF sender，也不因其旧失败状态阻塞当前型号的 commit。

## 原始证据与验证边界

[新脚本](../tools/audit_radio_submission.py)执行完整原厂 JCS 普通 RF 协调器，覆盖正常、reinit失败、checksum写入失败、OFF提交失败、ON提交失败5个场景。[证据](radio-submission-evidence.json)保存真实顺序和函数指纹。输入走原函数默认开启分支，数字RF字段明确给定且一次性重选为0；未执行所有JSON类型或参数校验组合。JSON/型号/DB查找、DB setter、checksum、最终sender、RD回调与联动修改为明确终端替身；未审阅callee会trap。因此这份证据证明协调器提交顺序和选定异常分支，不证明发送器内部过滤、完整联动递归、真实驱动或网络已等价。

AP 负响应后继续 FIFO 的原始证据沿用[通用响应执行](native-ack-queue-evidence.json)，RD→WLAN producer/yield/timer沿用[独立回调执行](wlan-radio-checksum-callback-evidence.json)。本批未重跑未修改的整套固件向量。型号 reset/connect 的缺失记录顺序另核对原函数与[已有初始化证据](native-rf-connect-evidence.json)，没有声称执行了完整原厂 Join。

[针对性回归](../uacgo/admin/radio_submission_test.go)阻塞首个真实loopback ACK，检查同AP其他RF及callback均已接受；覆盖OFF/ON负ACK、队列满、观察取消、同字节新旧事件、模式切换、晚到完成不清新状态、连接清理、legacy/RRM提交确认，以及新增RF和父CAP序号。原有native wire、rate、EDCA、型号、主备/模式交错、WLAN/RRM与PMK回归一起验证通过。首轮暴露了新异步缓存会让模式切换漏RF的问题，已修复后重验相关集合；末尾新增的legacy/连接清理边界只重验受影响用例。没有执行全量测试。

## 尚未完成

普通 RF sender 的全部 recipient/role/paired-RE 分支、DB setter与联动递归的完整失败语义、缺失来源时的 legacy-json、所有原始线程交错、驱动和真实长时间 Mesh/漫游行为仍未穷尽。本批不能作为全项目“完全对齐”的结论，也没有用测试通过替代这些证据。
