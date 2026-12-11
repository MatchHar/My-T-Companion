# Companion 1.10.71

## 停车温度时间线

- 新增车主认证只读接口，查询 TeslaMate `positions` 已保存的车内和车外温度。
- 时间使用 TeslaMate 位置记录时间；TeslaMate 没有提供独立的传感器测量时间。
- 缺值与休眠时段保持空档；不插值、不唤醒车辆、不新增采样、不改数据库结构，也不另设数据保留期。
- 加入能力与代理路由检查，避免把不支持的数据结构或数据库故障显示成空历史。

见[接口契约](docs/parking-temperature-history.md)。
