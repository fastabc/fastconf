# FastConf v1.9.0 候选版性能比较（2026-12-12）

本轮复测根 README 中的三个场景和 FastConf 一项诊断开销。
**读取已发布的配置无需分配；重新加载和复制诊断视图仍有成本。**
启动、重载和读取测的是不同操作，不应加权合并成库的综合排名。

## 源码与范围

- FastConf `1cf91e83790657e7f7798aa046b7ffe3a62e7166`。从该提交导出独立源码，
  [比较模块](go.mod)声明 v1.9.0，通过 `replace github.com/fastabc/fastconf => ../..`
  选择本地源码，不是从远端拉取发行包。
- Apple M5 Pro，darwin/arm64，Go 1.27.5，CGO=1，GOMAXPROCS=4，GOGC=100，
  默认 JSON。比较模块先通过 race 测试，随后串行计时，机器非独占。
- Viper 1.21.0、Koanf 2.3.0。每项 5 次，目标时长 200 ms，保留全部样本，
  下表为中位数。括号内是最小值至最大值，不是置信区间，也不是请求延迟分位数。

## YAML 启动和有效重载

| 输入和操作 | 实现 | µs/op（范围） | B/op | allocs/op |
| --- | --- | ---: | ---: | ---: |
| 4 KiB 启动 | FastConf | 97.1（96.4–97.9） | 107,631 | 1,351 |
| 4 KiB 启动 | Viper | 94.0（92.9–94.8） | 112,592 | 1,660 |
| 4 KiB 启动 | Koanf | 115.9（115.3–122.9） | 129,416 | 2,645 |
| 64 KiB 有效重载 | FastConf | 1,433.7（1,429.1–1,444.7） | 1,587,178 | 18,676 |
| 64 KiB 有效重载 | Viper | 1,539.8（1,505.7–1,615.3） | 1,849,477 | 25,175 |
| 64 KiB 有效重载 | Koanf | 1,853.6（1,826.3–1,880.9） | 2,081,476 | 40,334 |

[夹具](compare.go)的 4 KiB 和 64 KiB YAML 分别包含 32 和 512 个列表项。
启动从内存字节到完成校验的结构体，不含文件读取；FastConf 调用
`Load`，不启动后台 worker。有效重载在两个合法版本之间交替，改变
Counter/Mirror 并校验发布后的值。FastConf 使用内存 Provider，不能命中文件指纹。
Viper、Koanf 每次构建新解析器，适配器负责结构解码、统一校验、JSON 哈希去重
和原子发布。结果包含这些工作，不是单独的 YAML 解析成本。

## 热读与诊断

| 读取路径 | ns/op | B/op | allocs/op |
| --- | ---: | ---: | ---: |
| 直接读结构体字段 | 0.2274 | 0 | 0 |
| `atomic.Pointer` | 0.2546 | 0 | 0 |
| FastConf 适配器 | 0.3867 | 0 | 0 |
| Viper 适配器 | 0.3696 | 0 | 0 |
| Koanf 适配器 | 0.4167 | 0 | 0 |

三种适配器都读取已发布的结构体字段，不做字符串键查找。亚纳秒值衡量紧循环吞吐量，
不是单笔业务请求时延。根模块的 `BenchmarkGet` 和 CI 门禁不经过此比较适配器，
应直接参阅[性能说明](../../docs/design/perf.md)。

FastConf 对 1 MiB YAML 生成的快照执行 `MapWarm`，中位数为 772,199 ns/op、
2,883,944 B/op、16,388 allocs/op。视图缓存避免再次构建中间树，但仍要为调用者
复制一份可修改的结果。累计分配字节数不是快照保留堆或进程 RSS。

## 复现

在上述提交的仓库根目录执行。先运行正确性检查，计时不带 race：

```sh
export GOPROXY=direct GOWORK=off GOMAXPROCS=4 GOGC=100 GOEXPERIMENT=
go version
go -C benchmarks/compare test -mod=readonly -count=1 -race ./...
for bench in '^BenchmarkCompare$/^4KiB$/^Startup$' \
             '^BenchmarkCompare$/^64KiB$/^ValidReload$' \
             '^BenchmarkHotRead$' \
             '^BenchmarkFastConfDiagnostics$/^1024KiB$/^MapWarm$'; do
  go -C benchmarks/compare test -mod=readonly -run '^$' \
    -bench "$bench" -benchmem -benchtime=200ms -count=5
done
```

本次共 12 组、60 条计时样本，不包含远程服务、磁盘冷启动、并发写入、独立延迟采样、
峰值 RSS 或环境变量适配器。需要更多场景时按[完整运行说明](README.md)重新采集。
2026-11-26 的 v1.7.0 详细报告可用
`git show 1cf91e8:benchmarks/compare/REPORT.zh.md` 查阅。其源码、工具链、
采样时长和范围不同，不能将两次表格的差值当作本版本的收益。
