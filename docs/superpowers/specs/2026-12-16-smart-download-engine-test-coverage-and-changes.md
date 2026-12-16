# 智能下载引擎（P0–P5）测试覆盖与改动清单

> 基线提交：`bfd1a27 perf: 降低核心下载进程内存占用（GC 约束、pprof、BT 参数可调）`
> 设计文档：`docs/superpowers/specs/2026-12-15-smart-download-engine-design.md`
> 统计范围：当前工作区全部未提交改动（含 P0–P5）。

## 1. 总体规模

| 类别 | 数量 |
|---|---|
| 修改的源码/配置/文案文件 | 58 |
| 新增源码文件 | 18（3,938 行） |
| 新增测试文件 | 26（新增用例 137 个） |
| 修改的测试文件 | 13（新增用例 9 个） |
| 合计新增测试用例 | 146 |

校验状态：`go build ./...`、`go vet ./...`、`go test ./...` 全部通过；关键包 `-race`（engine / scheduler / bittorrent / protocol / ui / adaptive）通过；`mygo i18n check` 通过（6 种语言，239 条消息）。

---

## 2. 改动清单（按阶段与模块）

### P0 观测
- `internal/engine/engine.go`、`worker.go`、`chunk.go`、`plan.go`、`progress.go`、`retry.go`：每片吞吐、TTFB、错误 Kind 计数与遥测汇总；并发决策日志。
- `internal/engine/eta_test.go`、`internal/engine/controlled_test.go`、`internal/engine/retry_controller_test.go`：观测与受控路径测试。
- `main.go`、`internal/rpc`：pprof 面板入口。
- `internal/protocol/probe_adaptive_test.go`：探测指标采集。

### P1 源画像 + AIMD 并发 + 探测升级
- 新增 `internal/adaptive/`：
  - `profile.go`：`SourceProfile`（按 host + 大小分桶）画像、EWMA 吞吐/延迟/失败率、TTL 与惩罚冷却、脏标记与批量刷盘。
  - `concurrency.go`：AIMD 并发控制器（加性增、乘性减、ceiling 记忆、下限/上限夹取、Range 不可用保持目标）。
  - `selector.go`：按吞吐与失败率加权的源选择器，无可用源返回 -1。
- 新增 `internal/store/source_profile.go`：`source_profiles` 表读写、自适应设置存储与迁移。
- `internal/scheduler/adaptive.go`：设置映射、调度器接线、画像批量落盘、失败重排队、重置画像。
- `internal/engine/adaptive.go`、`controlled.go`：受控下载循环，AIMD 并发生效、错误回退与重规划。
- `internal/protocol/http.go`、`protocol.go`：探测测速、同 host 最终 URL 复用（跨 host 不采用）、服务端指纹。
- `internal/settings/settings.go`：自适应默认开启（总开关 + 四阶段开关）、并发边界归一。
- `internal/api/types.go`、`internal/appservice/*`、`proto`、`grpcx`、`openapi.yaml`：自适应开关与并发边界透传。

### P2 智能重试与源级熔断
- 新增 `internal/adaptive/retry.go`：动态重试预算（受失败率影响）、连续瞬时失败熔断、限流立即熔断且冷却有上限、半开恢复事件、惩罚持久化与重启恢复（忽略过期惩罚）。
- 新增 `internal/protocol/ftp_errors.go`：FTP 4xx/5xx 状态分类、`textproto.Error` 包装保留原因、MDTM 源变化检测。
- `internal/protocol/errors_classify.go`、`ftp.go`：错误分类补齐，FTP 不再无脑重试。
- `internal/engine/retry.go`：重试控制器接入单分片与下载回退路径，终态错误跳过控制器，冷却以轮次错误上报。
- `internal/scheduler/scheduler.go`：重试策略与熔断器注入、预算使用遥测失败率、熔断事件日志。
- `internal/ui/settings_dialog.go`、`settings_effective.go`：自适应重试开关与并发设置项。
- `locales/*.json`（6 种语言）：新增自适应/带宽/源画像重置文案。

