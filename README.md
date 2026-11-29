# 离线插件仓能力校验器

题面见 `task/PROMPT.txt`。本包用 **Go 标准库**（go 1.20，无第三方依赖）实现一个针对
自造对象格式的签章后校验器，证明一份虚构模块只会请求它已声明的能力。

仓库自带 `fixture.json`（只读最小样本）与 `fixture_test.go`（样本形状检查），二者均未改动。

## 运行

```powershell
go test ./...            # 14 个测试，含原始 TestPublicInput
go vet ./...
go run ./cmd/validator                       # 由 fixture.json 合成模块并完整校验
go run ./cmd/validator -module module.json   # 校验外部扩展模块
go run ./cmd/validator -scenario samevalue   # 具名场景（见下）
```

场景：`samevalue | overlap | truncation | cycle | insufficient | aliasrange | sparse`。
输出为脱敏 JSON。

## 文件职责

| 文件 | 职责 |
| --- | --- |
| `model.go` | 数据模型、JSON 加载、把别名/跨段范围/数值引用**归一到真实对象代** |
| `synthesize.go` | 把最小只读样本合成为可校验模块（不改样本） |
| `engine.go` | 字节级引擎：任意宽度大/小端编解码、窄字段高位截断、字段覆盖的按序模拟、按链接顺序绑定对象代 |
| `orders.go` | 合法链接顺序枚举（有上界）、依赖环检测、最短错误依赖链、总入口 `Validate` |
| `verdict.go` | 三值判定（支持/否定/证据不足）与脱敏报告 DTO |
| `exhaustive.go` | 小模块按字节穷举 + 端序/截断/同址不同代/依赖环四项交叉检查 |
| `sparse.go` | 大体积稀疏映射：单符号重绑的实际重查闭包，与完整重算逐项比对 |
| `scenarios.go` | 每类关键情形的可执行构造器（测试与 CLI 复用） |
| `cmd/validator/main.go` | 命令行入口 |

## 关键设计

- **归一先于判定**。符号别名（`alias`）与跨段地址范围（`range`）先解析到真实对象代
  （`base + generation`）。仅按数值（`value`）引用时，同址不同代全部命中，标记为歧义。
- **同值不同对象**。同一 `Value` 可对应多个 `generation`，携带不同能力集。歧义引用在某个
  具体链接顺序里，绑定到“最近被显式定位”的那一代；无前置定位时退化为最低代。因此两个顺序
  写入的数值可以相同，引用的对象代与能力结论却不同（见 `TestSameNumericValueDifferentObjectByOrder`）。
- **填补覆盖后续输入字节**。重定位在具体顺序上逐步模拟：每次从当前负载读加数、按字段宽度
  截断后写回；字段区间相交时，后执行者读到被改写的字节（见 `TestOverwritingChangesLaterAddend`）。
- **三值结论**。对每个重定位项跨全部合法顺序聚合：任一顺序确定违规即 `refuted`；否则若存在
  顺序无法唯一解析则 `insufficient_evidence`；全部顺序成立才 `supported`。环结构直接 `refuted`。
  枚举超上界时模块级结论保守降为 `insufficient_evidence`，绝不输出假阳性“支持”。
- **最短错误依赖链**。在“显式依赖 + 字段覆盖”图上用 BFS 回溯到根因，输出重定位 ID 链。
- **报告不含真实地址**。`Symbol.Value` / `Symbol.Address` / 绝对负载偏移只参与内部计算；
  报告 DTO 仅含符号 ID、重定位 ID、负载区编号与区内相对偏移，由 `TestReportContainsNoRealAddress`
  对序列化结果做禁用字段断言强制保证。
- **小 vs 大**。小模块（重定位数 ≤ 8）做有界字节穷举与全拓扑枚举；大体积模块不枚举阶乘级顺序，
  改用确定性单序 + 反向索引求重绑重查闭包，并断言与完整重算等价（65 项全量 vs 实际重查 1 项）。

## 题面短语到代码

| 题面要求 | 落点 |
| --- | --- |
| 负载区编号/相对偏移/宽度/符号代/允许用途 | `Relocation`（`model.go`） |
| 别名与跨段范围归一到真实对象代 | `normalizeRef`（`model.go`） |
| 两个顺序同值却引用不同对象 | `Binding.resolve` + `TestSameNumericValueDifferentObjectByOrder` |
| 填补覆盖后续记录输入字节 | `simulateOrder` / `overlapSources`（`engine.go`） |
| 支持/否定/证据不足 | `judgeReloc` / `combineVerdicts`（`verdict.go`） |
| 最短错误依赖链 | `shortestErrorChain`（`orders.go`） |
| 报告不应包含真实地址 | 脱敏 DTO + `TestReportContainsNoRealAddress` |
| 字节穷举：端序/截断/同址不同代/环 | `ExhaustiveBytes`（`exhaustive.go`） |
| 大体积稀疏：单符号重绑重查区间 vs 完整重算 | `RebindAndCompare`（`sparse.go`） |
