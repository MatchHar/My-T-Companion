# 部署与 API 快速指南

[English](guide.md) · [简体中文](guide.zh-Hans.md) · [繁體中文](guide.zh-Hant.md)

## 安装前

按首页步骤校验正式版压缩包，先备份上一版、配置及数据卷。部署前核对各依赖及所用 TeslaMate 版本的条款。MIT 文件涵盖本仓库的代码。

[README](../README.zh-Hans.md) · [Docker Compose](../docker-compose.snippet.yml) · [Caddy](../Caddyfile.snippet) · [Security](../SECURITY.zh-Hans.md)

```mermaid
flowchart LR
  A[My T] -->|HTTPS| B[Owner gateway]
  B -->|/api/companion/v1/| C[Companion]
  C -->|Read only| D[(TeslaMate PostgreSQL)]
  M[MQTT] -->|Optional| C
  C --> V[(Local events and state)]
  C -->|Paired notifications| R[Relay] --> P[APNs]
```

采用同一版本的 Docker Compose 配置。数据库留在私有网络，保留只读连接设置并限制账号权限。仅将已认证的车主路由交给车主网关，可选的访客服务必须隔离。

## 分层检查

在 Docker 主机检查服务与数据库连接。200 仅表示可连接，503 表示数据库连接检查失败。此端口仅供本机使用。

```sh
curl -fsS http://127.0.0.1:8083/api/healthz
```

通过 HTTPS 网关查询时，匿名请求必须被拒绝。使用现有车主认证客户端检查服务和功能清单，再查历史。请勿把凭据放进网址、截图或公开问题。

```http
GET /api/companion/v1/capabilities HTTP/1.1
Host: example.invalid
```

## 查询停车时段

示例采用虚构车号，包含开始、不含结束。翻页沿用原查询条件。零度有效，缺值留空，时间代表位置记录时间。

```http
GET /api/companion/v1/cars/1/parking-temperature-history?from=2026-01-01T00:00:00Z&to=2026-01-02T00:00:00Z&limit=100 HTTP/1.1
Host: example.invalid
```

[Temperature](parking-temperature-history.md) · [TPMS](tire-pressure-history.md) · [Owner routes](../owner_api.go) · [Home locations](../home_locations.go)

## 排查与回退

- 401 或 403 → 查车主认证。404 → 查反向代理路由及版本。
- 停车缺读数 → 对照位置记录及时区。休眠可能没有样本。
- 没有家充建议 → 查近 90 天有补入电量的已完成记录。快充会被筛除，采用前请确认位置。
- 历史正常但没通知 → 分别查 MQTT、手机配对和各设备偏好。
- 恢复至上一个已验证版本，搭配相同版本的配置及数据卷备份。重做两项检查，保留 TeslaMate 历史。

[Support](../SUPPORT.zh-Hans.md) · [Data lifecycle](../DATA_LIFECYCLE.zh-Hans.md)