### P3 带宽调度 + 优先级 / ETA
- 新增 `internal/adaptive/bandwidth.go`：时段限速表解析与匹配（跨天回绕）、按权重/优先级/SRTF 的全局带宽分配、BT 下载/上传配额封顶与再分配、调度覆盖目标速率。
- 新增 `internal/scheduler/bandwidth.go`：`BandwidthBroker` 接线、每任务配额再平衡、修改总限速即时重算、BT 活动纳入统一预算、并发控制器受 broker 上限约束、待下载任务按优先级/ETA/FIFO 排序、`EstimatedFinish`。
- `internal/engine/progress.go`、`engine.go`：ETA 估算（两样本起步、稳定速度、抖动置信区间、尾部修正、低速夹取与无数据处理）。
- `internal/store/store.go`：任务 `priority` 列与迁移、按协议/优先级有序取待下载任务、更新优先级；设置表新增带宽字段。
- `internal/api`、`appservice`、`proto/grpcx`、`openapi.yaml`：任务优先级、`sched_policy`、ETA 字段与 `bandwidth_*` 设置透传。
- `internal/ui/task_row.go`、`priority_eta_test.go`、`settings_dialog.go`：优先级选择、ETA 文本、总限速与权重设置。
- `internal/scheduler/bandwidth_test.go`、`internal/adaptive/bandwidth_test.go`、`internal/store/store_test.go` 相关用例覆盖。

### P4 多源与故障转移
- 新增 `internal/scheduler/multisource.go`：镜像 URL 规范化、多源开关判断、镜像源池构建（过滤与拼接安全标记）、故障转移选择。
- `internal/engine/sources.go`：分片源分配（新分片与续传分片固定主源）、失败切换、拼接安全时保留进度否则重置、连续失败三次后尝试切换、无备选保持原源。
- `internal/scheduler/scheduler.go`：`sourceChanged` 分支、镜像透传、`mirrors` 列读写。
- `internal/store/store.go`：`tasks.mirrors` 列与幂等迁移、往返读写。
- `internal/ui/add_task_dialog.go`、`mirrors_test.go`：镜像 URL 解析、添加对话框透传镜像、批量与 BT 隐藏镜像。
- `internal/api/types.go`、`appservice/convert.go`、`proto/grpcx/convert.go`、`openapi.yaml`：`mirrors` 全链路透传。

### P5 内容感知与完整性
- **BT 能力外露**
  - 新增 `internal/bittorrent/options.go`：`SetSequential`、`SetFilePriority`、`SelectedFiles`、顺序下载窗口推进（每 250ms `PiecePriorityNow` + `Next`）、选择性下载分片区间合并与完成判定、文件列表规范化。
  - `internal/bittorrent/bittorrent.go`：选项状态加锁与版本唤醒、`StartDownloading` 单次启动下载循环、`Snapshot/Detail/Complete` 按选中文件统计。
  - `internal/scheduler/bittorrent.go`：`normalizeBTFiles`（拒绝绝对路径与 `..`）、透传顺序/选择性下载选项。
  - `internal/store/store.go`：`bt_sequential`、`bt_files`、`final_url` 列与迁移，`UpdateTaskFinalURL`。
  - `internal/api`、`appservice`、`proto/grpcx`、`openapi.yaml`、`internal/ui/add_task_dialog.go`、`locales/*.json`：任务级 BT 选项与 `final_url` 展示/透传；对话框 BT 分支渲染复选框与多行文本框，窗口高度 460→540。
- **BT 代理与磁盘预检**
  - 新增 `internal/bittorrent/dialer.go`：`proxyDialer` 实现 peer 连接拨号，支持 SOCKS5（`dialer.NewSocks5`）与 HTTP/HTTPS CONNECT（Basic 认证、bufio 预读字节保留）。
  - `internal/bittorrent/bittorrent.go`：通过 `AddDialer` 让 peer 连接与元数据抓取共用代理策略，`DialForPeerConns=false`。
  - `internal/protocol/proxy.go`：新增 `PeerProxyFunc()`，复用 HTTP 代理策略（先 https 后 http）。
  - `internal/scheduler/bittorrent.go`：`preflightBittorrentDisk` 磁盘空间预检，磁力链接拿到元数据后补预检。
