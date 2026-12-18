# 1.10.74 — 足迹与停车数据检查

足迹与停车分别检查 PostgreSQL 只读连接与必要字段。同一连接池的相同功能合并并发检查，成功缓存 45 秒，失败 5 秒，仅缓存状态。缩减停车查询的窗口字段，足迹护照和常用端点同时核对车辆编号。

安装程序保留 Companion .env 的 MYT_ROAD_HISTORY。未设置默认 readonly，off、空值或未知值关闭这两项。调整后重建服务。其他 SQL 功能不变。不改角色、数据表或配对。连接默认值不限制账号本身权限，也不授予上游许可。

`GET /api/companion/v1/capabilities` → `road_history_status.coverage` / `parking` → `ready`, `disabled`, `read_only_required`, `permission_denied`, `schema_mismatch`, `timeout`, `unavailable`.
