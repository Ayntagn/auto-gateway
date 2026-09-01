# auto-proxy-gateway-go

终端自动代理网关。提供固定代理入口，在多个上游代理间自动选择，上游全部不可用时回退直连。

## 功能

- HTTP(S) 代理（CONNECT 隧道）
- 多上游按顺序探测，取第一个可达的
- 上游全部不可用自动回退直连
- 探测结果 TTL 缓存，失败结果同样缓存
- 日志文件 5MB 轮转
- 单静态二进制，零依赖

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

1. 每个请求先探测上游列表（TCP 握手，1s 超时），结果缓存 TTL 秒
2. 有可达上游 → 转发到该上游（CONNECT 隧道 / HTTP absolute-form）
3. 全部不可达 → 直连目标；直连失败 → 502

## 结构

```
main.go     入口：flag 解析、监听、CONNECT 响应解析
handler.go  连接处理：CONNECT 隧道、HTTP 转发
probe.go    上游探测与缓存
log.go      日志（轮转 + stdout 镜像）
parse/      解析函数
```