- **源变化前缀保留**
  - 新增 `internal/protocol/prefix.go`：`RangeDigestSource`、`ChunkDigestStreamer` 接口，`VerifyReusablePrefix`（优先区间摘要头，退化 5 个 64 KiB 窗口抽检）、`VerifyFileRangeDigest`、`trimDigest`。
  - `internal/protocol/http.go`：`OpenChunkWithDigest`、`RangeDigest`、区间摘要头解析（仅 `Content-Digest`/`Digest`/`Content-MD5`）。
  - `internal/protocol/protocol.go`：新增可重试错误 `ErrChunkDigestMismatch`。
  - 新增 `internal/scheduler/prefix.go`：`contiguousResumePrefix`、`progressWithinPrefix`。
  - `internal/scheduler/scheduler.go`：源变化但总大小未变且续传前缀存在时先核对前缀，保留则截断进度、标记 `sourceChanged=false`，不一致回退全量重下。
  - 新增 `internal/engine/prefix.go`：`contiguousPrefix`、`tryPreservePrefix`（最多一次、重新 Probe 确认总大小）、`keepVerifiedPrefix`。
  - `internal/engine/engine.go`、`controlled.go`：Range/源变化分支先尝试前缀保留，成功则继续，失败走 `runStreaming(0)`。
- **分片级校验**
  - `internal/engine/worker.go`：分片流式写入后按区间摘要校验，失败只回退该分片进度；整文件摘要误报保护（摘要等于整文件摘要且非整文件区间时跳过）。
  - `internal/scheduler/scheduler.go`：`jobOpts` 下发 `VerifyChunkDigest`、`WholeDigestAlgorithm`、`WholeDigest`。

### 其他顺带改动
- `internal/ui/open.go`、`open_unix.go`、`open_windows.go`、`nativefolder/picker_windows.go`：平台打开逻辑拆分。
- `internal/rpc/contract_test.go`、`internal/rpc/grpcx/convert_test.go`、`internal/ui/settings_effective_test.go`、`internal/ui/add_task_dialog_e2e_test.go`：契约/转换/设置校验用例随新字段扩充。
- `internal/adaptive/retry_test.go`：两处写死 2026-12-15 的熔断恢复用例改为基于 `time.Now().UTC()`，避免日期过期失败。
- 调度器测试统一等待 `sc.Run` 退出后再取消上下文并关闭 store，消除 `-race` 下临时目录清理竞态。
- `proto/lgdm/v1/lgdm.proto` + `buf generate` 生成 `internal/rpc/grpcx/pb/lgdm*.pb.go`。

---

## 3. 测试覆盖清单

### 3.1 新增测试文件（26 个 / 137 用例）

#### internal/adaptive（5 文件 / 37 用例）
| 文件 | 用例 | 覆盖点 |
|---|---|---|
| `profile_test.go` | `TestSizeBucketOf`、`TestHostOf`、`TestKeyForGroupsByHostAndBucket`、`TestObserveProbePopulatesCapabilitiesAndEWMA`、`TestObserveChunkUpdatesThroughputLatencyAndFailRate`、`TestObserveChunkIgnoresContextCanceled`、`TestFreshAndPenalized`、`TestRegistryConcurrencyPenaltyAndDirtyLifecycle`、`TestRegistryPersistsToStoreAndResetClearsBoth`、`TestNewRegistryNilStoreAndReset` | 画像键分组、探测/分片观测、EWMA、TTL 与惩罚、脏标记刷盘、重置与空 store |
| `concurrency_test.go` | `TestAIMDInitialTargetClamping`、`TestAIMDAdditiveIncreaseOnThroughputGrowth`、`TestAIMDErrorBackoffHalvesAndRemembersCeiling`、`TestAIMDErrorBackoffHonorsFloor`、`TestAIMDStagnationBackoffAndCeilingMemory`、`TestAIMDAtCeilingDoesNotExceedTaskLimit`、`TestAIMDRangeUnavailableKeepsTarget`、`TestAIMDClampsObservationTarget` | AIMD 初始夹取、增长 +1、错误减半与 ceiling 记忆、下限、停滞回退、不超任务上限、Range 不可用保持、观测目标夹取 |
| `retry_test.go` | `TestRetryBudgetDynamic`、`TestBreakerOpensAfterConsecutiveTransientFailures`、`TestBreakerRateLimitedOpensImmediatelyAndCapsCooldown`、`TestRetryPolicyOnErrorActionDispatch`、`TestRetryPolicyHalfOpenRecoveryEmitsClosedEvent`、`TestRetryPolicyBudgetUsesFreshProfileFailRate`、`TestBreakerPenaltyPersistsAndSeedsAfterRestart`、`TestSeedBreakersIgnoresExpiredPenalty` | 动态预算、连续瞬时失败熔断、限流立即熔断与冷却上限、错误动作分发、半开恢复事件、预算使用最新失败率、重启恢复、忽略过期惩罚 |
| `bandwidth_test.go` | `TestParseBandwidthSchedule`、`TestScheduleLimitMatchesDayAndWrapAround`、`TestBandwidthAllocationWeightsAndConservation`、`TestBandwidthAllocationPriorityOrder`、`TestBandwidthAllocationSRTFBias`、`TestBandwidthAllocationBTCapsAndRedistribution`、`TestBandwidthAllocationUnlimitedAndDisabled`、`TestBandwidthScheduleOverridesTarget`、`TestBandwidthLookupAndCurrentAreSnapshots` | 限速表解析、跨天匹配、权重量与守恒、优先级、SRTF、BT 封顶再分配、不限速/禁用、调度覆盖、快照语义 |
| `selector_test.go` | `TestSourceSelectorNoAvailableReturnsMinusOne`、`TestSourceSelectorWeightsByThroughputAndFailRate` | 无可用源返回 -1、吞吐/失败率加权选择 |

