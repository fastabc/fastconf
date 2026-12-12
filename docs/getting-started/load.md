# 一次加载：单个配置文件

适合启动时读取配置、之后随部署重启的程序。调用 `LoadFile[T](path, opts...)`，
直接得到 `*T`，无需 context、Provider、State 或 Close。
单参数入口新增于 v1.2.0；可选的 `opts...`（例如 `WithFS`）从 v1.8.0 起提供。

```yaml
# app.yaml
port: 8080
```

```go
package main

import (
    "log"

    "github.com/fastabc/fastconf"
)

type Config struct {
    Port int `json:"port" fc:"min=1,max=65535"`
}

func main() {
    cfg, err := fastconf.LoadFile[Config]("app.yaml")
    if err != nil {
        log.Fatal(err)
    }
    log.Printf("port=%d", cfg.Port)
}
```

完整程序：[examples/single-file](../../examples/single-file/README.md)。
Go 1.25+，仓库根目录执行：

```sh
go run ./examples/single-file
```

预期 `port=8080`。将键写为 `prot` 或值改成 0 会失败。文件不存在直接报错，
不会当作可选配置跳过。未知扩展名、解析失败和超过 4 MiB 的文件也会报错。
错误分类：文件缺失或无法读取包装 `ErrProvider`（超限同时包装 `ErrTooLarge`）；
未知扩展名、语法错误、无法解码到结构体或未知键包装 `ErrDecode`，与 `conf.d`
目录发现对语法错误的分类一致；字段校验失败包装 `ErrInvalid`。

## 默认行为

- 只读取指定文件，不扫描 `conf.d`，不合并 profile 或环境变量。
- 按注册的字面文件后缀选择 YAML / JSON / TOML / INI 解析器；`config.json;draft` 不会按 JSON 解析。YAML 只允许一个非空文档；结构体统一使用 `json` 标签。
- 默认拒绝未知字段，自动执行缺失键 `default`、typed hooks、`Defaults()` 和 `fc` 校验。
- 不启动后台任务；返回值由调用方拥有，不涉及共享快照或关闭操作。

例如 `default:"8080" fc:"min=1,max=65535"` 只在缺少 `port` 键时填充 8080，
再执行范围校验，因此显式输入 0 会保留并被 `min=1` 拒绝。需要把零值也替换为
默认值时，实现 `Defaults()` 方法。`fc:"default=…"` 已在 v1.7.0 移除，残留的声明会
在读取文件之前报错。迁移方式见 [`fc` 默认值迁移](../cookbook/processing/field-meta.md#migrating-from-fc-defaults)。
文件解码器或默认值 hook 中的 panic 返回 `ErrPanic`。

## 需要更多控制时

`LoadFile[T](path, opts...)` 支持传入 `WithFS`、`WithDecodeFormat`、`WithUnknownFields`、
`WithTypedHook`、`WithValidator`、`WithPolicy`、`WithTransform` 等加载选项。若需要多源合并、
快照诊断或运行期热更新，请使用返回 `*State[T]` 的 `Load[T](ctx, opts...)`：

```go
state, err := fastconf.Load[Config](ctx,
    fastconf.WithProvider(source.NewFile("app.yaml")),
    fastconf.WithUnknownFields(fastconf.UnknownError),
    fastconf.WithDecodeFormat(fastconf.YAML),
)
```

此片段需导入 `github.com/fastabc/fastconf/providers/source` 并处理 `err`。
`Load` 保持原有语义：默认还会扫描 `conf.d`，`source.NewFile` 将缺失文件视为
空层，`state.Value()` 及其可达对象须保持只读。多层默认值可使用
[base 默认层](../cookbook/processing/field-meta.md#missing-zero-and-null)。
运行期间需要更新时转到[动态管理](dynamic.md)。
