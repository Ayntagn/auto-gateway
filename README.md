# auto-proxy-gateway-go

终端自动代理网关（Go 版）：为命令行工具提供固定代理入口，自动在多个上游代理（Shadowrocket / Clash）之间选择，全部不可达时无缝回退直连。

原版为 347 行 Python 脚本（`auto-proxy-gateway.py`），本项目是学习 Go 的重构练习，命令行参数完全兼容原版。

## 为什么用 Go 重写

| 维度 | Python 原版 | Go 版 |
|---|---|---|
| 分发 | 需要 Python 运行时 | 单静态二进制（~5.6MB），零依赖 |
| 并发 | `ThreadingTCPServer` 每请求一线程 + GIL | goroutine per connection，无全局锁瓶颈 |
| 协议解析 | 手写请求行/头/body（含 chunked）约 150 行 | `http.ReadRequest` / `req.WriteProxy` / `http.ReadResponse` 标准库消化 |
| 错误处理 | `except OSError: pass` 吞掉一切 | 显式 `error` 传播，失败原因可进日志 |
| 日志 | 多线程无锁写文件（竞态） | `sync.Mutex` 串行化 + 5MB 轮转 |
| 类型 | 动态类型，`int("abc")` 运行时崩线程 | 编译期检查 + 启动时 fail fast |

重构过程中还修复了原版几个隐蔽 bug：非法端口导致 `ValueError` 穿透线程、IPv6 地址解析错误（`rpartition(":")`）、半关闭时丢弃残余数据等。

## 使用

```bash
auto-proxy-gateway-go [--port 7898] \
    [--upstream http://127.0.0.1:7897,http://127.0.0.1:7890] \
    [--ttl 3] [--log ~/.local/var/auto-proxy-gateway.log] [--foreground]
```

命令行工具走代理：

```bash
curl -x 127.0.0.1:7898 https://example.com
export HTTPS_PROXY=http://127.0.0.1:7898
```

## 工作原理

1. 每个请求先探测上游列表（TCP 握手，1s 超时，结果缓存 TTL 秒，失败也缓存）
2. 有可达上游 → CONNECT 隧道（HTTPS）/ absolute-form 转发（HTTP）
3. 全不可达 → 直连目标；直连也失败 → 502

```
请求进来 (127.0.0.1:7898)
        │
        ▼
   probe_upstream()  ← TTL 缓存 + 锁外探测
        │
        ├── 7897 可达？──是──→ 转发给 7897（走代理）
        ├── 7890 可达？──是──→ 转发给 7890
        └── 全不可达？──────→ 直连（回退）
```

## 结构

```
main.go     入口：flag 解析、监听、CONNECT 响应解析（http.ReadResponse）
handler.go  连接处理：CONNECT 隧道（relay 双向泵）/ HTTP 转发（WriteProxy）
probe.go    上游探测 + TTL 缓存（锁外探测、锁内缓存）
log.go      日志（5MB 轮转 + stdout 镜像）
parse/      纯解析函数（parseUpstreams / parseHostPort）
```

## 兼容性

- 命令行参数与原版 Python 完全一致（`--port` / `--upstream` / `--ttl` / `--log` / `--foreground`）
- 日志格式一致：`时间 route target status`