#### internal/engine（5 文件 / 26 用例）
| 文件 | 用例 | 覆盖点 |
|---|---|---|
| `controlled_test.go` | `TestControlledDownloadCompletesAndAdaptsConcurrency`、`TestControlledPathBacksOffAndReplansOnError`、`TestClampConcurrency`、`TestTelemetryRecordsOnLegacyPath` | 受控路径完成与并发自适应、错误回退重规划、并发夹取、旧路径遥测 |
| `eta_test.go` | `TestETAEstimatorNeedsTwoSamples`、`TestETAEstimatorStableSpeed`、`TestETAEstimatorConfidenceIntervalOnJitter`、`TestETAEstimatorTailCorrection`、`TestETAEstimatorClampsLowSpeedAndHandlesNoData` | 两样本起步、稳定速度、抖动置信区间、尾部修正、低速夹取与空数据 |
| `retry_controller_test.go` | `TestRetrySegmentControllerBudgetExhaustionAndAbort`、`TestRetrySegmentControllerTerminalErrorSkipsController`、`TestRetrySegmentControllerAcquireGateAndCooldownDirective`、`TestRetrySegmentNilControllerKeepsLegacyPath`、`TestDownloadFallbackWithRetryUsesController`、`TestJobRunRetriesWithController`、`TestControlledPathReportsCooldownAsRoundError` | 预算耗尽中止、终态跳过、门控与冷却指令、nil 走旧路径、回退重试、任务级重试、冷却上轮报 |
| `sources_test.go` | `TestAssignSourceForNewChunksAndResumedPinToPrimary`、`TestTryFailoverResetsProgressForUnsafeSplice`、`TestTryFailoverKeepsProgressWhenBothSpliceSafe`、`TestTryFailoverAfterThreeConsecutiveFails`、`TestTryFailoverNoAlternativeKeepsSource` | 分片源分配与续传固定主源、不安全拼接重置进度、安全拼接保留、三次失败切换、无备选保持 |
| `prefix_test.go` | `TestContiguousPrefix`、`TestKeepVerifiedPrefix`、`TestTryPreservePrefix`、`TestTryPreservePrefixRejectsChangedContent`、`TestTryPreservePrefixRejectsDifferentTotal` | 连续前缀计算、保留后进度/截断、前缀保留成功、内容变化拒绝、总大小变化拒绝 |

#### internal/protocol（3 文件 / 16 用例）
| 文件 | 用例 | 覆盖点 |
|---|---|---|
| `prefix_test.go` | `TestVerifyReusablePrefixWithRangeDigest`、`TestVerifyReusablePrefixFallsBackToSampling`、`TestVerifyReusablePrefixSmallPrefixSingleWindow`、`TestVerifyReusablePrefixEdgeCases`、`TestPrefixSampleWindows`、`TestVerifyFileRangeDigest`、`TestChunkDigestMismatchIsRetryable` | 区间摘要头校验、无摘要头 64 KiB 抽检、小前缀单窗口、边界输入、采样窗口、区间摘要校验、分片摘要错误可重试 |
| `probe_adaptive_test.go` | `TestAdoptFinalURLReusesSameHostOnly`、`TestHTTPProbeReusesSameHostRedirectTarget`、`TestHTTPProbeCrossHostRedirectNotAdopted`、`TestHTTPProbeMeasuresThroughputOnLargeRangeCapableSource`、`TestHTTPProbeSkipsThroughputForSmallFile`、`TestHTTPProbeThroughputFailureIsNonFatal` | 最终 URL 仅同 host 复用、重定向复用、跨 host 不采用、大文件测速、小文件跳过测速、测速失败不致命 |
| `ftp_errors_test.go` | `TestFTPStatusClassification`、`TestFTPReplyErrorWrapsTextprotoAndPreservesCause`、`TestFTPVerifyMDTMDetectsSourceChange` | FTP 状态分类、错误包装保因、MDTM 源变化检测 |

