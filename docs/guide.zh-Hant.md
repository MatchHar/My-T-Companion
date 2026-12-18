# 部署與 API 快速指引

[English](guide.md) · [简体中文](guide.zh-Hans.md) · [繁體中文](guide.zh-Hant.md)

## 安裝前

依首頁步驟驗證正式版壓縮檔，先備份上一版、設定及資料卷。部署前核對各相依項目及所用 TeslaMate 版本的條款。MIT 檔案涵蓋本倉庫的程式。

[README](../README.zh-Hant.md) · [Docker Compose](../docker-compose.snippet.yml) · [Caddy](../Caddyfile.snippet) · [Security](../SECURITY.zh-Hant.md)

```mermaid
flowchart LR
  A[My T] -->|HTTPS| B[Owner gateway]
  B -->|/api/companion/v1/| C[Companion]
  C -->|Read only| D[(TeslaMate PostgreSQL)]
  M[MQTT] -->|Optional| C
  C --> V[(Local events and state)]
  C -->|Paired notifications| R[Relay] --> P[APNs]
```

採用同一版本的 Docker Compose 設定。資料庫留在私有網路，保留唯讀連線設定並限制帳號權限。僅將已認證的車主路由交給車主閘道，選用的訪客服務必須隔離。

## 分層檢查

在 Docker 主機檢查服務與資料庫連線。200 僅表示可連線，503 表示資料庫連線檢查失敗。此連接埠只供本機使用。

```sh
curl -fsS http://127.0.0.1:8083/api/healthz
```

透過 HTTPS 閘道查詢時，匿名請求必須遭拒。使用現有車主認證用戶端檢查服務和功能清單，再查歷史。請勿把憑證放進網址、截圖或公開問題。

```http
GET /api/companion/v1/capabilities HTTP/1.1
Host: example.invalid
```

## 查詢停車時段

範例採用虛構車號，包含開始、不含結束。翻頁沿用原查詢條件。零度有效，缺值留空，時間代表位置紀錄時間。

```http
GET /api/companion/v1/cars/1/parking-temperature-history?from=2026-01-01T00:00:00Z&to=2026-01-02T00:00:00Z&limit=100 HTTP/1.1
Host: example.invalid
```

[Temperature](parking-temperature-history.md) · [TPMS](tire-pressure-history.md) · [Owner routes](../owner_api.go) · [Home locations](../home_locations.go)

## 排錯及回復

- 401 或 403 → 查車主認證。404 → 查反向代理路由及版本。
- 停車缺讀數 → 對照位置紀錄及時區。休眠可能沒有樣本。
- 沒有家充建議 → 查近 90 天有補入電量的已完成紀錄。快充會被篩除，採用前請確認位置。
- 歷史正常但沒通知 → 分別查 MQTT、手機配對和各裝置偏好。
- 回復至上一個已驗證版本，搭配相同版本的設定及資料卷備份。重做兩項檢查，保留 TeslaMate 歷史。

[Support](../SUPPORT.zh-Hant.md) · [Data lifecycle](../DATA_LIFECYCLE.zh-Hant.md)
