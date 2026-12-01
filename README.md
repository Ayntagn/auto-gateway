# auto-gateway

终端用的 HTTP 代理网关。客户端连接固定的本地地址，网关按配置顺序选择上游 HTTP 代理，上游不可用时回退直连。HTTPS 流量通过 CONNECT 隧道转发。

## 使用方法

在部署环境中启动网关，并让命令行工具使用代理。

```bash
./auto-gateway --foreground
curl -x http://127.0.0.1:7898 https://example.com
export HTTPS_PROXY=http://127.0.0.1:7898
```

| 参数 | 默认值 | 说明 |
| --- | --- | --- |
| `--listen` | `127.0.0.1` | 监听地址，不能为空。可显式指定其他本地接口地址。 |
| `--port` | `7898` | 监听端口，范围为 `1` 到 `65535`。 |
| `--upstream` | `http://127.0.0.1:7897,http://127.0.0.1:7890` | 按优先级排列的 HTTP 上游代理，以逗号分隔。传入空字符串可使用纯直连模式。 |
| `--ttl` | `3` | 探测缓存有效期（秒）。接受可转换为 Go 时长的有限非负数，`0` 禁用已完成结果的缓存。 |
| `--probe-timeout` | `1s` | 每个上游的 TCP 探测超时。接受正的 Go 时长，如 `500ms`。 |
| `--connect-timeout` | `5s` | 连接上游或目标、与上游建立 CONNECT 隧道、向对端写入 HTTP 请求时使用的超时。接受正的 Go 时长。 |
| `--log` | `~/.local/var/auto-proxy-gateway.log` | 请求日志文件，支持 `~` 和 `~/…` 展开。传入空字符串可关闭文件日志。 |
| `--foreground` | `false` | 将请求日志同时输出到标准输出，关闭文件日志时仍可使用。 |

上游须显式指定端口，支持 `host:port`、`http://host:port` 和带 Basic Auth 的 `http://user:pass@host:port`。用户名和密码中的特殊字符可用 URL 百分号编码。启动信息会遮盖上游 URL 中的密码。

监听 IPv6 时直接传入地址，例如 `--listen ::1`。在带端口的 IPv6 URL 中用方括号包住地址，例如 `--upstream 'http://user:pass@[::1]:7897'`。客户端可使用 `curl -x 'http://[::1]:7898' https://example.com` 连接该监听地址。

## 上游选择与直连

1. 网关按顺序对上游执行 TCP 探测，选用第一个可达的上游。并发请求共享同一轮正在执行的探测（singleflight）。探测完成后，选中上游和全部不可达这两类结果均按 TTL 缓存。`--ttl 0` 时，并发请求仍共享正在执行的探测。
2. 没有可用上游时，网关直接连接目标。选中的上游拨号失败，或与该上游建立 CONNECT 隧道失败时，当前请求也回退直连，并使对应的缓存结果失效。
3. 经上游转发 HTTP 请求时，若写入请求或读取响应头失败，当前请求返回 `502 Bad Gateway`，并使对应的缓存结果失效。下一次请求会在没有更新缓存结果的情况下重新探测。直连拨号失败也返回 `502 Bad Gateway`。

## 关闭与日志

收到 `SIGINT` 或 `SIGTERM` 后，网关立即关闭监听器，并给正在处理的连接最多 5 秒完成。进程退出时关闭日志文件。

首次写入文件日志时自动创建缺失的父目录，之后复用已打开的文件。文件达到 5 MiB 后，下一次写入前将旧文件轮转到 `<path>.1`，保留一份备份。文件日志错误会报告到标准错误。

## 构建与测试

使用 `go.mod` 指定的 Go 版本。构建可执行文件的命令如下。

```bash
go build -o auto-gateway .
```

GitHub Actions 在 `main` 的推送和面向 `main` 的拉取请求上运行以下命令。需要执行测试时，可在 CI 或隔离环境中运行相同的命令。

```bash
go vet ./...
go test -race -v ./...
go build ./...
```

## 项目结构

| 文件 | 职责 |
| --- | --- |
| `main.go`、`main_test.go` | 参数解析、启动和信号关闭，以及配置与关闭测试。 |
| `handler.go`、`handler_test.go` | HTTP 转发与 CONNECT 隧道，以及连接处理测试。 |
| `probe.go`、`probe_test.go` | 上游探测、并发合并与缓存，以及探测测试。 |
| `log.go`、`log_test.go` | 日志写入、轮转与关闭，以及日志测试。 |
| `parse/parse.go`、`parse/parse_test.go` | 上游 URL 解析与校验，以及解析测试。 |
| `.github/workflows/ci.yml` | 自动执行 vet、带竞态检测的测试和构建。 |