#### internal/scheduler（5 文件 / 30 用例）
| 文件 | 用例 | 覆盖点 |
|---|---|---|
| `adaptive_test.go` | `TestAdaptiveConfigFromMapsSettings`、`TestSetAdaptiveConfigDefaults`、`TestApplyAdaptiveOptionsRespectsSwitches`、`TestApplyAdaptiveOptionsWiresTelemetryAndAIMD`、`TestRecordProbeProfileStoresCapabilitiesAndFreshness`、`TestFlushAllPersistsDirtyProfiles`、`TestFlushProfilesRequeuesOnPersistFailure`、`TestResetSourceProfilesClearsMemoryAndStore`、`TestSchedulerEndToEndAdaptiveRecordsProfile` | 设置映射、默认值、开关生效、遥测/AIMD 接线、探测画像落库、脏画像刷盘、失败重排队、重置画像、端到端画像记录 |
| `bandwidth_test.go` | `TestBandwidthConfigFromMapsSettings`、`TestRebalanceBandwidthAllocatesPerTask`、`TestSetDownloadLimitKiBRebalancesTasks`、`TestRebalanceBandwidthRoutesWithBTActivity`、`TestBrokerConcurrencyControllerCapsTarget`、`TestApplyAdaptiveOptionsWrapsControllerWithBroker`、`TestSortPendingByPriorityETAAndFIFO`、`TestEstimatedFinish` | 设置映射、每任务配额、改限速即时重算、BT 活动路由、并发上限、broker 包装、排序（优先级/ETA/FIFO）、预计完成时间 |
| `multisource_test.go` | `TestNormalizeMirrors`、`TestMultiSourceEnabled`、`TestMirrorSpliceSafetyAndDigestConflict`、`TestBuildMirrorSourcePoolFiltersAndMarksSpliceSafe`、`TestSchedulerFailsOverToMirror` | 镜像规范化、开关、拼接安全与摘要冲突、源池过滤标记、调度器故障转移集成 |
| `retry_test.go` | `TestApplyAdaptiveOptionsWiresRetryPolicy`、`TestSchedulerRetryPolicyPersistsBreakerPenaltyAndResets`、`TestSchedulerRetryBudgetUsesTelemetryFailRate`、`TestSchedulerRetryPolicyLogsBreakerEventWithoutPanic` | 重试策略接线、熔断惩罚持久化与重置、预算使用遥测失败率、熔断事件日志 |
| `prefix_test.go` | `TestContiguousResumePrefix`、`TestProgressWithinPrefix`、`TestNormalizeBTFiles`、`TestSchedulerPreservesPrefixOnSourceChange` | 续传前缀计算、进度截断、BT 文件列表校验（拒绝绝对路径/`..`）、源 ETag 变化但前缀一致时只重下后两个分片的集成验证 |

#### internal/bittorrent（2 文件 / 14 用例）
| 文件 | 用例 | 覆盖点 |
|---|---|---|
| `options_test.go` | `TestNormalizeBTFileList`、`TestEqualStrings`、`TestMergePieceRanges`、`TestHandleOptionsBeforeMetadata`、`TestSelectiveDownloadSnapshot`、`TestSequentialDownloadCompletes` | 路径规范化、字符串比较、分片区间合并、元数据前设置选项、选择性下载统计收敛、顺序下载端到端完成 |
| `dialer_test.go` | `TestProxyDialerDirect`、`TestProxyDialerHTTPConnect`、`TestProxyDialerHTTPConnectFailure`、`TestProxyDialerHTTPConnectBufferedTail`、`TestProxyDialerSOCKS5`、`TestProxyDialerSOCKS5BadAuth`、`TestProxyHostPort`、`TestProxyDialerConnectRefused` | 直连、HTTP CONNECT（含 Basic 认证）、407 失败、缓冲尾字节保留、SOCKS5（成功/认证失败）、host:port 解析、连接拒绝 |

