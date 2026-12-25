# nile-observe 离线交班

本页假定已有可运行的 `nile-observe` 和由交接方另行提供的本地普通文件。命令不替你下载缺件；离线模式不会回退到联网。先用 `nile-observe --help` 看 JSON 用法：`network: true` 表示该模式可能联网，`ready: false` 的帮助文档不是观测结果。不要把 `--help` 加到其他命令后面。

## 最小复核步骤

1. 保留交班原件，并通过独立可信渠道取得各文件的 SHA-256。下面的 `$WINDOW_SHA256`、`$HEADER_SHA256`、`$BLOCK_SHA256` 分别代表这些预期摘要（各为 64 个小写十六进制字符）；不要用待核对文件现场生成的摘要替代预期值。文件参数是可读的本地普通文件，不是 URL 或标准输入。

2. 断网重放完整窗口，将预期窗口摘要放在末尾。用新文件保存输出，不覆盖归档；如果另有同一窗口的独立桥接结果，可逐字节比对：

   ```sh
   nile-observe --replay-window window.json --expect-sha256 "$WINDOW_SHA256" > replayed-bridge.json
   # 仅在上一步退出 0 且有独立基准时：
   cmp replayed-bridge.json expected-bridge.json
   ```

   `--expect-sha256` 核对这次实际送去复核的原始字节（包括空白和换行），不是核对 JSON 的规范化结果。摘要匹配不证明来源，窗口的语义检查仍会执行。不提供摘要后缀时，原命令仍能核结构，但不能证明本次读取与交接字节一致。

   窗口是 `gotron.nile.recorded_window.v1` JSON。工具复算两批捕获和有序补件，再核内嵌结论；输出的 `mode: "replay-bridge"` 是复算结果，不是新采样。沿 `headers` 看完整 ID、父 ID 和毫秒时间：首尾是两批各自的双源共同点；较高的单源头不能代替共同点。中间补件即使经双源核对，也不是任一批的共同点。

3. 有候选时，按文件类型二选一，并按“窗口、候选”的顺序在末尾给两个摘要。窗口摘要不符或窗口无效时，不会打开候选。若只做单窗交接且没有候选，完成第 2 步即可：

   ```sh
   nile-observe --replay-window window.json --compare-header common-header.pb --expect-sha256 "$WINDOW_SHA256" "$HEADER_SHA256"
   nile-observe --replay-window window.json --compare-block candidate-block.pb --expect-sha256 "$WINDOW_SHA256" "$BLOCK_SHA256"
   ```

   不能只给其中一份摘要、重复同一摘要或后缀。除单窗、候选、整段头和下文两窗交接外，其他模式不接收此后缀。即使两个摘要都正确，也可能因头冲突、交易根不符或重复 TxID 而拒绝。

   - **头相符**：`compare-window-header` 核对 `before` 或 `after` 的完整原生头字段。候选须是裸的规范 protobuf `core.BlockHeaderRaw`，不超过 4 KiB。不要传 RPC JSON、十六进制文本、`BlockHeader` 包装或整块。
   - **正文相符**：`compare-window-block` 先核同一个头，再以原顺序核完整交易根和块内 TxID 是否唯一。`transaction_count`、`tx_trie_root` 是这份候选的核对结果。候选须是无类型前缀的原生 protobuf `core.Block`，不超过 2,001,000 字节。截断、拼接、未知字段、歧义编码、不能按原生字节往返的编码，以及会使交易根计算顺序不稳定的多项 map 均不支持。
   - **根与 TxID 是两项不同检查**：非零根的头配空正文会报根不符，即使头单独能匹配。根相符后仍可能报重复交易，位置从 1 起算，报告第一对检测到的重复。仅修改交易结果不会改变 `raw_data` 的 TxID。不要为通过检查删交易、改序或重写原档。

## 整段候选头的离线交接

用 `--compare-header-range` 核对同一窗口的 **2–5 份**本地规范 `core.BlockHeaderRaw` 文件（每份不超过 4 KiB）：按高度递增，从 `before` 到 `after`，包含每一个中间补证高度。不要加入窗口之外的单源高头，也不要省掉中间头。此模式 `network=false`，既不下载缺件，也不重新排序。

