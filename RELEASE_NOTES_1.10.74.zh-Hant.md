# 1.10.74 — 足跡與停車資料檢查

足跡與停車分別檢查 PostgreSQL 唯讀連線與必要欄位。同一連線池的相同功能合併並行檢查，成功快取 45 秒，失敗 5 秒，僅快取狀態。縮減停車查詢的視窗欄位，足跡護照及常用端點同時核對車輛編號。

安裝程式保留 Companion .env 的 MYT_ROAD_HISTORY。未設定預設 readonly，off、空值或未知值關閉這兩項。調整後重建服務。其他 SQL 功能不變。不改角色、資料表或配對。連線預設不限制帳號本身權限，也不授予上游許可。

`GET /api/companion/v1/capabilities` → `road_history_status.coverage` / `parking` → `ready`, `disabled`, `read_only_required`, `permission_denied`, `schema_mismatch`, `timeout`, `unavailable`.