#### 其他包（6 文件 / 14 用例）
| 文件 | 用例 | 覆盖点 |
|---|---|---|
| `internal/settings/adaptive_test.go`（3） | `TestLoad_AdaptiveDefaultsAndPersistedWins`、`TestSave_NormalizesAdaptiveBounds`、`TestSave_NormalizesBandwidthWeightsAndSchedule` | 自适应默认值、持久化优先、并发边界归一、权重与限速表归一 |
| `internal/store/source_profile_test.go`（4） | `TestSourceProfilesRoundtripUpsertAndClear`、`TestAdaptiveSettingsDefaultsAndEffective`、`TestAdaptiveSettingsRoundtrip`、`TestAdaptiveSettingsLegacyMigration` | 画像往返/upsert/清空、自适应设置默认与生效值、往返、旧库迁移 |
| `internal/store/store_p5_test.go`（2） | `TestTaskP5FieldsRoundtrip`、`TestMigrateAddsP5Columns` | `BTSequential`/`BTFiles`/`FinalURL` 往返与 Clone 深拷贝、旧库补列 |
| `internal/ui/mirrors_test.go`（2） | `TestParseMirrorURLs`、`TestAddTaskDialogPassesMirrorsAndHidesForBatchOrBT` | 镜像解析去重、对话框透传镜像、批量/BT 隐藏 |
| `internal/ui/priority_eta_test.go`（2） | `TestAddTaskPriorityValue`、`TestEtaTextPrefersEngineETA` | 优先级取值、ETA 文本优先用引擎 ETA |
| `internal/ui/settings_reset_test.go`（1） | `TestSettingsResetSourceProfilesRequiresConfirmation` | 重置源画像需二次确认 |

### 3.2 修改的测试文件新增用例（13 文件 / 9 用例）
| 文件 | 新增用例 | 覆盖点 |
|---|---|---|
| `internal/store/store_test.go` | `TestTaskPriorityUpdateAndOrderedPending`、`TestSettingsBandwidthFieldsRoundtrip`、`TestMigrateAddsPriorityColumns`、`TestTaskMirrorsRoundtrip` | 优先级更新与有序待下载、带宽设置往返、旧库补列、镜像往返 |
| `internal/scheduler/disk_preflight_test.go` | `TestPreflightBittorrentDisk` | BT 磁盘预检（未知总量、已落盘、小额空间、超额报 `ErrInsufficientDiskSpace`） |
| `internal/scheduler/scheduler_test.go` | （扩充既有用例） | 调度器自适应/源变化/恢复流程 |
| `internal/bittorrent/bittorrent_test.go` | `TestSetLimitsUpdatesInPlace` | 限速运行时就地更新 |
| `internal/appservice/service_test.go` | `TestCallResetSourceProfiles` | 重置源画像 API 调用 |
| `internal/ui/add_task_dialog_bt_e2e_test.go` | `TestAddTaskDialog_BTAdvancedOptions`、`TestParseBTFiles` | BT 选项显示/提交透传、普通链接不提交残留、分隔符解析 |
| `internal/ui/add_task_dialog_e2e_test.go` | （扩充既有用例） | 对话框新增字段后的状态断言 |
| `internal/ui/settings_effective_test.go` | （扩充既有用例） | 自适应/带宽设置有效值 |
| `internal/rpc/contract_test.go`、`internal/rpc/grpcx/convert_test.go` | （扩充既有用例） | 新字段契约与 PB 转换 |
| `internal/ui/debouncer_test.go`、`internal/ui/open_test.go`、`internal/ui/testenv_test.go` | （调整） | 平台拆分后适配与测试环境尺寸 |

---

## 4. 验证命令

```bash
gofmt -l $(git status --porcelain | awk '{print $2}' | grep '\.go$')
go build ./...
go vet ./...
go test ./...
go test -race ./internal/engine/... ./internal/scheduler/... ./internal/bittorrent/... \
  ./internal/protocol/... ./internal/ui/... ./internal/adaptive/...
PATH="$HOME/go/bin:$PATH" ~/go/bin/mygo i18n check
```

## 5. 说明与未覆盖项

- 真实公网 BT peer 网络、真实 SOCKS5/HTTP 代理服务未纳入自动化测试，均以本地假代理/回环服务替代。
- 跨平台 Windows 原生打开与文件夹选择（`open_windows.go`、`picker_windows.go`）仅交叉编译检查，无运行期用例。
- UI 对话框 e2e 测试窗口尺寸按新高度调整，但未引入截图级视觉回归。
- 源变化前缀保留集成测试使用同机 `httptest` 服务，未覆盖高延迟网络下 5 个 64 KiB 抽检窗口的分布式一致性。