每个文件都必须有通过独立可信渠道取得的 64 位小写十六进制 SHA-256。参数先列窗口和各候选，再按同一顺序列摘要；路径和摘要均不得重复，无摘要不会回退到其他模式。例如一份窗口有一个中间补证时：

```sh
nile-observe --replay-window window.json --compare-header-range before.pb middle.pb after.pb \
  --expect-sha256 "$WINDOW_SHA256" "$BEFORE_SHA256" "$MIDDLE_SHA256" "$AFTER_SHA256" > checked-range.json
```

成功输出 `compare-window-header-range` 的原始 JSON：`links` 是相邻链接数，`headers` 按序标记 `before`、`supplement` 或 `after`。补证不是共同端点；`historical_match: true` 仅表示这些候选字节和窗口记载一致，不能证明出处、实际节点同步、执行或固化；仍为 `external_headers_only`、`ready: false`。

失败只报告首错：先复核窗口和候选数，再按序核候选。候选位置从 1 起算，头部语义冲突会给出该位置的期望高度，后续文件不会被打开。保留失败输出，核对顺序和独立摘要，换回正确原件后用同一条命令复算（另存输出）；不要改写原件或把部分输出当成成功。

## 两份窗口的离线交接

以前窗、后窗为顺序提供两份窗口原件及各自独立取得的预期摘要。两个 SHA-256 必须互异、均为 64 个小写十六进制字符；此模式不能省略摘要，也不能混用候选比较、六读 `--next`、`--bridge` 或 `--live`：

```sh
nile-observe --replay-window earlier.json --next-window later.json \
  --expect-sha256 "$EARLIER_SHA256" "$LATER_SHA256" > window-pair.json
```

每份窗口在实际读取时先核原始字节（含空白），再独立复算并检查内嵌验证。前窗无效时不打开后窗；后窗开始必须严格晚于前窗完整结束（包括末次补件）。退出 0 时，`replay-window-pair` 报告两窗时段、边界头，以及两个共同边界之间的三类证据：

- `missing_dual_source_ranges`：没有双源证据的高度区间。
- `single_source_heights`：其中仅见到单源完整头的去重高度。
- `unseen_ranges` / `unseen_count`：连完整头都没见到的连续区间及总数。父引用不算见到了完整头。

摘要不符会区分前窗和后窗；保留失败输出，核对文件顺序和独立摘要，换回原件后用同条命令复算，不要改写归档以求通过。结果仍为 `external_headers_only`、`ready=false`：不是跨窗连续的证明，没有补块、执行、同步或固化。

## 如何判读失败

- **退出 0**：当前模式完成。离线结果的 `external_headers_only`、`ready: false` 是边界，不是失败。头相符不证明正文相符；正文相符也只表示提交的字节满足历史结构检查，不证明出处、签名、跨实现互通、执行、节点同步、固化、实际跟链或实网状态。
- **退出 1**：读取、校验或输出失败。区分“窗口或候选摘要不符”“不在共同点”“头冲突”“交易根不符”“重复交易位置”及输入错误；保留原档和失败输出，换经过核验的正确文件后重试。短写的输出不要当成完整结果。
- **退出 2**：缺参数、多目标或组合错误。先用单独的 `--help` 复核组合；混用帮助与 `--live` 不会启动观测。

## 其他模式与联网边界

`--replay RECORDING` 读一份 `nile-headers.v1` 六读录制；可加 `--gap HEIGHT` 核一个 `nile-height.v1` 补件。两批录制可用 `--replay EARLIER --next LATER` 比较；有对应的按高补件时，可再加 `--bridge` 及所需的 0–15 份、按高度升序排列的补件。以上重放组合不会发请求。

只有显式选择 `--live`，或把它与 `--record-headers`、`--record-gap RECORDING`、`--record-bridge EARLIER LATER`、`--record-window` 按帮助列出的组合使用，才可能联系固定公开源。它们不是启动节点或追块；本离线流程不运行任何这类组合。
