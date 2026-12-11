# Companion 1.10.71

## 停車溫度時間線

- 新增車主認證唯讀介面，查詢 TeslaMate `positions` 已保存的車內與車外溫度。
- 時間使用 TeslaMate 位置紀錄時間；TeslaMate 沒有提供獨立的感測器測量時間。
- 缺值與休眠時段維持空檔；不插值、不喚醒車輛、不新增採樣、不改資料庫結構，也不另設資料保留期。
- 加入能力與代理路由檢查，避免把不支援的資料結構或資料庫故障顯示成空歷史。

見[介面契約](docs/parking-temperature-history.md)。
